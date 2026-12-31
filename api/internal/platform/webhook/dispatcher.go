package webhook

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// RetryDelays 重试退避序列（8 次）：30s → 2m → 10m → 30m → 1h → 3h → 6h → 12h。
var RetryDelays = []time.Duration{
	30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute,
	time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour,
}

// MaxAttempts 最大投递尝试次数，超过进入 DLQ（dead）。
const MaxAttempts = 8

// Dispatcher Outbox → Webhook 投递器（Worker 调用）。
type Dispatcher struct {
	D       *db.DB
	Client  *http.Client
	Batch   int
	Now     func() time.Time
	Timeout time.Duration
}

// NewDispatcher 创建投递器。
func NewDispatcher(d *db.DB) *Dispatcher {
	return &Dispatcher{D: d, Client: &http.Client{Timeout: 5 * time.Second}, Batch: 50, Now: time.Now, Timeout: 5 * time.Second}
}

func (d *Dispatcher) now() time.Time { return d.Now().UTC() }

// Envelope 事件信封（contracts/events/envelope.schema.json）。
type Envelope struct {
	ID          string         `json:"id"`
	Type        string         `json:"type"`
	Source      string         `json:"source"`
	Time        string         `json:"time"`
	Subject     string         `json:"subject"`
	DataVersion int            `json:"data_version"`
	TenantID    string         `json:"tenant_id"`
	Data        map[string]any `json:"data"`
}

// Delivery 投递记录。
type Delivery struct {
	ID             string
	SubscriptionID string
	EventID        string
	EventType      string
	URL            string
	Status         string
	Payload        []byte
	Attempts       int
	LastStatusCode *int
	LastError      *string
	NextAttemptAt  *time.Time
	CreatedAt      time.Time
	DeliveredAt    *time.Time
}

// RunOnce 执行一轮：发布 Outbox 事件（生成投递记录）并投递到期记录。返回 (发布事件数, 投递尝试数)。
func (d *Dispatcher) RunOnce(ctx context.Context) (int, int, error) {
	published, err := d.publishOutbox(ctx)
	if err != nil {
		return 0, 0, err
	}
	attempts, err := d.deliverDue(ctx)
	if err != nil {
		return published, attempts, err
	}
	return published, attempts, nil
}

type outboxRow struct {
	id, tenantID, aggregateType, aggregateID, eventType string
	version                                             int
	payload                                             map[string]any
	createdAt                                           time.Time
}

func (d *Dispatcher) publishOutbox(ctx context.Context) (int, error) {
	tenantID := tenant.FromContext(ctx)
	q := d.D.Q(ctx)
	rows, err := q.Query(ctx, `
		UPDATE platform.outbox SET status = 'processing', attempts = attempts + 1
		WHERE tenant_id = $1::uuid AND (tenant_id, id) IN (
			SELECT tenant_id, id FROM platform.outbox
			WHERE tenant_id = $1::uuid AND status = 'pending' AND available_at <= now()
			ORDER BY created_at LIMIT $2 FOR UPDATE SKIP LOCKED
		)
		RETURNING id::text, tenant_id::text, aggregate_type, aggregate_id::text, event_type, event_version, payload, created_at`,
		tenantID, d.Batch)
	if err != nil {
		return 0, err
	}
	var events []outboxRow
	for rows.Next() {
		var e outboxRow
		var payloadRaw []byte
		if err := rows.Scan(&e.id, &e.tenantID, &e.aggregateType, &e.aggregateID, &e.eventType, &e.version, &payloadRaw, &e.createdAt); err != nil {
			rows.Close()
			return 0, err
		}
		e.payload = map[string]any{}
		_ = json.Unmarshal(payloadRaw, &e.payload)
		events = append(events, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	count := 0
	for _, e := range events {
		err := d.D.InTx(ctx, func(ctx context.Context) error {
			env := Envelope{
				ID: e.id, Type: e.eventType, Source: "niceshoply", Time: e.createdAt.UTC().Format(time.RFC3339),
				Subject: e.aggregateType + "/" + e.aggregateID, DataVersion: e.version, TenantID: e.tenantID, Data: e.payload,
			}
			envJSON, err := json.Marshal(env)
			if err != nil {
				return err
			}
			// 匹配订阅（event_types 为空表示全部事件）
			srows, err := d.D.Q(ctx).Query(ctx, `
				SELECT id::text, url FROM platform.webhook_subscriptions
				WHERE tenant_id = $1::uuid AND active = TRUE AND (event_types = '{}' OR $2 = ANY(event_types))`, tenantID, e.eventType)
			if err != nil {
				return err
			}
			type sub struct{ id, url string }
			var subs []sub
			for srows.Next() {
				var s sub
				if err := srows.Scan(&s.id, &s.url); err != nil {
					srows.Close()
					return err
				}
				subs = append(subs, s)
			}
			srows.Close()
			for _, s := range subs {
				if _, err := d.D.Q(ctx).Exec(ctx, `
					INSERT INTO platform.webhook_deliveries (tenant_id, id, subscription_id, event_id, event_type, url, payload, status, next_attempt_at, created_at)
					VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5, $6, $7::jsonb, 'pending', now(), now())
					ON CONFLICT (tenant_id, subscription_id, event_id) DO NOTHING`,
					tenantID, ids.New(), s.id, e.id, e.eventType, s.url, string(envJSON)); err != nil {
					return err
				}
			}
			_, err = d.D.Q(ctx).Exec(ctx, `
				UPDATE platform.outbox SET status = 'published', published_at = now(), last_error = NULL
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, e.id)
			return err
		})
		if err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

// DeliverDue 投递到期记录（单条失败不影响其他记录）。
func (d *Dispatcher) deliverDue(ctx context.Context) (int, error) {
	tenantID := tenant.FromContext(ctx)
	rows, err := d.D.Q(ctx).Query(ctx, `
		SELECT dl.id::text, dl.subscription_id::text, dl.event_id::text, dl.event_type, dl.url, dl.payload, dl.attempts, s.secret
		FROM platform.webhook_deliveries dl
		JOIN platform.webhook_subscriptions s ON s.tenant_id = dl.tenant_id AND s.id = dl.subscription_id AND s.active = TRUE
		WHERE dl.tenant_id = $1::uuid AND dl.status IN ('pending', 'retrying') AND (dl.next_attempt_at IS NULL OR dl.next_attempt_at <= now())
		ORDER BY dl.created_at LIMIT $2`, tenantID, d.Batch)
	if err != nil {
		return 0, err
	}
	type due struct {
		id, subID, eventID, eventType, url, secret string
		payload                                    []byte
		attempts                                   int
	}
	var list []due
	for rows.Next() {
		var x due
		if err := rows.Scan(&x.id, &x.subID, &x.eventID, &x.eventType, &x.url, &x.payload, &x.attempts, &x.secret); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	attempted := 0
	for _, x := range list {
		d.attempt(ctx, tenantID, x.id, x.eventID, x.eventType, x.url, x.secret, x.payload, x.attempts)
		attempted++
	}
	return attempted, nil
}

func (d *Dispatcher) attempt(ctx context.Context, tenantID, deliveryID, eventID, eventType, url, secret string, payload []byte, prevAttempts int) {
	now := d.now()
	ts := now.Unix()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		d.finish(ctx, tenantID, deliveryID, prevAttempts, 0, "invalid request: "+err.Error(), false, false)
		return
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("X-NiceShoply-Event-Id", eventID)
	req.Header.Set("X-NiceShoply-Delivery-Id", deliveryID)
	req.Header.Set("X-NiceShoply-Timestamp", fmt.Sprintf("%d", ts))
	req.Header.Set("X-NiceShoply-Signature", Sign(secret, ts, payload))
	req.Header.Set("X-NiceShoply-Event-Type", eventType)
	resp, err := d.Client.Do(req)
	if err != nil {
		d.finish(ctx, tenantID, deliveryID, prevAttempts, 0, err.Error(), false, false)
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		d.finish(ctx, tenantID, deliveryID, prevAttempts, resp.StatusCode, "", true, false)
		return
	}
	// 4xx（除 408/429）不重试，直接进入 DLQ
	noRetry := resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 408 && resp.StatusCode != 429
	d.finish(ctx, tenantID, deliveryID, prevAttempts, resp.StatusCode, fmt.Sprintf("http %d", resp.StatusCode), false, noRetry)
}

func (d *Dispatcher) finish(ctx context.Context, tenantID, deliveryID string, prevAttempts, statusCode int, errMsg string, success, noRetry bool) {
	nextAttempts := prevAttempts + 1
	now := d.now()
	q := d.D.Q(ctx)
	switch {
	case success:
		_, _ = q.Exec(ctx, `
			UPDATE platform.webhook_deliveries
			SET status = 'delivered', attempts = $3, last_status_code = $4, last_error = NULL, delivered_at = $5, next_attempt_at = NULL
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, deliveryID, nextAttempts, statusCode, now)
	case noRetry || nextAttempts >= MaxAttempts:
		var code any
		if statusCode != 0 {
			code = statusCode
		}
		var errVal any
		if errMsg != "" {
			errVal = errMsg
		}
		_, _ = q.Exec(ctx, `
			UPDATE platform.webhook_deliveries
			SET status = 'dead', attempts = $3, last_status_code = $4, last_error = $5, next_attempt_at = NULL
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, deliveryID, nextAttempts, code, errVal)
	default:
		delay := RetryDelays[0]
		if prevAttempts < len(RetryDelays) {
			delay = RetryDelays[prevAttempts]
		}
		var code any
		if statusCode != 0 {
			code = statusCode
		}
		var errVal any
		if errMsg != "" {
			errVal = errMsg
		}
		_, _ = q.Exec(ctx, `
			UPDATE platform.webhook_deliveries
			SET status = 'retrying', attempts = $3, last_status_code = $4, last_error = $5, next_attempt_at = $6
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, deliveryID, nextAttempts, code, errVal, now.Add(delay))
	}
}

// ---------- 管理端：投递列表与重放 ----------

const deliveryCols = `id::text, subscription_id::text, event_id::text, event_type, url, status, attempts, last_status_code, last_error, next_attempt_at, created_at, delivered_at`

func scanDelivery(row interface{ Scan(dest ...any) error }) (*Delivery, error) {
	var dl Delivery
	var payload []byte
	_ = payload
	err := row.Scan(&dl.ID, &dl.SubscriptionID, &dl.EventID, &dl.EventType, &dl.URL, &dl.Status, &dl.Attempts, &dl.LastStatusCode, &dl.LastError, &dl.NextAttemptAt, &dl.CreatedAt, &dl.DeliveredAt)
	if err != nil {
		return nil, err
	}
	return &dl, nil
}

// ListDeliveries 管理端投递记录列表（status 过滤，created_at 游标）。
func (d *Dispatcher) ListDeliveries(ctx context.Context, status string, limit int, cursor string) ([]Delivery, string, error) {
	tenantID := tenant.FromContext(ctx)
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var curTime time.Time
	curID := "00000000-0000-0000-0000-000000000000"
	if cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			return nil, "", apperr.InvalidFormat("cursor", "invalid cursor")
		}
		parts := strings.SplitN(string(b), "|", 2)
		if len(parts) != 2 || !ids.Valid(parts[1]) {
			return nil, "", apperr.InvalidFormat("cursor", "invalid cursor")
		}
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return nil, "", apperr.InvalidFormat("cursor", "invalid cursor")
		}
		curTime, curID = t, parts[1]
	}
	rows, err := d.D.Q(ctx).Query(ctx, `
		SELECT `+deliveryCols+` FROM platform.webhook_deliveries
		WHERE tenant_id = $1::uuid
		  AND ($2 = '' OR status = $2)
		  AND ($3 = '' OR (created_at, id) < ($4, $5::uuid))
		ORDER BY created_at DESC, id DESC LIMIT $6`, tenantID, status, cursor, curTime, curID, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []Delivery{}
	for rows.Next() {
		dl, err := scanDelivery(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, *dl)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(last.CreatedAt.UTC().Format(time.RFC3339Nano) + "|" + last.ID))
	}
	return out, next, nil
}

// GetDelivery 读取单条投递记录。
func (d *Dispatcher) GetDelivery(ctx context.Context, id string) (*Delivery, error) {
	tenantID := tenant.FromContext(ctx)
	dl, err := scanDelivery(d.D.Q(ctx).QueryRow(ctx, `SELECT `+deliveryCols+` FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("delivery not found")
		}
		return nil, err
	}
	return dl, nil
}

// ReplayDelivery 重放 DLQ 投递：仅 dead 状态可重放；生成新的投递 ID（事件 ID 不变）、重置为 pending 立即可投递。
func (d *Dispatcher) ReplayDelivery(ctx context.Context, id string) (*Delivery, error) {
	tenantID := tenant.FromContext(ctx)
	newID := ids.New()
	var oldStatus string
	err := d.D.InTx(ctx, func(ctx context.Context) error {
		err := d.D.Q(ctx).QueryRow(ctx, `
			SELECT status FROM platform.webhook_deliveries WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, id).Scan(&oldStatus)
		if err != nil {
			if db.IsNoRows(err) {
				return fmt.Errorf("delivery not found")
			}
			return err
		}
		if oldStatus != "dead" {
			return apperr.New(apperr.CodeConflictState, fmt.Sprintf("only dead deliveries can be replayed (current status %s)", oldStatus))
		}
		_, err = d.D.Q(ctx).Exec(ctx, `
			UPDATE platform.webhook_deliveries
			SET id = $3::uuid, status = 'pending', next_attempt_at = now(), last_error = NULL, last_status_code = NULL, delivered_at = NULL
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id, newID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return d.GetDelivery(ctx, newID)
}
