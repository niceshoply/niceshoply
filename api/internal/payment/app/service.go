// Package app 实现支付应用服务：支付意图（沙箱）、回调验签/去重/金额归属校验、退款（沙箱同步处理、分摊、回补、状态回写）。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	inventoryapp "niceshoply/api/internal/inventory/app"
	ordersapp "niceshoply/api/internal/orders/app"
	paymentdomain "niceshoply/api/internal/payment/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/outbox"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/platform/webhook"
)

// 本模块只读取 orders 表的状态字符串（不导入 orders/domain，遵循 NO-010 跨模块边界）。
const (
	orderStatusPendingPayment = "pending_payment"
	orderStatusCancelled      = "cancelled"
	orderPaySucceeded         = "succeeded"
	orderPayPartiallyRefunded = "partially_refunded"
)

// Service 支付应用服务。
type Service struct {
	D             *db.DB
	Orders        *ordersapp.Service
	Inventory     *inventoryapp.Service
	Now           func() time.Time
	SandboxSecret string
	PublicBaseURL string
}

// New 创建支付服务。
func New(d *db.DB, orders *ordersapp.Service, inv *inventoryapp.Service, sandboxSecret, publicBaseURL string) *Service {
	return &Service{D: d, Orders: orders, Inventory: inv, Now: time.Now, SandboxSecret: sandboxSecret, PublicBaseURL: strings.TrimRight(publicBaseURL, "/")}
}

func (s *Service) now() time.Time { return s.Now().UTC() }

// ExpirePendingPayments 将已取消或已超时未支付订单关联的待支付支付单标记为 expired（回调丢失/延迟的超时补偿，对账基础）。
// 每笔支付单独立事务：锁支付单 → pending → expired → 通知订单模块记录 payment_status 历史 → 审计。
func (s *Service) ExpirePendingPayments(ctx context.Context, now time.Time) (int, error) {
	tenantID := tenant.FromContext(ctx)
	cutoff := now.UTC().Add(-s.Orders.TTL())
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT p.id::text, p.order_id::text FROM payment.payments p
		JOIN orders.orders o ON o.tenant_id = p.tenant_id AND o.id = p.order_id
		WHERE p.tenant_id = $1::uuid AND p.status IN ('created', 'pending')
		  AND (o.status = 'cancelled' OR (o.status = 'pending_payment' AND o.created_at < $2))
		ORDER BY p.created_at LIMIT 100`, tenantID, cutoff)
	if err != nil {
		return 0, err
	}
	type item struct{ payID, orderID string }
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.payID, &it.orderID); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	count := 0
	for _, it := range items {
		expired := false
		err := s.D.InTx(ctx, func(ctx context.Context) error {
			var status string
			err := s.D.Q(ctx).QueryRow(ctx, `
				SELECT status FROM payment.payments WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, it.payID).Scan(&status)
			if err != nil {
				if db.IsNoRows(err) {
					return nil
				}
				return err
			}
			if status != "created" && status != "pending" {
				return nil
			}
			if _, err := s.D.Q(ctx).Exec(ctx, `
				UPDATE payment.payments SET status = 'expired', updated_at = $3
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, it.payID, now.UTC()); err != nil {
				return err
			}
			if err := s.Orders.MarkPaymentExpired(ctx, it.orderID); err != nil {
				return err
			}
			if err := audit.Write(ctx, s.D, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorSystem, Action: "payment.expired",
				ResourceType: "payment", ResourceID: it.payID,
				Before: map[string]any{"status": status}, After: map[string]any{"status": "expired", "reason": "timeout_or_cancelled"},
			}); err != nil {
				return err
			}
			expired = true
			return nil
		})
		if err != nil {
			return count, err
		}
		if expired {
			count++
		}
	}
	return count, nil
}

// Payment 支付单。
type Payment struct {
	ID            string
	OrderID       string
	Provider      string
	Status        string
	AmountMinor   int64
	Currency      string
	RedirectURL   *string
	ClientParams  map[string]any
	ExternalTxnID *string
	FailureReason *string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	SucceededAt   *time.Time
}

const paymentCols = `id::text, order_id::text, provider, status, amount_minor, currency, redirect_url, client_params, external_txn_id, failure_reason, created_at, updated_at, succeeded_at`

func scanPayment(row pgx.Row) (*Payment, error) {
	var p Payment
	var paramsRaw []byte
	err := row.Scan(&p.ID, &p.OrderID, &p.Provider, &p.Status, &p.AmountMinor, &p.Currency, &p.RedirectURL, &paramsRaw, &p.ExternalTxnID, &p.FailureReason, &p.CreatedAt, &p.UpdatedAt, &p.SucceededAt)
	if err != nil {
		return nil, err
	}
	if len(paramsRaw) > 0 {
		_ = json.Unmarshal(paramsRaw, &p.ClientParams)
	}
	return &p, nil
}

// CreatePayment 为待支付订单创建（或复用）支付意图；不将订单置为已支付。
// 同一订单存在 created/pending 支付单时直接复用（不产生多个有效支付单）。
func (s *Service) CreatePayment(ctx context.Context, orderID, customerID, provider string, returnURL *string, idempotencyKey, requestID, ip string) (*Payment, error) {
	tenantID := tenant.FromContext(ctx)
	if provider == "" {
		provider = "sandbox"
	}
	if provider != "sandbox" {
		return nil, apperr.New(apperr.CodeUnsupportedValue, "unsupported payment provider: "+provider)
	}
	if idempotencyKey == "" {
		idempotencyKey = ids.New()
	}
	var paymentID string
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		var status, orderNumber, currency string
		var grandTotal int64
		var orderCustomerID *string
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT status, order_number, currency, grand_total_minor, customer_id::text FROM orders.orders
			WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, orderID).
			Scan(&status, &orderNumber, &currency, &grandTotal, &orderCustomerID)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("order not found")
			}
			return err
		}
		if orderCustomerID != nil {
			if customerID == "" {
				return apperr.New(apperr.CodeUnauthenticated, "login required for this order")
			}
			if *orderCustomerID != customerID {
				return apperr.NotFound("order not found")
			}
		}
		if status != orderStatusPendingPayment {
			return apperr.New(apperr.CodeConflictState, "order is not awaiting payment (status "+status+")")
		}
		// 幂等键复用
		if existing, err := scanPayment(s.D.Q(ctx).QueryRow(ctx, `
			SELECT `+paymentCols+` FROM payment.payments
			WHERE tenant_id = $1::uuid AND order_id = $2::uuid AND idempotency_key = $3`, tenantID, orderID, idempotencyKey)); err == nil {
			paymentID = existing.ID
			return nil
		} else if !db.IsNoRows(err) {
			return err
		}
		// 已有有效支付单：复用
		if existing, err := scanPayment(s.D.Q(ctx).QueryRow(ctx, `
			SELECT `+paymentCols+` FROM payment.payments
			WHERE tenant_id = $1::uuid AND order_id = $2::uuid AND status IN ('created', 'pending')
			ORDER BY created_at DESC LIMIT 1`, tenantID, orderID)); err == nil {
			paymentID = existing.ID
			return nil
		} else if !db.IsNoRows(err) {
			return err
		}
		paymentID = ids.New()
		now := s.now()
		redirect := s.PublicBaseURL + "/sandbox/pay/" + paymentID
		if returnURL != nil && *returnURL != "" {
			redirect = *returnURL
		}
		params := map[string]any{
			"provider": "sandbox", "payment_id": paymentID, "order_number": orderNumber,
			"amount":              map[string]any{"amount_minor": grandTotal, "currency": currency},
			"sandbox_confirm_url": s.PublicBaseURL + "/api/v1/payments/callbacks/sandbox",
		}
		paramsJSON, _ := json.Marshal(params)
		if _, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO payment.payments (tenant_id, id, order_id, provider, status, amount_minor, currency, redirect_url, client_params, idempotency_key, created_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, 'pending', $5, $6, $7, $8::jsonb, $9, $10, $10)`,
			tenantID, paymentID, orderID, provider, grandTotal, currency, redirect, string(paramsJSON), idempotencyKey, now); err != nil {
			return err
		}
		if err := s.Orders.MarkPaymentPending(ctx, orderID); err != nil {
			return err
		}
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorCustomer, ActorID: customerID, Action: "payment.created",
			ResourceType: "payment", ResourceID: paymentID,
			After:     map[string]any{"order_id": orderID, "provider": provider, "amount_minor": grandTotal, "currency": currency},
			RequestID: requestID, IP: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.loadPayment(ctx, paymentID)
}

// loadPayment 读取支付单。
func (s *Service) loadPayment(ctx context.Context, paymentID string) (*Payment, error) {
	tenantID := tenant.FromContext(ctx)
	p, err := scanPayment(s.D.Q(ctx).QueryRow(ctx, `SELECT `+paymentCols+` FROM payment.payments WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, paymentID))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("payment not found")
		}
		return nil, err
	}
	return p, nil
}

// GetPayment 读取支付单（归属校验：他人订单一律 404）。
func (s *Service) GetPayment(ctx context.Context, paymentID, customerID string) (*Payment, error) {
	tenantID := tenant.FromContext(ctx)
	p, err := s.loadPayment(ctx, paymentID)
	if err != nil {
		return nil, err
	}
	var orderCustomerID *string
	if err := s.D.Q(ctx).QueryRow(ctx, `SELECT customer_id::text FROM orders.orders WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, p.OrderID).Scan(&orderCustomerID); err != nil {
		return nil, err
	}
	if orderCustomerID != nil && (customerID == "" || *orderCustomerID != customerID) {
		return nil, apperr.NotFound("payment not found")
	}
	return p, nil
}

// CallbackEvent 支付回调事件体（contracts PaymentCallbackRequest）。
type CallbackEvent struct {
	EventID       string    `json:"event_id"`
	PaymentID     string    `json:"payment_id"`
	OrderID       string    `json:"order_id"`
	Status        string    `json:"status"`
	AmountMinor   int64     `json:"amount_minor"`
	Currency      string    `json:"currency"`
	ProviderTxnID string    `json:"provider_txn_id"`
	FailureReason *string   `json:"failure_reason,omitempty"`
	OccurredAt    time.Time `json:"occurred_at"`
}

// CallbackResult 回调处理结果。
type CallbackResult struct {
	Received  bool
	Duplicate bool
}

// SandboxSign 生成沙箱回调签名（与 Webhook v1 同算法族）。
func (s *Service) SandboxSign(timestamp int64, body []byte) string {
	return webhook.Sign(s.SandboxSecret, timestamp, body)
}

func (s *Service) auditRejected(ctx context.Context, provider, reason, eventID, ip string) {
	tenantID := tenant.FromContext(ctx)
	_ = audit.Write(ctx, s.D, audit.Entry{
		TenantID: tenantID, ActorType: audit.ActorSystem, Action: "payment.callback.rejected",
		ResourceType: "payment_callback", ResourceID: eventID,
		After: map[string]any{"provider": provider, "reason": reason, "event_id": eventID}, IP: ip,
	})
}

// HandleCallback 处理支付网关回调：
//  1. 验签（HMAC + ±300s 时间窗）→ 失败 401 并记录安全审计；
//  2. 事件 ID 去重（(tenant_id, provider, event_id) 唯一）→ 重复返回 duplicate=true 不重复入账；
//  3. 金额/币种/订单归属校验 → 不符拒绝且不改变状态；
//  4. 本地事务：支付单/订单状态、库存提交、Outbox、状态历史、审计。
func (s *Service) HandleCallback(ctx context.Context, provider string, ts int64, signature string, rawBody []byte, evt CallbackEvent, now time.Time, ip string) (*CallbackResult, error) {
	tenantID := tenant.FromContext(ctx)
	if provider != "sandbox" {
		return nil, apperr.NotFound("unknown payment provider")
	}
	if !webhook.Verify(s.SandboxSecret, ts, rawBody, signature, now) {
		s.auditRejected(ctx, provider, "invalid_signature", evt.EventID, ip)
		return nil, apperr.New(apperr.CodeUnauthenticated, "invalid callback signature")
	}
	if !ids.Valid(evt.EventID) || !ids.Valid(evt.PaymentID) || !ids.Valid(evt.OrderID) {
		s.auditRejected(ctx, provider, "invalid_payload", evt.EventID, ip)
		return nil, apperr.InvalidFormat("event", "event_id, payment_id and order_id must be UUIDs")
	}
	switch evt.Status {
	case "succeeded", "failed", "expired":
	default:
		s.auditRejected(ctx, provider, "unsupported_status", evt.EventID, ip)
		return nil, apperr.New(apperr.CodeUnsupportedValue, "unsupported callback status")
	}
	result := &CallbackResult{Received: true}
	// 拒绝原因在事务外写审计：校验失败会回滚事务内的业务写与审计，因此先记录原因、回滚后独立落审计。
	rejected := ""
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		// 2. 事件去重
		var existingID string
		err := q.QueryRow(ctx, `
			SELECT id::text FROM payment.callback_events
			WHERE tenant_id = $1::uuid AND provider = $2 AND event_id = $3::uuid`, tenantID, provider, evt.EventID).Scan(&existingID)
		if err == nil {
			result.Duplicate = true
			return nil
		}
		if !db.IsNoRows(err) {
			return err
		}
		payloadJSON, _ := json.Marshal(evt)
		eventRowID := ids.New()
		if _, err := q.Exec(ctx, `
			INSERT INTO payment.callback_events (tenant_id, id, provider, event_id, payment_id, order_id, payload, outcome, processed, received_at)
			VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5::uuid, $6::uuid, $7::jsonb, 'received', FALSE, $8)`,
			tenantID, eventRowID, provider, evt.EventID, evt.PaymentID, evt.OrderID, string(payloadJSON), now.UTC()); err != nil {
			if _, ok := db.IsUniqueViolation(err); ok {
				result.Duplicate = true
				return nil
			}
			return err
		}
		// 3. 支付单与归属校验
		p, err := scanPayment(q.QueryRow(ctx, `SELECT `+paymentCols+` FROM payment.payments WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, evt.PaymentID))
		if err != nil {
			if db.IsNoRows(err) {
				rejected = "unknown_payment"
				return apperr.NotFound("payment not found")
			}
			return err
		}
		if p.OrderID != evt.OrderID {
			rejected = "order_mismatch"
			return apperr.New(apperr.CodeUnsupportedValue, "order_id does not match payment")
		}
		if evt.Status == "succeeded" && (evt.AmountMinor != p.AmountMinor || evt.Currency != p.Currency) {
			rejected = "amount_mismatch"
			return apperr.New(apperr.CodeUnsupportedValue, "amount or currency does not match payment")
		}
		finish := func(outcome string) error {
			_, err := q.Exec(ctx, `
				UPDATE payment.callback_events SET outcome = $4, processed = TRUE
				WHERE tenant_id = $1::uuid AND id = $2::uuid AND provider = $3`, tenantID, eventRowID, provider, outcome)
			return err
		}
		// 已成功支付单：重复成功回调（不同事件 ID）幂等忽略
		if p.Status == paymentdomain.PaymentSucceeded && evt.Status == "succeeded" {
			return finish("already_succeeded")
		}
		if !paymentdomain.CanTransitionPayment(p.Status, map[bool]string{true: paymentdomain.PaymentSucceeded, false: evt.Status}[evt.Status == "succeeded"]) {
			rejected = "invalid_state_transition"
			return apperr.New(apperr.CodeConflictState, "invalid payment state transition from "+p.Status)
		}
		switch evt.Status {
		case "succeeded":
			if evt.ProviderTxnID == "" {
				return apperr.Required("provider_txn_id")
			}
			paidAt := evt.OccurredAt.UTC()
			if paidAt.IsZero() {
				paidAt = now.UTC()
			}
			if _, err := q.Exec(ctx, `
				UPDATE payment.payments
				SET status = 'succeeded', external_txn_id = $3, succeeded_at = $4, updated_at = $5, failure_reason = NULL
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, p.ID, evt.ProviderTxnID, paidAt, now.UTC()); err != nil {
				if _, ok := db.IsUniqueViolation(err); ok {
					return apperr.New(apperr.CodeConflictState, "external transaction id already used")
				}
				return err
			}
			if err := s.Orders.MarkPaid(ctx, p.OrderID, p.ID, evt.AmountMinor, evt.Currency, paidAt); err != nil {
				return err
			}
			if _, err := outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
				TenantID: tenantID, AggregateType: "payment", AggregateID: p.ID, EventType: "payment.succeeded",
				Payload: map[string]any{
					"payment_id": p.ID, "order_id": p.OrderID, "provider": provider, "external_txn_id": evt.ProviderTxnID,
					"amount": map[string]any{"amount_minor": evt.AmountMinor, "currency": evt.Currency}, "succeeded_at": paidAt.Format(time.RFC3339),
				},
			}); err != nil {
				return err
			}
			if err := audit.Write(ctx, s.D, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorSystem, Action: "payment.succeeded",
				ResourceType: "payment", ResourceID: p.ID,
				Before: map[string]any{"status": p.Status}, After: map[string]any{"status": "succeeded", "order_id": p.OrderID, "amount_minor": evt.AmountMinor}, IP: ip,
			}); err != nil {
				return err
			}
			return finish("processed")
		case "failed":
			reason := "payment_failed"
			if evt.FailureReason != nil && *evt.FailureReason != "" {
				reason = *evt.FailureReason
			}
			if _, err := q.Exec(ctx, `
				UPDATE payment.payments SET status = 'failed', failure_reason = $3, updated_at = $4
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, p.ID, reason, now.UTC()); err != nil {
				return err
			}
			if err := s.Orders.MarkPaymentFailed(ctx, p.OrderID, "payment_failed:"+reason); err != nil {
				return err
			}
			if _, err := outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
				TenantID: tenantID, AggregateType: "payment", AggregateID: p.ID, EventType: "payment.failed",
				Payload: map[string]any{"payment_id": p.ID, "order_id": p.OrderID, "provider": provider, "reason": reason, "failed_at": now.UTC().Format(time.RFC3339)},
			}); err != nil {
				return err
			}
			if err := audit.Write(ctx, s.D, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorSystem, Action: "payment.failed",
				ResourceType: "payment", ResourceID: p.ID, Before: map[string]any{"status": p.Status}, After: map[string]any{"status": "failed", "reason": reason}, IP: ip,
			}); err != nil {
				return err
			}
			return finish("processed")
		default: // expired
			if _, err := q.Exec(ctx, `
				UPDATE payment.payments SET status = 'expired', updated_at = $3
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, p.ID, now.UTC()); err != nil {
				return err
			}
			if err := s.Orders.MarkPaymentExpired(ctx, p.OrderID); err != nil {
				return err
			}
			if err := audit.Write(ctx, s.D, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorSystem, Action: "payment.expired",
				ResourceType: "payment", ResourceID: p.ID, Before: map[string]any{"status": p.Status}, After: map[string]any{"status": "expired"}, IP: ip,
			}); err != nil {
				return err
			}
			return finish("processed")
		}
	})
	if rejected != "" {
		s.auditRejected(ctx, provider, rejected, evt.EventID, ip)
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

// ---------- 退款 ----------

// Refund 退款单。
type Refund struct {
	ID            string
	RefundNumber  string
	OrderID       string
	PaymentID     string
	Status        string
	AmountMinor   int64
	Currency      string
	Reason        string
	Restock       bool
	Allocations   []ordersapp.RefundAllocation
	FailureReason *string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	SucceededAt   *time.Time
}

const refundCols = `id::text, refund_number, order_id::text, payment_id::text, status, amount_minor, currency, reason, restock, allocations, failure_reason, created_at, updated_at, succeeded_at`

func scanRefund(row pgx.Row) (*Refund, error) {
	var r Refund
	var allocRaw []byte
	err := row.Scan(&r.ID, &r.RefundNumber, &r.OrderID, &r.PaymentID, &r.Status, &r.AmountMinor, &r.Currency, &r.Reason, &r.Restock, &allocRaw, &r.FailureReason, &r.CreatedAt, &r.UpdatedAt, &r.SucceededAt)
	if err != nil {
		return nil, err
	}
	r.Allocations = []ordersapp.RefundAllocation{}
	if len(allocRaw) > 0 {
		_ = json.Unmarshal(allocRaw, &r.Allocations)
	}
	return &r, nil
}

// GetRefund 读取退款单。
func (s *Service) GetRefund(ctx context.Context, refundID string) (*Refund, error) {
	tenantID := tenant.FromContext(ctx)
	r, err := scanRefund(s.D.Q(ctx).QueryRow(ctx, `SELECT `+refundCols+` FROM payment.refunds WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, refundID))
	if err != nil {
		if db.IsNoRows(err) {
			return nil, apperr.NotFound("refund not found")
		}
		return nil, err
	}
	return r, nil
}

// CreateRefundInput 创建退款入参。
type CreateRefundInput struct {
	OrderID        string
	AmountMinor    int64
	Currency       string
	Reason         string
	Restock        bool
	IdempotencyKey string
	ActorID        string
	RequestID      string
	IP             string
}

// sandboxFailPrefix 沙箱失败开关：reason 以该前缀开头时模拟退款网关失败（UC-RF-004）。
const sandboxFailPrefix = "sandbox_fail"

// CreateRefund 创建并处理退款（沙箱同步）：
//   - 校验订单已支付且退款金额不超过可退余额（已退 + 处理中 + 本次 ≤ 总额）；
//   - 按订单项占比分摊；同事务写退款单、订单退款状态、Outbox 与审计；
//   - 沙箱成功：状态 succeeded，回补库存（按比例，幂等），订单 payment_status/refund_status 更新为 partially_refunded/refunded；
//   - 沙箱失败：状态 failed，记录 failure_reason，订单标记 refund_status=failed，不误标已退款。
func (s *Service) CreateRefund(ctx context.Context, in CreateRefundInput) (*Refund, error) {
	tenantID := tenant.FromContext(ctx)
	if in.IdempotencyKey == "" {
		in.IdempotencyKey = ids.New()
	}
	if in.AmountMinor <= 0 {
		return nil, apperr.New(apperr.CodeOutOfRange, "amount_minor must be greater than zero")
	}
	var refundID string
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		q := s.D.Q(ctx)
		// 幂等：同订单同幂等键
		var existingID string
		err := q.QueryRow(ctx, `
			SELECT id::text FROM payment.refunds
			WHERE tenant_id = $1::uuid AND order_id = $2::uuid AND idempotency_key = $3`, tenantID, in.OrderID, in.IdempotencyKey).Scan(&existingID)
		if err == nil {
			refundID = existingID
			return nil
		}
		if !db.IsNoRows(err) {
			return err
		}
		var status, payStatus, refundStatus, orderCurrency, orderNumber string
		var grandTotal int64
		err = q.QueryRow(ctx, `
			SELECT status, payment_status, refund_status, currency, grand_total_minor, order_number
			FROM orders.orders WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, in.OrderID).
			Scan(&status, &payStatus, &refundStatus, &orderCurrency, &grandTotal, &orderNumber)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("order not found")
			}
			return err
		}
		if status == orderStatusPendingPayment || status == orderStatusCancelled {
			return apperr.New(apperr.CodeConflictState, "order is not paid and cannot be refunded")
		}
		if payStatus != orderPaySucceeded && payStatus != orderPayPartiallyRefunded {
			return apperr.New(apperr.CodeConflictState, "order payment is not in a refundable state")
		}
		if in.Currency != orderCurrency {
			return apperr.New(apperr.CodeUnsupportedValue, "currency does not match order")
		}
		var refundedSucceeded, pending int64
		if err := q.QueryRow(ctx, `
			SELECT COALESCE(SUM(amount_minor) FILTER (WHERE status = 'succeeded'), 0),
			       COALESCE(SUM(amount_minor) FILTER (WHERE status IN ('requested', 'processing')), 0)
			FROM payment.refunds WHERE tenant_id = $1::uuid AND order_id = $2::uuid`, tenantID, in.OrderID).Scan(&refundedSucceeded, &pending); err != nil {
			return err
		}
		if err := paymentdomain.CheckRefundable(grandTotal, refundedSucceeded, pending, in.AmountMinor); err != nil {
			return err
		}
		// 找到原成功支付单
		var paymentID string
		if err := q.QueryRow(ctx, `
			SELECT id::text FROM payment.payments
			WHERE tenant_id = $1::uuid AND order_id = $2::uuid AND status = 'succeeded'
			ORDER BY created_at DESC LIMIT 1`, tenantID, in.OrderID).Scan(&paymentID); err != nil {
			if db.IsNoRows(err) {
				return apperr.New(apperr.CodeConflictState, "no succeeded payment to refund")
			}
			return err
		}
		// 订单项分摊
		rows, err := q.Query(ctx, `
			SELECT id::text, sku_id::text, quantity, line_total_minor FROM orders.order_items
			WHERE tenant_id = $1::uuid AND order_id = $2::uuid ORDER BY created_at, id`, tenantID, in.OrderID)
		if err != nil {
			return err
		}
		type itemRow struct {
			id, skuID string
			qty       int
			lineTotal int64
		}
		var items []itemRow
		var shares []paymentdomain.ItemShare
		for rows.Next() {
			var it itemRow
			if err := rows.Scan(&it.id, &it.skuID, &it.qty, &it.lineTotal); err != nil {
				rows.Close()
				return err
			}
			items = append(items, it)
			shares = append(shares, paymentdomain.ItemShare{OrderItemID: it.id, LineTotal: it.lineTotal})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		allocs := paymentdomain.Allocate(in.AmountMinor, grandTotal, shares)
		orderAllocs := make([]ordersapp.RefundAllocation, 0, len(allocs))
		allocByItem := map[string]int64{}
		for _, a := range allocs {
			orderAllocs = append(orderAllocs, ordersapp.RefundAllocation{OrderItemID: a.OrderItemID, AmountMinor: a.AmountMinor})
			allocByItem[a.OrderItemID] += a.AmountMinor
		}
		allocJSON, _ := json.Marshal(orderAllocs)
		refundID = ids.New()
		now := s.now()
		refundNumber := fmt.Sprintf("RFD-%s-%s", now.Format("20060102"), strings.ToUpper(ids.RandomToken(4)))
		if _, err := q.Exec(ctx, `
			INSERT INTO payment.refunds (tenant_id, id, refund_number, order_id, payment_id, status, amount_minor, currency, reason, restock, allocations, idempotency_key, created_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5::uuid, 'requested', $6, $7, $8, $9, $10::jsonb, $11, $12, $12)`,
			tenantID, refundID, refundNumber, in.OrderID, paymentID, in.AmountMinor, in.Currency, in.Reason, in.Restock, string(allocJSON), in.IdempotencyKey, now); err != nil {
			if _, ok := db.IsUniqueViolation(err); ok {
				return apperr.New(apperr.CodeConflictDuplicate, "refund number conflict, retry")
			}
			return err
		}
		if err := s.Orders.MarkRefundRequested(ctx, in.OrderID); err != nil {
			return err
		}
		// 沙箱网关处理（本地事务内同步模拟；真实网关为异步 + 回调/对账）
		if _, err := q.Exec(ctx, `UPDATE payment.refunds SET status = 'processing', updated_at = now() WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, refundID); err != nil {
			return err
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(in.Reason)), sandboxFailPrefix) {
			failReason := "sandbox_gateway_failure"
			if _, err := q.Exec(ctx, `
				UPDATE payment.refunds SET status = 'failed', failure_reason = $3, updated_at = now()
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, refundID, failReason); err != nil {
				return err
			}
			if err := s.Orders.ApplyRefundResult(ctx, in.OrderID, refundID, in.AmountMinor, false, failReason); err != nil {
				return err
			}
			return audit.Write(ctx, s.D, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: in.ActorID, Action: "refund.failed",
				ResourceType: "refund", ResourceID: refundID,
				After:     map[string]any{"order_id": in.OrderID, "amount_minor": in.AmountMinor, "failure_reason": failReason},
				RequestID: in.RequestID, IP: in.IP,
			})
		}
		if _, err := q.Exec(ctx, `
			UPDATE payment.refunds SET status = 'succeeded', succeeded_at = $3, updated_at = $3
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, refundID, now); err != nil {
			return err
		}
		if err := s.Orders.ApplyRefundResult(ctx, in.OrderID, refundID, in.AmountMinor, true, ""); err != nil {
			return err
		}
		// 库存回补（按订单项分摊占比决定回补数量；全额退款时回补全部数量）
		if in.Restock && s.Inventory != nil {
			for _, it := range items {
				alloc := allocByItem[it.id]
				if alloc <= 0 {
					continue
				}
				restockQty := int64(it.qty)
				if alloc < it.lineTotal && it.lineTotal > 0 {
					restockQty = int64(it.qty) * alloc / it.lineTotal
				}
				if restockQty <= 0 {
					continue
				}
				if err := s.Inventory.RestockItem(ctx, in.OrderID, it.skuID, restockQty, "refund:"+refundID+":restock:"+it.skuID); err != nil {
					return err
				}
			}
		}
		if _, err := outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
			TenantID: tenantID, AggregateType: "refund", AggregateID: refundID, EventType: "refund.succeeded",
			Payload: map[string]any{
				"refund_id": refundID, "order_id": in.OrderID, "payment_id": paymentID,
				"amount": map[string]any{"amount_minor": in.AmountMinor, "currency": in.Currency}, "refunded_at": now.Format(time.RFC3339),
			},
		}); err != nil {
			return err
		}
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: in.ActorID, Action: "refund.succeeded",
			ResourceType: "refund", ResourceID: refundID,
			Before:    map[string]any{"order_payment_status": payStatus, "order_refund_status": refundStatus},
			After:     map[string]any{"order_id": in.OrderID, "order_number": orderNumber, "amount_minor": in.AmountMinor, "restock": in.Restock},
			RequestID: in.RequestID, IP: in.IP,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.GetRefund(ctx, refundID)
}

var _ = errors.Is
