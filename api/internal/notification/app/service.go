// Package app 实现通知应用服务：消费 Outbox 业务事件 → 渲染邮件模板 → SMTP 发送 → 记录通知。
//
// 消费方式为“只读 Outbox + notification.notifications.dedupe_key 幂等”：不 UPDATE/DELETE
// platform.outbox（其状态由 webhook.Dispatcher 管理），重复调用 ProcessOnce 不重发。
//
// 审计与保留（DEBT-M2-005，UC-NOTIF-006）：
//   - 发送终态（sent/failed/skipped）写入 platform.audit_logs（actor_type=system，resource_type=notification，
//     resource_id=通知 id；after 仅含 template_key/event_id/attempts/error 摘要等非 PII 字段）；
//     pending（待重试）不是终态，不写审计；
//   - CleanupExpired 按 NOTIFICATION_RETENTION_DAYS（默认 90；<=0 禁用）分批删除过期的终态通知，
//     永不删除 pending；按 tenant.FromContext(ctx) 租户隔离（与 ProcessOnce 一致）。
package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// 通知渠道与状态常量。
const (
	ChannelEmail  = "email"
	StatusPending = "pending"
	StatusSent    = "sent"
	StatusFailed  = "failed"
	StatusSkipped = "skipped"
)

// 通知发送终态审计（platform.audit_logs）action 与 resource_type（UC-NOTIF-006）。
const (
	AuditActionSent          = "notification.sent"
	AuditActionFailed        = "notification.failed"
	AuditActionSkipped       = "notification.skipped"
	auditResourceTypeNotif   = "notification"
	auditErrorSummaryMaxRune = 200
)

// 通知记录保留清理默认值（DEBT-M2-005）：默认保留 90 天；每批 500 行；单轮最多 100 批（50,000 行）避免长事务占用 worker。
const (
	DefaultRetentionDays  = 90
	defaultRetentionBatch = 500
	retentionMaxBatches   = 100
)

// interestedEvents 本模块消费的业务事件类型（与 contracts/events/niceshoply-events-v1.yaml 对齐）。
var interestedEvents = []string{
	"order.created",
	"order.paid",
	"order.fulfillment_shipped",
	"refund.succeeded",
}

// RecipientResolver 按订单 ID 解析收件人邮箱。由 orders 模块只读方法实现，组合根注入。
type RecipientResolver interface {
	OrderEmail(ctx context.Context, orderID string) (string, error)
}

// Sender 邮件发送适配器。
type Sender interface {
	Send(ctx context.Context, msg Message) error
}

// Message 待发送邮件。
type Message struct {
	From    string
	To      string
	Subject string
	Body    string
}

// Result 单轮处理结果。
type Result struct {
	Sent    int // 本轮成功发送
	Skipped int // 本轮跳过（无收件人）
	Failed  int // 本轮达到终态 failed
}

// Service 通知服务。字段公开便于测试替换。
type Service struct {
	D           *db.DB
	Sender      Sender
	Resolver    RecipientResolver
	From        string
	MaxAttempts int
	Now         func() time.Time
	Batch       int
	Log         *slog.Logger
	// RetentionDays 终态通知记录保留天数（NOTIFICATION_RETENTION_DAYS，默认 90）；<=0 表示禁用保留清理。
	RetentionDays int
	// RetentionBatch 保留清理每批删除行数（<=0 时使用默认 500）。
	RetentionBatch int
}

// New 创建通知服务。默认 SMTP 未配置（Sender == nil），由组合根按配置注入 SMTP 发送器。
func New(d *db.DB, resolver RecipientResolver) *Service {
	return &Service{
		D:              d,
		Resolver:       resolver,
		From:           "no-reply@niceshoply.local",
		MaxAttempts:    3,
		Now:            time.Now,
		Batch:          50,
		RetentionDays:  DefaultRetentionDays,
		RetentionBatch: defaultRetentionBatch,
	}
}

func (s *Service) now() time.Time { return s.Now().UTC() }

func (s *Service) maxAttempts() int {
	if s.MaxAttempts <= 0 {
		return 3
	}
	return s.MaxAttempts
}

func (s *Service) batch() int {
	if s.Batch <= 0 {
		return 50
	}
	return s.Batch
}

// ProcessOnce 执行一轮：先重试上一轮失败、尚未达上限的待发送通知，再吞入新事件（创建通知并首次发送）。
// 这样本轮吞入但首次发送失败的通知会留到「下次 ProcessOnce」再重试（符合任务卡状态机）。
// SMTP 未配置（Sender == nil）时直接跳过，不报错、不写通知记录（策略见 docs/spec/features/notification.md）。
func (s *Service) ProcessOnce(ctx context.Context) (Result, error) {
	var res Result
	if s.Sender == nil {
		return res, nil
	}
	tenantID := tenant.FromContext(ctx)
	retry, err := s.retryPending(ctx, tenantID)
	if err != nil {
		return res, err
	}
	ing, err := s.ingest(ctx, tenantID)
	if err != nil {
		return res, err
	}
	res.Sent = ing.Sent + retry.Sent
	res.Skipped = ing.Skipped + retry.Skipped
	res.Failed = ing.Failed + retry.Failed
	return res, nil
}

type outboxEvent struct {
	id        string
	eventType string
	payload   map[string]any
}

// ingest 吞入尚未生成通知记录的 Outbox 业务事件。
func (s *Service) ingest(ctx context.Context, tenantID string) (Result, error) {
	var res Result
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT o.id::text, o.event_type, o.payload
		FROM platform.outbox o
		WHERE o.tenant_id = $1::uuid
		  AND o.event_type = ANY($2::text[])
		  AND NOT EXISTS (
		      SELECT 1 FROM notification.notifications n
		      WHERE n.tenant_id = o.tenant_id AND n.source_event_id = o.id
		  )
		ORDER BY o.created_at, o.id
		LIMIT $3`, tenantID, interestedEvents, s.batch())
	if err != nil {
		return res, err
	}
	var events []outboxEvent
	for rows.Next() {
		var e outboxEvent
		var payloadRaw []byte
		if err := rows.Scan(&e.id, &e.eventType, &payloadRaw); err != nil {
			rows.Close()
			return res, err
		}
		e.payload = map[string]any{}
		_ = json.Unmarshal(payloadRaw, &e.payload)
		events = append(events, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	for _, e := range events {
		r, err := s.ingestOne(ctx, tenantID, e)
		if err != nil {
			return res, err
		}
		res.Sent += r.Sent
		res.Skipped += r.Skipped
		res.Failed += r.Failed
	}
	return res, nil
}

func (s *Service) ingestOne(ctx context.Context, tenantID string, e outboxEvent) (Result, error) {
	var res Result
	templateKey := templateForEvent(e.eventType)
	if templateKey == "" {
		return res, nil // 未消费的事件类型：忽略
	}
	orderID := strVal(e.payload["order_id"])
	email, err := s.Resolver.OrderEmail(ctx, orderID)
	if err != nil {
		// 单条事件收件人解析失败不阻塞本批其它事件：记录并跳过，下轮 Outbox 扫描会再次遇到该事件。
		s.logWarn("notification_resolve_recipient_failed", "event_id", e.id, "event_type", e.eventType, "order_id", orderID, "error", err.Error())
		return res, nil
	}
	subject, body, err := render(e.eventType, e.payload)
	if err != nil {
		// 模板固定且字段已容错，正常不会失败；失败则忽略该事件不阻塞其它事件。
		s.logWarn("notification_render_failed", "event_id", e.id, "event_type", e.eventType, "error", err.Error())
		return res, nil
	}
	id := ids.New()
	now := s.now()
	dedupe := dedupeKey(e.id, templateKey)
	status := initialStatus(email)
	inserted := false
	if err := s.D.InTx(ctx, func(txctx context.Context) error {
		tag, err := s.D.Q(txctx).Exec(txctx, `
			INSERT INTO notification.notifications
				(tenant_id, id, channel, template_key, recipient, subject, body_text, status, attempts,
				 source_event_id, source_event_type, dedupe_key, created_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, 0, $9::uuid, $10, $11, $12, $12)
			ON CONFLICT (tenant_id, dedupe_key) DO NOTHING`,
			tenantID, id, ChannelEmail, templateKey, email, subject, body, status,
			e.id, e.eventType, dedupe, now)
		if err != nil {
			return err
		}
		// 仅当本次真正插入（未被 (tenant_id, dedupe_key) 去重命中）时才发送/写审计，避免并发/重入重复发信。
		if tag.RowsAffected() != 1 {
			return nil
		}
		inserted = true
		if status == StatusSkipped {
			// skipped 即终态：与插入同事务写审计（after 仅含 template_key/event_id/reason，无收件人 PII）。
			return s.writeAudit(txctx, tenantID, id, StatusSkipped, templateKey, e.id, 0, "")
		}
		return nil
	}); err != nil {
		return res, err
	}
	if !inserted {
		return res, nil
	}
	if status == StatusSkipped {
		res.Skipped++
		return res, nil
	}
	r, err := s.sendAndRecord(ctx, tenantID, id, templateKey, e.id, email, subject, body, 0)
	if err != nil {
		return res, err
	}
	res.Sent += r.Sent
	res.Failed += r.Failed
	return res, nil
}

func (s *Service) logWarn(msg string, args ...any) {
	if s.Log != nil {
		s.Log.Warn(msg, args...)
	}
}

// retryPending 重试上一轮发送失败、尚未达到重试上限的 pending 通知。
func (s *Service) retryPending(ctx context.Context, tenantID string) (Result, error) {
	var res Result
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT id::text, template_key, source_event_id::text, recipient, subject, body_text, attempts
		FROM notification.notifications
		WHERE tenant_id = $1::uuid AND status = 'pending' AND attempts < $2
		ORDER BY created_at, id
		LIMIT $3`, tenantID, s.maxAttempts(), s.batch())
	if err != nil {
		return res, err
	}
	type pending struct {
		id, templateKey, eventID, recipient, subject, body string
		attempts                                           int
	}
	var list []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.templateKey, &p.eventID, &p.recipient, &p.subject, &p.body, &p.attempts); err != nil {
			rows.Close()
			return res, err
		}
		list = append(list, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	for _, p := range list {
		r, err := s.sendAndRecord(ctx, tenantID, p.id, p.templateKey, p.eventID, p.recipient, p.subject, p.body, p.attempts)
		if err != nil {
			return res, err
		}
		res.Sent += r.Sent
		res.Failed += r.Failed
	}
	return res, nil
}

// sendAndRecord 尝试发送并更新通知状态：成功 → sent；失败且未达上限 → 保持 pending 待重试；达上限 → failed。
// 终态（sent/failed）的状态更新与审计写入（platform.audit_logs）在同一事务提交；pending 非终态不写审计。
// SMTP 发送在事务外执行（事务内不调用外部 I/O）。
func (s *Service) sendAndRecord(ctx context.Context, tenantID, id, templateKey, eventID, recipient, subject, body string, prevAttempts int) (Result, error) {
	var res Result
	sendErr := s.Sender.Send(ctx, Message{From: s.From, To: recipient, Subject: subject, Body: body})
	attempts := prevAttempts + 1
	now := s.now()
	switch nextStatus(sendErr, attempts, s.maxAttempts()) {
	case StatusSent:
		if err := s.D.InTx(ctx, func(txctx context.Context) error {
			if _, err := s.D.Q(txctx).Exec(txctx, `
				UPDATE notification.notifications
				SET status = 'sent', attempts = $3, last_error = NULL, sent_at = $4, updated_at = $4
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id, attempts, now); err != nil {
				return err
			}
			return s.writeAudit(txctx, tenantID, id, StatusSent, templateKey, eventID, attempts, "")
		}); err != nil {
			return res, err
		}
		res.Sent++
	case StatusFailed:
		if err := s.D.InTx(ctx, func(txctx context.Context) error {
			if _, err := s.D.Q(txctx).Exec(txctx, `
				UPDATE notification.notifications
				SET status = 'failed', attempts = $3, last_error = $4, updated_at = $5
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id, attempts, errText(sendErr), now); err != nil {
				return err
			}
			return s.writeAudit(txctx, tenantID, id, StatusFailed, templateKey, eventID, attempts, errorSummary(sendErr))
		}); err != nil {
			return res, err
		}
		res.Failed++
	default: // pending（待重试，非终态）
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE notification.notifications
			SET status = 'pending', attempts = $3, last_error = $4, updated_at = $5
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id, attempts, errText(sendErr), now); err != nil {
			return res, err
		}
	}
	return res, nil
}

// auditActionForStatus 返回发送终态对应的审计 action；非终态（pending 等未知状态）返回空串（不写审计）。
func auditActionForStatus(status string) string {
	switch status {
	case StatusSent:
		return AuditActionSent
	case StatusFailed:
		return AuditActionFailed
	case StatusSkipped:
		return AuditActionSkipped
	default:
		return ""
	}
}

// errorSummary 生成审计用错误摘要：折叠换行/连续空白并截断到 auditErrorSummaryMaxRune，避免超长错误原文进入审计。
func errorSummary(err error) string {
	if err == nil {
		return ""
	}
	text := strings.Join(strings.Fields(err.Error()), " ")
	if r := []rune(text); len(r) > auditErrorSummaryMaxRune {
		text = string(r[:auditErrorSummaryMaxRune])
	}
	return text
}

// writeAudit 写通知发送终态审计（actor_type=system；resource_type=notification，resource_id=通知 id）。
// after 仅含 template_key / event_id / attempts（失败附 error 摘要、跳过附 reason），
// 不含收件人邮箱、主题、正文等 PII。调用方需在业务事务上下文中调用以与状态更新同事务提交。
func (s *Service) writeAudit(ctx context.Context, tenantID, notificationID, status, templateKey, eventID string, attempts int, errSummary string) error {
	action := auditActionForStatus(status)
	if action == "" {
		return nil
	}
	after := map[string]any{
		"template_key": templateKey,
		"event_id":     eventID,
		"attempts":     attempts,
	}
	switch status {
	case StatusFailed:
		if errSummary != "" {
			after["error"] = errSummary
		}
	case StatusSkipped:
		after["reason"] = "no_recipient"
	}
	return audit.Write(ctx, s.D, audit.Entry{
		TenantID: tenantID, ActorType: audit.ActorSystem,
		Action: action, ResourceType: auditResourceTypeNotif, ResourceID: notificationID,
		After: after,
	})
}

// retentionBatchSize 返回保留清理的批大小（<=0 时使用默认 500）。
func (s *Service) retentionBatchSize() int {
	if s.RetentionBatch <= 0 {
		return defaultRetentionBatch
	}
	return s.RetentionBatch
}

// CleanupExpired 删除超过保留期的终态通知（status ∈ sent/failed/skipped），返回删除行数（DEBT-M2-005，UC-NOTIF-006）。
//
// 语义：
//   - RetentionDays <= 0 表示禁用清理（直接返回 0，不访问数据库）；
//   - 只删除终态记录，pending（待重试）等未终态记录永不删除；
//   - 以 updated_at（进入终态的时间）早于 now - RetentionDays*24h 判定过期；
//   - 分批删除（每批 retentionBatchSize() 行，单轮最多 retentionMaxBatches 批 = 50,000 行），可重复调用（幂等）；
//   - 租户上下文：与 ProcessOnce 一致，按 tenant.FromContext(ctx) 过滤（ADR-012 所有查询带 tenant_id），
//     不做跨租户删除；worker 进程（cmd/worker）以 DEFAULT_TENANT_ID 作为上下文租户运行（单租户默认模式）。
func (s *Service) CleanupExpired(ctx context.Context) (int, error) {
	if s.RetentionDays <= 0 || s.D == nil {
		return 0, nil
	}
	tenantID := tenant.FromContext(ctx)
	cutoff := s.now().Add(-time.Duration(s.RetentionDays) * 24 * time.Hour)
	batch := s.retentionBatchSize()
	total := 0
	for i := 0; i < retentionMaxBatches; i++ {
		tag, err := s.D.Q(ctx).Exec(ctx, `
			DELETE FROM notification.notifications
			WHERE tenant_id = $1::uuid
			  AND id IN (
			      SELECT id FROM notification.notifications
			      WHERE tenant_id = $1::uuid
			        AND status IN ('sent', 'failed', 'skipped')
			        AND updated_at < $2
			      ORDER BY updated_at, id
			      LIMIT $3
			  )`, tenantID, cutoff, batch)
		if err != nil {
			return total, err
		}
		n := int(tag.RowsAffected())
		total += n
		if n < batch {
			break
		}
	}
	return total, nil
}

// nextStatus 计算一次发送后的目标状态（纯逻辑，便于单测）。
func nextStatus(sendErr error, attempts, maxAttempts int) string {
	if sendErr == nil {
		return StatusSent
	}
	if attempts >= maxAttempts {
		return StatusFailed
	}
	return StatusPending
}

// initialStatus 无收件人 → skipped，否则 pending。
func initialStatus(email string) string {
	if strings.TrimSpace(email) == "" {
		return StatusSkipped
	}
	return StatusPending
}

// dedupeKey 事件去重键。
func dedupeKey(eventID, templateKey string) string {
	return eventID + ":" + templateKey
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
