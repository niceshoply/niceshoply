package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	ordersdomain "niceshoply/api/internal/orders/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/outbox"
	"niceshoply/api/internal/platform/tenant"
)

func base64Encode(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func decodeCursor(c string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, "", apperr.InvalidFormat("cursor", "invalid cursor")
	}
	parts := strings.SplitN(string(b), "|", 2)
	if len(parts) != 2 || !ids.Valid(parts[1]) {
		return time.Time{}, "", apperr.InvalidFormat("cursor", "invalid cursor")
	}
	t, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", apperr.InvalidFormat("cursor", "invalid cursor")
	}
	return t, parts[1], nil
}

func (s *Service) addHistory(ctx context.Context, tenantID, orderID, field, from, to, reason, changedBy string, at time.Time) error {
	_, err := s.D.Q(ctx).Exec(ctx, `
		INSERT INTO orders.status_history (tenant_id, id, order_id, field, from_value, to_value, reason, changed_by, changed_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9)`,
		tenantID, ids.New(), orderID, field, from, to, reason, changedBy, at)
	return err
}

// CancelInput 取消订单入参。
type CancelInput struct {
	OrderID   string
	Reason    string
	ActorKind string // customer | admin | system
	ActorID   string
	RequestID string
	IP        string
}

// CancelOrder 取消待支付订单：释放预占并写库存流水、状态历史、Outbox、审计。
// 已支付订单不可直接取消（需走退款）；会员只能取消自己的订单（否则 404）。
func (s *Service) CancelOrder(ctx context.Context, in CancelInput) (*Order, error) {
	tenantID := tenant.FromContext(ctx)
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		reason = "cancelled_by_" + in.ActorKind
	}
	if len(reason) > 500 {
		return nil, apperr.New(apperr.CodeOutOfRange, "reason too long")
	}
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		var status string
		var customerID *string
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT status, customer_id::text FROM orders.orders
			WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, in.OrderID).Scan(&status, &customerID)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("order not found")
			}
			return err
		}
		if in.ActorKind == "customer" {
			if customerID == nil || *customerID != in.ActorID {
				return apperr.NotFound("order not found")
			}
		}
		if !ordersdomain.CanCancelOrder(status) {
			return apperr.New(apperr.CodeConflictState, "order cannot be cancelled in status "+status)
		}
		if err := s.Inventory.Release(ctx, in.OrderID, "cancel:"+in.ActorKind+":"+reason); err != nil {
			return err
		}
		now := s.now()
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE orders.orders SET status = 'cancelled', cancelled_at = $3, version = version + 1, updated_at = $3
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, in.OrderID, now); err != nil {
			return err
		}
		changedBy := in.ActorKind
		if in.ActorID != "" {
			changedBy = in.ActorKind + ":" + in.ActorID
		}
		if err := s.addHistory(ctx, tenantID, in.OrderID, "order_status", ordersdomain.OrderPendingPayment, ordersdomain.OrderCancelled, reason, changedBy, now); err != nil {
			return err
		}
		if _, err := outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
			TenantID: tenantID, AggregateType: "order", AggregateID: in.OrderID, EventType: "order.cancelled",
			Payload: map[string]any{"order_id": in.OrderID, "reason": reason, "cancelled_by": in.ActorKind, "cancelled_at": now.Format(time.RFC3339)},
		}); err != nil {
			return err
		}
		auditActor := audit.ActorSystem
		switch in.ActorKind {
		case "customer":
			auditActor = audit.ActorCustomer
		case "admin":
			auditActor = audit.ActorAdmin
		}
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: auditActor, ActorID: in.ActorID, Action: "order.cancelled",
			ResourceType: "order", ResourceID: in.OrderID,
			Before: map[string]any{"status": status}, After: map[string]any{"status": "cancelled", "reason": reason},
			RequestID: in.RequestID, IP: in.IP,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.loadOrder(ctx, in.OrderID, in.ActorKind != "customer")
}

// ExpireOrders 超时未支付订单自动取消（Worker 周期调用）：释放预占、写流水、状态可审计。
func (s *Service) ExpireOrders(ctx context.Context, now time.Time) (int, error) {
	tenantID := tenant.FromContext(ctx)
	cutoff := now.UTC().Add(-s.OrderTTL)
	rows, err := s.D.Q(ctx).Query(ctx, `
		SELECT id::text FROM orders.orders
		WHERE tenant_id = $1::uuid AND status = 'pending_payment' AND created_at < $2
		ORDER BY created_at LIMIT 50`, tenantID, cutoff)
	if err != nil {
		return 0, err
	}
	var orderIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		orderIDs = append(orderIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	count := 0
	for _, id := range orderIDs {
		cancelled := false
		err := s.D.InTx(ctx, func(ctx context.Context) error {
			var status string
			var createdAt time.Time
			err := s.D.Q(ctx).QueryRow(ctx, `
				SELECT status, created_at FROM orders.orders
				WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, id).Scan(&status, &createdAt)
			if err != nil {
				if db.IsNoRows(err) {
					return nil
				}
				return err
			}
			if status != ordersdomain.OrderPendingPayment || !createdAt.Before(cutoff) {
				return nil
			}
			if err := s.Inventory.Release(ctx, id, "payment_timeout"); err != nil {
				return err
			}
			if _, err := s.D.Q(ctx).Exec(ctx, `
				UPDATE orders.orders SET status = 'cancelled', cancelled_at = $3, version = version + 1, updated_at = $3
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, id, now.UTC()); err != nil {
				return err
			}
			if err := s.addHistory(ctx, tenantID, id, "order_status", ordersdomain.OrderPendingPayment, ordersdomain.OrderCancelled, "payment_timeout", "system", now.UTC()); err != nil {
				return err
			}
			if _, err := outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
				TenantID: tenantID, AggregateType: "order", AggregateID: id, EventType: "order.cancelled",
				Payload: map[string]any{"order_id": id, "reason": "payment_timeout", "cancelled_by": "system", "cancelled_at": now.UTC().Format(time.RFC3339)},
			}); err != nil {
				return err
			}
			if err := audit.Write(ctx, s.D, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorSystem, Action: "order.cancelled",
				ResourceType: "order", ResourceID: id,
				Before: map[string]any{"status": status}, After: map[string]any{"status": "cancelled", "reason": "payment_timeout"},
			}); err != nil {
				return err
			}
			cancelled = true
			return nil
		})
		if err != nil {
			return count, err
		}
		if cancelled {
			count++
		}
	}
	return count, nil
}

// MarkPaymentPending 支付意图创建后：unpaid → pending（幂等）。
func (s *Service) MarkPaymentPending(ctx context.Context, orderID string) error {
	tenantID := tenant.FromContext(ctx)
	return s.D.InTx(ctx, func(ctx context.Context) error {
		var status, payStatus string
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT status, payment_status FROM orders.orders WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, orderID).Scan(&status, &payStatus)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("order not found")
			}
			return err
		}
		if status != ordersdomain.OrderPendingPayment || payStatus != ordersdomain.PayUnpaid {
			return nil
		}
		if !ordersdomain.CanTransitionPaymentStatus(payStatus, ordersdomain.PayPending) {
			return nil
		}
		now := s.now()
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE orders.orders SET payment_status = 'pending', version = version + 1, updated_at = $3
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, orderID, now); err != nil {
			return err
		}
		return s.addHistory(ctx, tenantID, orderID, "payment_status", payStatus, ordersdomain.PayPending, "payment_intent_created", "system", now)
	})
}

// MarkPaymentFailed 支付失败（pending → failed）；订单仍为待支付，可重新发起支付。
func (s *Service) MarkPaymentFailed(ctx context.Context, orderID, reason string) error {
	tenantID := tenant.FromContext(ctx)
	return s.D.InTx(ctx, func(ctx context.Context) error {
		var status, payStatus string
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT status, payment_status FROM orders.orders WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, orderID).Scan(&status, &payStatus)
		if err != nil {
			if db.IsNoRows(err) {
				return nil
			}
			return err
		}
		if status != ordersdomain.OrderPendingPayment || payStatus != ordersdomain.PayPending {
			return nil
		}
		if !ordersdomain.CanTransitionPaymentStatus(payStatus, ordersdomain.PayFailed) {
			return nil
		}
		now := s.now()
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE orders.orders SET payment_status = 'failed', version = version + 1, updated_at = $3
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, orderID, now); err != nil {
			return err
		}
		return s.addHistory(ctx, tenantID, orderID, "payment_status", payStatus, ordersdomain.PayFailed, reason, "system", now)
	})
}

// MarkPaymentExpired 支付单过期（pending → expired）；订单仍为待支付，可由超时任务取消。
func (s *Service) MarkPaymentExpired(ctx context.Context, orderID string) error {
	tenantID := tenant.FromContext(ctx)
	return s.D.InTx(ctx, func(ctx context.Context) error {
		var status, payStatus string
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT status, payment_status FROM orders.orders WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, orderID).Scan(&status, &payStatus)
		if err != nil {
			if db.IsNoRows(err) {
				return nil
			}
			return err
		}
		if (status != ordersdomain.OrderPendingPayment && status != ordersdomain.OrderCancelled) || payStatus != ordersdomain.PayPending {
			return nil
		}
		if !ordersdomain.CanTransitionPaymentStatus(payStatus, ordersdomain.PayExpired) {
			return nil
		}
		now := s.now()
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE orders.orders SET payment_status = 'expired', version = version + 1, updated_at = $3
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, orderID, now); err != nil {
			return err
		}
		return s.addHistory(ctx, tenantID, orderID, "payment_status", payStatus, ordersdomain.PayExpired, "payment_expired", "system", now)
	})
}

// MarkPaid 支付成功入账（由支付回调驱动，幂等由回调事件去重与状态机双重保证）。
// 校验金额/币种与订单一致；提交库存预占；写状态历史与 Outbox（order.paid）。
func (s *Service) MarkPaid(ctx context.Context, orderID, paymentID string, amountMinor int64, currency string, paidAt time.Time) error {
	tenantID := tenant.FromContext(ctx)
	return s.D.InTx(ctx, func(ctx context.Context) error {
		var status, payStatus, orderNumber, orderCurrency string
		var grandTotal int64
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT status, payment_status, order_number, currency, grand_total_minor
			FROM orders.orders WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, orderID).
			Scan(&status, &payStatus, &orderNumber, &orderCurrency, &grandTotal)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("order not found")
			}
			return err
		}
		if amountMinor != grandTotal || currency != orderCurrency {
			return apperr.New(apperr.CodeUnsupportedValue, "payment amount or currency does not match order")
		}
		if status != ordersdomain.OrderPendingPayment {
			return apperr.New(apperr.CodeConflictState, "order cannot be paid in status "+status)
		}
		if !ordersdomain.CanTransitionOrder(status, ordersdomain.OrderPaid) || !ordersdomain.CanTransitionPaymentStatus(payStatus, ordersdomain.PaySucceeded) {
			return apperr.New(apperr.CodeConflictState, "invalid order/payment state transition")
		}
		now := s.now()
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE orders.orders
			SET status = 'paid', payment_status = 'succeeded', paid_at = $3, version = version + 1, updated_at = $4
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, orderID, paidAt.UTC(), now); err != nil {
			return err
		}
		if err := s.Inventory.Commit(ctx, orderID); err != nil {
			return err
		}
		if err := s.addHistory(ctx, tenantID, orderID, "order_status", ordersdomain.OrderPendingPayment, ordersdomain.OrderPaid, "payment_succeeded", "system", now); err != nil {
			return err
		}
		if err := s.addHistory(ctx, tenantID, orderID, "payment_status", payStatus, ordersdomain.PaySucceeded, "payment_succeeded", "system", now); err != nil {
			return err
		}
		if _, err := outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
			TenantID: tenantID, AggregateType: "order", AggregateID: orderID, EventType: "order.paid",
			Payload: map[string]any{
				"order_id": orderID, "order_number": orderNumber, "payment_id": paymentID,
				"paid_amount": map[string]any{"amount_minor": amountMinor, "currency": currency},
				"paid_at":     paidAt.UTC().Format(time.RFC3339),
			},
		}); err != nil {
			return err
		}
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorSystem, Action: "order.paid",
			ResourceType: "order", ResourceID: orderID,
			Before: map[string]any{"status": status, "payment_status": payStatus},
			After:  map[string]any{"status": "paid", "payment_status": "succeeded", "payment_id": paymentID},
		})
	})
}

// MarkRefundRequested 退款单创建后更新订单退款汇总状态（none/failed → requested）。
func (s *Service) MarkRefundRequested(ctx context.Context, orderID string) error {
	tenantID := tenant.FromContext(ctx)
	return s.D.InTx(ctx, func(ctx context.Context) error {
		var refundStatus, payStatus string
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT refund_status, payment_status FROM orders.orders WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, orderID).Scan(&refundStatus, &payStatus)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("order not found")
			}
			return err
		}
		if refundStatus == ordersdomain.RefundRequested || refundStatus == ordersdomain.RefundProcessing {
			return nil
		}
		if payStatus != ordersdomain.PaySucceeded && payStatus != ordersdomain.PayPartiallyRefunded {
			return apperr.New(apperr.CodeConflictState, "order is not in a refundable payment state")
		}
		now := s.now()
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE orders.orders SET refund_status = 'requested', version = version + 1, updated_at = $3
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, orderID, now); err != nil {
			return err
		}
		return s.addHistory(ctx, tenantID, orderID, "refund_status", refundStatus, ordersdomain.RefundRequested, "refund_requested", "system", now)
	})
}

// ApplyRefundResult 退款单终态回写订单：成功时按累计成功退款金额计算 partially_refunded / refunded；
// 失败时在没有其他处理中退款单的情况下标记 refund_status=failed（不误标为已退款）。
func (s *Service) ApplyRefundResult(ctx context.Context, orderID, refundID string, amountMinor int64, succeeded bool, reason string) error {
	tenantID := tenant.FromContext(ctx)
	return s.D.InTx(ctx, func(ctx context.Context) error {
		var grandTotal int64
		var payStatus, refundStatus, status string
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT grand_total_minor, payment_status, refund_status, status FROM orders.orders
			WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, orderID).Scan(&grandTotal, &payStatus, &refundStatus, &status)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("order not found")
			}
			return err
		}
		now := s.now()
		if succeeded {
			var refundedTotal int64
			if err := s.D.Q(ctx).QueryRow(ctx, `
				SELECT COALESCE(SUM(amount_minor), 0) FROM payment.refunds
				WHERE tenant_id = $1::uuid AND order_id = $2::uuid AND status = 'succeeded'`, tenantID, orderID).Scan(&refundedTotal); err != nil {
				return err
			}
			summary := ordersdomain.NextRefundSummary(grandTotal, refundedTotal)
			if summary == "" {
				return nil
			}
			if !ordersdomain.CanTransitionPaymentStatus(payStatus, summary) {
				return apperr.New(apperr.CodeConflictState, "invalid payment status transition for refund: "+payStatus+" -> "+summary)
			}
			if _, err := s.D.Q(ctx).Exec(ctx, `
				UPDATE orders.orders SET payment_status = $3, refund_status = $3, version = version + 1, updated_at = $4
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, orderID, summary, now); err != nil {
				return err
			}
			if payStatus != summary {
				if err := s.addHistory(ctx, tenantID, orderID, "payment_status", payStatus, summary, "refund_succeeded:"+refundID, "system", now); err != nil {
					return err
				}
			}
			if refundStatus != summary {
				if err := s.addHistory(ctx, tenantID, orderID, "refund_status", refundStatus, summary, "refund_succeeded:"+refundID, "system", now); err != nil {
					return err
				}
			}
			return audit.Write(ctx, s.D, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorSystem, Action: "order.refund_applied",
				ResourceType: "order", ResourceID: orderID,
				Before: map[string]any{"payment_status": payStatus, "refund_status": refundStatus},
				After:  map[string]any{"payment_status": summary, "refund_status": summary, "refund_id": refundID, "amount_minor": amountMinor},
			})
		}
		// 退款失败：仅当没有其他处理中的退款单时标记 failed
		if refundStatus != ordersdomain.RefundRequested && refundStatus != ordersdomain.RefundProcessing && refundStatus != ordersdomain.RefundFailed {
			return nil
		}
		var inFlight int
		if err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT count(*) FROM payment.refunds WHERE tenant_id = $1::uuid AND order_id = $2::uuid AND status IN ('requested', 'processing')`,
			tenantID, orderID).Scan(&inFlight); err != nil {
			return err
		}
		if inFlight > 0 {
			return nil
		}
		if refundStatus != ordersdomain.RefundFailed {
			if _, err := s.D.Q(ctx).Exec(ctx, `
				UPDATE orders.orders SET refund_status = 'failed', version = version + 1, updated_at = $3
				WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, orderID, now); err != nil {
				return err
			}
			if err := s.addHistory(ctx, tenantID, orderID, "refund_status", refundStatus, ordersdomain.RefundFailed, "refund_failed:"+reason, "system", now); err != nil {
				return err
			}
		}
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorSystem, Action: "order.refund_failed",
			ResourceType: "order", ResourceID: orderID,
			After: map[string]any{"refund_id": refundID, "reason": reason, "status": status},
		})
	})
}

// ShipInput 发货入参。
type ShipInput struct {
	OrderID        string
	Carrier        string
	TrackingNumber string
	ItemIDs        []string
	ActorID        string
	RequestID      string
	IP             string
}

// Ship 创建发货单：部分发货 → partially_fulfilled；全部发货 → 订单 fulfilled；paid 先转 processing。
func (s *Service) Ship(ctx context.Context, in ShipInput) (*Order, error) {
	tenantID := tenant.FromContext(ctx)
	in.Carrier = strings.TrimSpace(in.Carrier)
	in.TrackingNumber = strings.TrimSpace(in.TrackingNumber)
	if in.Carrier == "" {
		return nil, apperr.Required("carrier")
	}
	if in.TrackingNumber == "" {
		return nil, apperr.Required("tracking_number")
	}
	var shipmentID string
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		var status, fulStatus string
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT status, fulfillment_status FROM orders.orders
			WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, in.OrderID).Scan(&status, &fulStatus)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("order not found")
			}
			return err
		}
		if !ordersdomain.CanShip(status) {
			return apperr.New(apperr.CodeConflictState, "order cannot be shipped in status "+status)
		}
		// 订单项集合
		rows, err := s.D.Q(ctx).Query(ctx, `SELECT id::text FROM orders.order_items WHERE tenant_id = $1::uuid AND order_id = $2::uuid`, tenantID, in.OrderID)
		if err != nil {
			return err
		}
		itemSet := map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			itemSet[id] = true
		}
		rows.Close()
		wholeOrder := len(in.ItemIDs) == 0
		var shipItemIDs []string
		if wholeOrder {
			for id := range itemSet {
				shipItemIDs = append(shipItemIDs, id)
			}
		} else {
			for _, raw := range in.ItemIDs {
				id := ids.Normalize(raw)
				if id == "" || !itemSet[id] {
					return apperr.Validation("order_item_ids", "unknown order item "+raw)
				}
				shipItemIDs = append(shipItemIDs, id)
			}
		}
		// 已发货集合（历史发货单）
		shipped := map[string]bool{}
		hrows, err := s.D.Q(ctx).Query(ctx, `SELECT order_item_ids FROM orders.shipments WHERE tenant_id = $1::uuid AND order_id = $2::uuid`, tenantID, in.OrderID)
		if err != nil {
			return err
		}
		for hrows.Next() {
			var raw []byte
			if err := hrows.Scan(&raw); err != nil {
				hrows.Close()
				return err
			}
			if len(raw) == 0 || string(raw) == "null" {
				for id := range itemSet {
					shipped[id] = true
				}
				continue
			}
			var prev []string
			if json.Unmarshal(raw, &prev) == nil {
				for _, id := range prev {
					shipped[id] = true
				}
			}
		}
		hrows.Close()
		for _, id := range shipItemIDs {
			shipped[id] = true
		}
		shippedCount := 0
		for id := range itemSet {
			if shipped[id] {
				shippedCount++
			}
		}
		newFul := ordersdomain.NextFulfillmentStatus(shippedCount, len(itemSet))
		newStatus := status
		if newFul == ordersdomain.FulFulfilled {
			newStatus = ordersdomain.OrderFulfilled
			if !ordersdomain.CanTransitionOrder(status, ordersdomain.OrderFulfilled) {
				return apperr.New(apperr.CodeConflictState, "order cannot be fulfilled in status "+status)
			}
		} else if status == ordersdomain.OrderPaid {
			newStatus = ordersdomain.OrderProcessing
		}
		now := s.now()
		shipmentID = ids.New()
		var idsJSON any
		if !wholeOrder {
			b, _ := json.Marshal(shipItemIDs)
			idsJSON = string(b)
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `
			INSERT INTO orders.shipments (tenant_id, id, order_id, carrier, tracking_number, order_item_ids, shipped_at, created_by)
			VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6::jsonb, $7, $8)`,
			tenantID, shipmentID, in.OrderID, in.Carrier, in.TrackingNumber, idsJSON, now, "admin:"+in.ActorID); err != nil {
			return err
		}
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE orders.orders
			SET status = $3, fulfillment_status = $4,
			    fulfilled_at = CASE WHEN $4 = 'fulfilled' THEN $5 ELSE fulfilled_at END,
			    version = version + 1, updated_at = $5
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, in.OrderID, newStatus, newFul, now); err != nil {
			return err
		}
		if fulStatus != newFul {
			if err := s.addHistory(ctx, tenantID, in.OrderID, "fulfillment_status", fulStatus, newFul, "shipment_created", "admin:"+in.ActorID, now); err != nil {
				return err
			}
		}
		if status != newStatus {
			if err := s.addHistory(ctx, tenantID, in.OrderID, "order_status", status, newStatus, "shipment_created", "admin:"+in.ActorID, now); err != nil {
				return err
			}
		}
		if _, err := outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
			TenantID: tenantID, AggregateType: "order", AggregateID: in.OrderID, EventType: "order.fulfillment_shipped",
			Payload: map[string]any{
				"order_id": in.OrderID, "fulfillment_id": shipmentID, "carrier": in.Carrier,
				"tracking_number": in.TrackingNumber, "shipped_at": now.Format(time.RFC3339),
			},
		}); err != nil {
			return err
		}
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorAdmin, ActorID: in.ActorID, Action: "order.shipment.created",
			ResourceType: "order", ResourceID: in.OrderID,
			Before:    map[string]any{"status": status, "fulfillment_status": fulStatus},
			After:     map[string]any{"status": newStatus, "fulfillment_status": newFul, "shipment_id": shipmentID},
			RequestID: in.RequestID, IP: in.IP,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.loadOrder(ctx, in.OrderID, true)
}

// ConfirmReceipt 会员确认收货：fulfilled → completed。
func (s *Service) ConfirmReceipt(ctx context.Context, customerID, orderID, requestID, ip string) (*Order, error) {
	tenantID := tenant.FromContext(ctx)
	err := s.D.InTx(ctx, func(ctx context.Context) error {
		var status string
		var custID *string
		err := s.D.Q(ctx).QueryRow(ctx, `
			SELECT status, customer_id::text FROM orders.orders
			WHERE tenant_id = $1::uuid AND id = $2::uuid FOR UPDATE`, tenantID, orderID).Scan(&status, &custID)
		if err != nil {
			if db.IsNoRows(err) {
				return apperr.NotFound("order not found")
			}
			return err
		}
		if custID == nil || *custID != customerID {
			return apperr.NotFound("order not found")
		}
		if !ordersdomain.CanConfirmReceipt(status) {
			return apperr.New(apperr.CodeConflictState, "order cannot be confirmed in status "+status)
		}
		now := s.now()
		if _, err := s.D.Q(ctx).Exec(ctx, `
			UPDATE orders.orders SET status = 'completed', completed_at = $3, version = version + 1, updated_at = $3
			WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, orderID, now); err != nil {
			return err
		}
		if err := s.addHistory(ctx, tenantID, orderID, "order_status", ordersdomain.OrderFulfilled, ordersdomain.OrderCompleted, "customer_confirmed", "customer:"+customerID, now); err != nil {
			return err
		}
		if _, err := outbox.Enqueue(ctx, s.D, outbox.EnqueueInput{
			TenantID: tenantID, AggregateType: "order", AggregateID: orderID, EventType: "order.completed",
			Payload: map[string]any{"order_id": orderID, "completed_at": now.Format(time.RFC3339)},
		}); err != nil {
			return err
		}
		return audit.Write(ctx, s.D, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorCustomer, ActorID: customerID, Action: "order.completed",
			ResourceType: "order", ResourceID: orderID,
			Before: map[string]any{"status": status}, After: map[string]any{"status": "completed"}, RequestID: requestID, IP: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.loadOrder(ctx, orderID, false)
}

var _ = httpx.ClientIPFrom
