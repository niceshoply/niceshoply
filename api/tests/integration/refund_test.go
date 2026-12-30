//go:build integration

// spec: UC-RF-001, UC-RF-002, UC-RF-003, UC-RF-004
package integration

import (
	"net/http"
	"strings"
	"testing"

	"niceshoply/api/internal/platform/ids"
)

// UC-RF-001：未支付取消释放库存、写流水与状态历史/Outbox/审计，不产生退款单。
func TestCancelUnpaidOrderReleasesStockWithoutRefund(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "cancel-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Cancel Tee", "取消商品", 1700, 8, "USD")
	c := registerCustomer(t, "cancel")
	sku := p.SKUs[0]
	order := placeOrder(t, p, sku.Code, 2, "", &c)
	oid := s(order["id"])
	st, pay := createPayment(t, c.Hdr, oid)
	wantStatus(t, st, 201, pay, "create payment")
	oh0, rs0 := invRow(t, sku.ID)
	if rs0 != 2 {
		t.Fatalf("expected reserved 2, got %d", rs0)
	}
	// 游客/其他会员无法取消（由 UC-AUTH-003 覆盖）；本人取消待支付订单
	st, cancelled := api(t, http.MethodPost, "/api/v1/orders/"+oid+"/cancel", map[string]any{"reason": "changed_mind"}, with(c.Hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, cancelled, "cancel unpaid order")
	if s(cancelled["status"]) != "cancelled" || cancelled["cancelled_at"] == nil {
		t.Fatalf("order not cancelled: %v", cancelled)
	}
	// 库存释放，on_hand 不变，流水/预占记录
	oh, rs := invRow(t, sku.ID)
	if oh != oh0 || rs != rs0-2 {
		t.Fatalf("stock not released: on_hand=%d reserved=%d want %d/%d", oh, rs, oh0, rs0-2)
	}
	if got := sqlInt(t, `SELECT count(*) FROM inventory.reservations WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND status='released'`, tid(), oid); got != 1 {
		t.Fatalf("reservation not released: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM inventory.ledger WHERE tenant_id=$1::uuid AND business_key=$2 AND delta_reserved=-2`, tid(), "order:"+oid+":release:"+sku.ID); got != 1 {
		t.Fatalf("release ledger missing: %d", got)
	}
	// 无退款单、无 refund 事件
	if got := sqlInt(t, `SELECT count(*) FROM payment.refunds WHERE tenant_id=$1::uuid AND order_id=$2::uuid`, tid(), oid); got != 0 {
		t.Fatalf("cancelled unpaid order produced refund rows: %d", got)
	}
	// 历史、Outbox、审计
	if got := sqlInt(t, `SELECT count(*) FROM orders.status_history WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND from_value='pending_payment' AND to_value='cancelled' AND changed_by LIKE 'customer:%'`, tid(), oid); got != 1 {
		t.Fatalf("cancel history missing: %d", got)
	}
	if got := outflowCount(t, "order.cancelled", oid); got != 1 {
		t.Fatalf("order.cancelled event missing: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id=$1::uuid AND action='order.cancelled' AND resource_id=$2`, tid(), oid); got != 1 {
		t.Fatalf("order.cancelled audit missing: %d", got)
	}
	// 重复取消 → 409 CONFLICT_STATE（状态机：仅 pending_payment 可取消）
	st, again := api(t, http.MethodPost, "/api/v1/orders/"+oid+"/cancel", map[string]any{"reason": "again"}, with(c.Hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, again, "cancel twice")
	wantErrCode(t, again, "CONFLICT_STATE")
	// Worker 运行后：已取消订单关联的 pending 支付单过期（不产生成功支付）
	runWorkerOnce(t)
	st, pg := api(t, http.MethodGet, "/api/v1/payments/"+s(pay["id"]), nil, c.Hdr)
	wantStatus(t, st, 200, pg, "payment after cancel+worker")
	if s(pg["status"]) != "expired" {
		t.Fatalf("pending payment not expired after order cancel: %v", pg["status"])
	}
	if got := sqlInt(t, `SELECT count(*) FROM payment.refunds WHERE tenant_id=$1::uuid AND order_id=$2::uuid`, tid(), oid); got != 0 {
		t.Fatalf("unexpected refund rows: %d", got)
	}
}

// UC-RF-002：已支付全额退款：退款单/支付流水/订单退款状态正确，库存回补，审计完整。
func TestFullRefundRestocksAndAudits(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "rfull-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Refund Tee", "全额退款商品", 1500, 10, "USD")
	c := registerCustomer(t, "rfull")
	sku := p.SKUs[0]
	order := placeOrder(t, p, sku.Code, 2, "", &c)
	oid := s(order["id"])
	payOrder(t, c.Hdr, order)
	ohAfterPay, rsAfterPay := invRow(t, sku.ID)
	total := int64(3500) // 2*1500 + 500 shipping
	if n(m(order["grand_total"])["amount_minor"]) != total {
		t.Fatalf("unexpected order total: %v", order["grand_total"])
	}
	// 全额退款 + 回补库存
	st, rf := api(t, http.MethodPost, "/api/admin/v1/orders/"+oid+"/refunds", map[string]any{
		"amount_minor": total, "currency": "USD", "reason": "customer_return", "restock": true,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, rf, "full refund")
	if s(rf["status"]) != "succeeded" || n(m(rf["amount"])["amount_minor"]) != total || !strings.HasPrefix(s(rf["refund_number"]), "RFD-") {
		t.Fatalf("refund result wrong: %v", rf)
	}
	allocs := list(rf["allocations"])
	var allocSum int64
	for _, a := range allocs {
		allocSum += n(m(m(a)["amount"])["amount_minor"])
	}
	if len(allocs) == 0 || allocSum != total {
		t.Fatalf("allocations must sum to refund amount: %v", allocs)
	}
	// 订单：payment_status=refunded、refund_status=refunded；order_status 保持 paid（退款不是订单状态）
	st, o := api(t, http.MethodGet, "/api/admin/v1/orders/"+oid, nil, adminHdr)
	wantStatus(t, st, 200, o, "admin order after refund")
	if s(o["payment_status"]) != "refunded" || s(o["refund_status"]) != "refunded" {
		t.Fatalf("order refund status wrong: payment=%v refund=%v", o["payment_status"], o["refund_status"])
	}
	if s(o["status"]) != "paid" {
		t.Fatalf("order_status must stay paid (not a refund state): %v", o["status"])
	}
	// 退款单持久化 succeeded + 支付流水关联
	rfID := s(rf["id"])
	if got := sqlInt(t, `SELECT count(*) FROM payment.refunds WHERE tenant_id=$1::uuid AND id=$2::uuid AND status='succeeded' AND order_id=$3::uuid`, tid(), rfID, oid); got != 1 {
		t.Fatalf("refund row not succeeded: %d", got)
	}
	// 库存回补：on_hand 回到支付前（+2），reserved 不变；流水 restock 记录
	oh, rs := invRow(t, sku.ID)
	if oh != ohAfterPay+2 || rs != rsAfterPay {
		t.Fatalf("stock not restocked: on_hand=%d reserved=%d want %d/%d", oh, rs, ohAfterPay+2, rsAfterPay)
	}
	if got := sqlInt(t, `SELECT count(*) FROM inventory.ledger WHERE tenant_id=$1::uuid AND business_key=$2 AND delta_on_hand=2`, tid(), "refund:"+rfID+":restock:"+sku.ID); got != 1 {
		t.Fatalf("restock ledger missing: %d", got)
	}
	// Outbox 与审计完整
	if got := outflowCount(t, "refund.succeeded", rfID); got != 1 {
		t.Fatalf("refund.succeeded event missing: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id=$1::uuid AND action='refund.succeeded' AND resource_id=$2`, tid(), rfID); got != 1 {
		t.Fatalf("refund.succeeded audit missing: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id=$1::uuid AND action='order.refund_applied' AND resource_id=$2`, tid(), oid); got < 1 {
		t.Fatalf("order.refund_applied audit missing: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM orders.status_history WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND field='refund_status' AND to_value='refunded'`, tid(), oid); got != 1 {
		t.Fatalf("refund_status history missing: %d", got)
	}
	// 已全额退款后再退款 → 409 CONFLICT_STATE（订单已不处于可退款状态，不可超额）
	st, over := api(t, http.MethodPost, "/api/admin/v1/orders/"+oid+"/refunds", map[string]any{
		"amount_minor": 1, "currency": "USD", "reason": "again",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 409, over, "refund after full refund")
	wantErrCode(t, over, "CONFLICT_STATE")
}

// UC-RF-003：部分退款重复请求幂等、不超额；分摊明细可追溯；后续可退剩余金额。
func TestPartialRefundIdempotentNoOverRefund(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "rpart-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Partial Refund Tee", "部分退款商品", 2000, 10, "USD")
	c := registerCustomer(t, "rpart")
	sku := p.SKUs[0]
	order := placeOrder(t, p, sku.Code, 2, "", &c)
	oid := s(order["id"])
	payOrder(t, c.Hdr, order)
	total := int64(4500) // 4000 + 500
	itemID := s(m(list(order["items"])[0])["id"])
	key := idemKey()
	st, r1 := api(t, http.MethodPost, "/api/admin/v1/orders/"+oid+"/refunds", map[string]any{
		"amount_minor": 500, "currency": "USD", "reason": "goodwill",
	}, with(adminHdr, "Idempotency-Key", key))
	wantStatus(t, st, 201, r1, "partial refund")
	if s(r1["status"]) != "succeeded" || n(m(r1["amount"])["amount_minor"]) != 500 {
		t.Fatalf("partial refund wrong: %v", r1)
	}
	allocs := list(r1["allocations"])
	if len(allocs) != 1 || s(m(allocs[0])["order_item_id"]) != itemID || n(m(m(allocs[0])["amount"])["amount_minor"]) != 500 {
		t.Fatalf("allocation not traceable to order item: %v", allocs)
	}
	// 幂等重放（同 Idempotency-Key 同载荷）→ 同一退款单，不重复退款
	st, r1b := api(t, http.MethodPost, "/api/admin/v1/orders/"+oid+"/refunds", map[string]any{
		"amount_minor": 500, "currency": "USD", "reason": "goodwill",
	}, with(adminHdr, "Idempotency-Key", key))
	wantStatus(t, st, 201, r1b, "refund replay")
	if s(r1b["id"]) != s(r1["id"]) {
		t.Fatalf("idempotent replay created another refund: %v vs %v", r1["id"], r1b["id"])
	}
	if got := sqlInt(t, `SELECT count(*) FROM payment.refunds WHERE tenant_id=$1::uuid AND order_id=$2::uuid`, tid(), oid); got != 1 {
		t.Fatalf("expected 1 refund row, got %d", got)
	}
	// 订单部分退款状态
	st, o := api(t, http.MethodGet, "/api/admin/v1/orders/"+oid, nil, adminHdr)
	wantStatus(t, st, 200, o, "order partially refunded")
	if s(o["payment_status"]) != "partially_refunded" || s(o["refund_status"]) != "partially_refunded" {
		t.Fatalf("order partial refund status wrong: %v/%v", o["payment_status"], o["refund_status"])
	}
	// 超额：剩余可退 4000，请求 4001 → 422，不产生退款单
	st, over := api(t, http.MethodPost, "/api/admin/v1/orders/"+oid+"/refunds", map[string]any{
		"amount_minor": total - 500 + 1, "currency": "USD", "reason": "too much",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, over, "over refund")
	wantErrCode(t, over, "VALIDATION_OUT_OF_RANGE")
	if got := sqlInt(t, `SELECT count(*) FROM payment.refunds WHERE tenant_id=$1::uuid AND order_id=$2::uuid`, tid(), oid); got != 1 {
		t.Fatalf("over-refund created refund row: %d", got)
	}
	// 非法金额（0/负数/币种不符）拒绝
	for _, body := range []map[string]any{
		{"amount_minor": 0, "currency": "USD", "reason": "zero"},
		{"amount_minor": -5, "currency": "USD", "reason": "neg"},
		{"amount_minor": 100, "currency": "EUR", "reason": "currency"},
	} {
		st, _ := api(t, http.MethodPost, "/api/admin/v1/orders/"+oid+"/refunds", body, with(adminHdr, "Idempotency-Key", idemKey()))
		if st == 201 {
			t.Fatalf("invalid refund accepted: %v", body)
		}
	}
	// 退款剩余全额 → 订单 refunded；两次退款合计等于订单总额
	st, r2 := api(t, http.MethodPost, "/api/admin/v1/orders/"+oid+"/refunds", map[string]any{
		"amount_minor": total - 500, "currency": "USD", "reason": "rest",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, r2, "remaining refund")
	st, o2 := api(t, http.MethodGet, "/api/admin/v1/orders/"+oid, nil, adminHdr)
	wantStatus(t, st, 200, o2, "order refunded")
	if s(o2["payment_status"]) != "refunded" || s(o2["refund_status"]) != "refunded" {
		t.Fatalf("order not fully refunded: %v/%v", o2["payment_status"], o2["refund_status"])
	}
	if got := sqlInt(t, `SELECT COALESCE(SUM(amount_minor),0) FROM payment.refunds WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND status='succeeded'`, tid(), oid); got != total {
		t.Fatalf("succeeded refunds sum=%d want %d", got, total)
	}
	if got := outflowCount(t, "refund.succeeded", s(r1["id"])); got != 1 {
		t.Fatalf("refund.succeeded event count wrong: %d", got)
	}
	if got := outflowCount(t, "refund.succeeded", s(r2["id"])); got != 1 {
		t.Fatalf("refund.succeeded event count wrong: %d", got)
	}
}

// UC-RF-004：退款网关失败时退款单标记 failed，不误标为已退款；订单可继续重试退款成功。
func TestRefundGatewayFailureNotMarkedRefunded(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "rfail-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Refund Fail Tee", "退款失败商品", 1800, 10, "USD")
	c := registerCustomer(t, "rfail")
	sku := p.SKUs[0]
	order := placeOrder(t, p, sku.Code, 1, "", &c)
	oid := s(order["id"])
	payOrder(t, c.Hdr, order)
	oh0, rs0 := invRow(t, sku.ID)

	// 沙箱网关模拟失败（reason 前缀 sandbox_fail）
	key := idemKey()
	st, rf := api(t, http.MethodPost, "/api/admin/v1/orders/"+oid+"/refunds", map[string]any{
		"amount_minor": 800, "currency": "USD", "reason": "sandbox_fail: card declined", "restock": true,
	}, with(adminHdr, "Idempotency-Key", key))
	wantStatus(t, st, 201, rf, "failed refund recorded")
	if s(rf["status"]) != "failed" || s(rf["failure_reason"]) == "" {
		t.Fatalf("refund should be failed with reason: %v", rf)
	}
	// 订单：refund_status=failed，payment_status 保持 succeeded（未误标已退款）
	st, o := api(t, http.MethodGet, "/api/admin/v1/orders/"+oid, nil, adminHdr)
	wantStatus(t, st, 200, o, "order after failed refund")
	if s(o["refund_status"]) != "failed" || s(o["payment_status"]) != "succeeded" {
		t.Fatalf("order state wrong after failed refund: refund=%v payment=%v", o["refund_status"], o["payment_status"])
	}
	// 库存未回补、无成功事件、有失败审计
	if oh, rs := invRow(t, sku.ID); oh != oh0 || rs != rs0 {
		t.Fatalf("failed refund restocked inventory: %d/%d → %d/%d", oh0, rs0, oh, rs)
	}
	if got := outflowCount(t, "refund.succeeded", s(rf["id"])); got != 0 {
		t.Fatalf("failed refund emitted refund.succeeded: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id=$1::uuid AND action='refund.failed' AND resource_id=$2`, tid(), s(rf["id"])); got != 1 {
		t.Fatalf("refund.failed audit missing: %d", got)
	}
	// 失败退款同键重放幂等
	st, rfb := api(t, http.MethodPost, "/api/admin/v1/orders/"+oid+"/refunds", map[string]any{
		"amount_minor": 800, "currency": "USD", "reason": "sandbox_fail: card declined", "restock": true,
	}, with(adminHdr, "Idempotency-Key", key))
	wantStatus(t, st, 201, rfb, "failed refund replay")
	if s(rfb["id"]) != s(rf["id"]) || s(rfb["status"]) != "failed" {
		t.Fatalf("failed refund replay wrong: %v", rfb)
	}
	// 重试（新幂等键，正常原因）→ 成功；订单进入部分退款；金额按全额可退（失败单不占用额度）
	st, r2 := api(t, http.MethodPost, "/api/admin/v1/orders/"+oid+"/refunds", map[string]any{
		"amount_minor": 800, "currency": "USD", "reason": "retry_ok",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, r2, "retry refund")
	if s(r2["status"]) != "succeeded" {
		t.Fatalf("retry refund not succeeded: %v", r2)
	}
	st, o2 := api(t, http.MethodGet, "/api/admin/v1/orders/"+oid, nil, adminHdr)
	wantStatus(t, st, 200, o2, "order after retry")
	if s(o2["refund_status"]) != "partially_refunded" || s(o2["payment_status"]) != "partially_refunded" {
		t.Fatalf("order state after retry wrong: refund=%v payment=%v", o2["refund_status"], o2["payment_status"])
	}
	// 800/2300 的部分退款不回补整件库存（按分摊比例向下取整为 0）；失败单未回补、成功单未误回补
	if oh, rs := invRow(t, sku.ID); oh != oh0 || rs != rs0 {
		t.Fatalf("inventory changed unexpectedly by partial refund: %d/%d want %d/%d", oh, rs, oh0, rs0)
	}
}
