//go:build integration

// spec: UC-PAY-001, UC-PAY-002, UC-PAY-003, UC-PAY-004, UC-PAY-005
package integration

import (
	"net/http"
	"strings"
	"testing"

	"niceshoply/api/internal/platform/ids"
)

// UC-PAY-001：沙箱支付成功回调经验签+金额/订单校验后更新支付单/订单，提交库存，写 Outbox 与审计，进入待履约。
func TestSandboxCallbackSuccess(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "pay-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Pay Tee", "支付商品", 1999, 10, "USD")
	c := registerCustomer(t, "pay")
	sku := p.SKUs[0]
	order := placeOrder(t, p, sku.Code, 2, "", &c)
	oid := s(order["id"])
	oh0, rs0 := invRow(t, sku.ID)

	st, pay := createPayment(t, c.Hdr, oid)
	wantStatus(t, st, 201, pay, "create payment")
	if s(pay["status"]) != "pending" || n(m(pay["amount"])["amount_minor"]) != 4498 || !strings.Contains(s(pay["redirect_url"]), "/sandbox/pay/") {
		t.Fatalf("payment intent wrong: %v", pay)
	}
	payID := s(pay["id"])
	st, o1 := api(t, http.MethodGet, "/api/v1/orders/"+oid, nil, c.Hdr)
	wantStatus(t, st, 200, o1, "order after payment intent")
	if s(o1["payment_status"]) != "pending" || s(o1["status"]) != "pending_payment" {
		t.Fatalf("order should be pending_payment/payment pending: %v/%v", o1["status"], o1["payment_status"])
	}
	if got := sqlInt(t, `SELECT count(*) FROM orders.status_history WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND field='payment_status' AND from_value='unpaid' AND to_value='pending' AND reason='payment_intent_created'`, tid(), oid); got != 1 {
		t.Fatalf("payment_intent_created history missing: %d", got)
	}

	evt := callbackEvent(payID, oid, 4498, "USD", "succeeded")
	txnID := s(evt["provider_txn_id"])
	st, cb := sandboxCallbackSigned(t, evt)
	wantStatus(t, st, 200, cb, "success callback")
	if cb["received"] != true || cb["duplicate"] != false {
		t.Fatalf("callback ack wrong: %v", cb)
	}
	// 订单 → paid / payment_status=succeeded / paid_at；支付单 → succeeded + 外部流水号
	st, o2 := api(t, http.MethodGet, "/api/v1/orders/"+oid, nil, c.Hdr)
	wantStatus(t, st, 200, o2, "order paid")
	if s(o2["status"]) != "paid" || s(o2["payment_status"]) != "succeeded" || o2["paid_at"] == nil {
		t.Fatalf("order not paid: status=%v pay=%v paid_at=%v", o2["status"], o2["payment_status"], o2["paid_at"])
	}
	st, pget := api(t, http.MethodGet, "/api/v1/payments/"+payID, nil, c.Hdr)
	wantStatus(t, st, 200, pget, "get payment")
	if s(pget["status"]) != "succeeded" || pget["succeeded_at"] == nil {
		t.Fatalf("payment not succeeded: %v", pget)
	}
	if got := sqlInt(t, `SELECT count(*) FROM payment.payments WHERE tenant_id=$1::uuid AND id=$2::uuid AND status='succeeded' AND external_txn_id=$3`, tid(), payID, txnID); got != 1 {
		t.Fatalf("external txn id not persisted: %d", got)
	}
	// 库存：预占转提交（on_hand 减少 2，reserved 归零），预占记录 committed，流水 commit
	oh, rs := invRow(t, sku.ID)
	if oh != oh0-2 || rs != rs0-2 {
		t.Fatalf("inventory not committed: on_hand=%d reserved=%d want %d/%d", oh, rs, oh0-2, rs0-2)
	}
	if got := sqlInt(t, `SELECT count(*) FROM inventory.reservations WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND status='committed'`, tid(), oid); got != 1 {
		t.Fatalf("reservation not committed: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM inventory.ledger WHERE tenant_id=$1::uuid AND business_key=$2`, tid(), "order:"+oid+":commit:"+sku.ID); got != 1 {
		t.Fatalf("commit ledger entry missing: %d", got)
	}
	// Outbox 事件与审计
	if got := outflowCount(t, "payment.succeeded", payID); got != 1 {
		t.Fatalf("payment.succeeded outbox missing: %d", got)
	}
	if got := outflowCount(t, "order.paid", oid); got != 1 {
		t.Fatalf("order.paid outbox missing: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id=$1::uuid AND action='payment.succeeded' AND resource_id=$2`, tid(), payID); got != 1 {
		t.Fatalf("payment.succeeded audit missing: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM orders.status_history WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND from_value='pending_payment' AND to_value='paid' AND reason='payment_succeeded'`, tid(), oid); got != 1 {
		t.Fatalf("order paid history missing: %d", got)
	}
	// 已支付订单再创建支付意图被拒绝
	st, again := createPayment(t, c.Hdr, oid)
	if st == 201 {
		t.Fatalf("payment created for paid order: %v", again)
	}
}

// UC-PAY-002：重复回调同一事件幂等处理，不重复入账/扣库存/写事件。
func TestDuplicateCallbackIdempotent(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "dup-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Dup Pay Tee", "重复回调商品", 1500, 5, "USD")
	c := registerCustomer(t, "dup")
	sku := p.SKUs[0]
	order := placeOrder(t, p, sku.Code, 1, "", &c)
	oid := s(order["id"])
	st, pay := createPayment(t, c.Hdr, oid)
	wantStatus(t, st, 201, pay, "create payment")
	payID := s(pay["id"])
	evt := callbackEvent(payID, oid, 2000, "USD", "succeeded")
	st, cb1 := sandboxCallbackSigned(t, evt)
	wantStatus(t, st, 200, cb1, "first callback")
	if cb1["duplicate"] != false {
		t.Fatalf("first callback marked duplicate: %v", cb1)
	}
	oh1, rs1 := invRow(t, sku.ID)
	// 相同事件重放 3 次（含并发场景前顺序重放）
	for i := 0; i < 3; i++ {
		st, cb := sandboxCallbackSigned(t, evt)
		wantStatus(t, st, 200, cb, "duplicate callback")
		if cb["duplicate"] != true || cb["received"] != true {
			t.Fatalf("replay %d not marked duplicate: %v", i, cb)
		}
	}
	oh2, rs2 := invRow(t, sku.ID)
	if oh2 != oh1 || rs2 != rs1 {
		t.Fatalf("duplicate callback changed inventory: %d/%d → %d/%d", oh1, rs1, oh2, rs2)
	}
	if got := sqlInt(t, `SELECT count(*) FROM payment.callback_events WHERE tenant_id=$1::uuid AND payment_id=$2::uuid`, tid(), payID); got != 1 {
		t.Fatalf("expected 1 callback event row, got %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM payment.payments WHERE tenant_id=$1::uuid AND order_id=$2::uuid`, tid(), oid); got != 1 {
		t.Fatalf("unexpected payment rows: %d", got)
	}
	if got := outflowCount(t, "payment.succeeded", payID); got != 1 {
		t.Fatalf("payment.succeeded emitted %d times", got)
	}
	if got := outflowCount(t, "order.paid", oid); got != 1 {
		t.Fatalf("order.paid emitted %d times", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM orders.status_history WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND field='order_status' AND to_value='paid'`, tid(), oid); got != 1 {
		t.Fatalf("payment applied more than once: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM inventory.ledger WHERE tenant_id=$1::uuid AND business_key=$2`, tid(), "order:"+oid+":commit:"+sku.ID); got != 1 {
		t.Fatalf("commit ledger duplicated: %d", got)
	}
	// 同一支付单的“另一事件 ID 的成功回调”也不得重复入账（支付单已 succeeded → 幂等忽略）
	evt2 := callbackEvent(payID, oid, 2000, "USD", "succeeded")
	st, cb2 := sandboxCallbackSigned(t, evt2)
	wantStatus(t, st, 200, cb2, "second success event")
	if oh3, rs3 := invRow(t, sku.ID); oh3 != oh1 || rs3 != rs1 {
		t.Fatalf("second success event changed inventory: %d/%d", oh3, rs3)
	}
	if got := outflowCount(t, "payment.succeeded", payID); got != 1 {
		t.Fatalf("payment.succeeded emitted again: %d", got)
	}
}

// UC-PAY-003：伪造签名/错误金额/未知订单/订单不匹配的回调被拒绝并审计，不改变订单与支付状态；失败回调进入 failed。
func TestCallbackRejectsForgedAndInvalid(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "forge-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Forge Tee", "验签商品", 1500, 5, "USD")
	c := registerCustomer(t, "forge")
	sku := p.SKUs[0]
	order := placeOrder(t, p, sku.Code, 1, "", &c)
	oid := s(order["id"])
	st, pay := createPayment(t, c.Hdr, oid)
	wantStatus(t, st, 201, pay, "create payment")
	payID := s(pay["id"])
	oh0, rs0 := invRow(t, sku.ID)

	assertUntouched := func(label string) {
		t.Helper()
		st, o := api(t, http.MethodGet, "/api/v1/orders/"+oid, nil, c.Hdr)
		wantStatus(t, st, 200, o, label+" order")
		if s(o["status"]) != "pending_payment" {
			t.Fatalf("%s: order status changed to %v", label, o["status"])
		}
		st, pg := api(t, http.MethodGet, "/api/v1/payments/"+payID, nil, c.Hdr)
		wantStatus(t, st, 200, pg, label+" payment")
		if s(pg["status"]) != "pending" {
			t.Fatalf("%s: payment status changed to %v", label, pg["status"])
		}
		if oh, rs := invRow(t, sku.ID); oh != oh0 || rs != rs0 {
			t.Fatalf("%s: inventory changed %d/%d → %d/%d", label, oh0, rs0, oh, rs)
		}
	}

	// 1) 伪造签名 → 401
	evt := callbackEvent(payID, oid, 2000, "USD", "succeeded")
	body := mustJSON(t, evt)
	ts := nowUnix()
	st, resp, _ := rawReq(t, http.MethodPost, "/api/v1/payments/callbacks/sandbox", body, "application/json", map[string]string{
		"X-Sandbox-Timestamp": itoa(ts), "X-Sandbox-Signature": "v1=" + strings.Repeat("0", 64),
	})
	wantStatus(t, st, 401, resp, "forged signature")
	assertUntouched("forged")

	// 2) 时间戳超窗（即便签名正确）→ 401
	oldTs := ts - 1000
	oldSig := signSandbox(oldTs, body)
	st, resp, _ = rawReq(t, http.MethodPost, "/api/v1/payments/callbacks/sandbox", body, "application/json", map[string]string{
		"X-Sandbox-Timestamp": itoa(oldTs), "X-Sandbox-Signature": oldSig,
	})
	wantStatus(t, st, 401, resp, "stale timestamp")
	assertUntouched("stale")

	// 3) 错误金额 → 422
	badAmt := callbackEvent(payID, oid, 1, "USD", "succeeded")
	st, resp = sandboxCallbackSigned(t, badAmt)
	wantStatus(t, st, 422, resp, "amount mismatch")
	assertUntouched("amount")

	// 4) 错误币种 → 422
	badCur := callbackEvent(payID, oid, 2000, "EUR", "succeeded")
	st, resp = sandboxCallbackSigned(t, badCur)
	wantStatus(t, st, 422, resp, "currency mismatch")
	assertUntouched("currency")

	// 5) 订单不匹配 → 422
	badOrder := callbackEvent(payID, ids.New(), 2000, "USD", "succeeded")
	st, resp = sandboxCallbackSigned(t, badOrder)
	wantStatus(t, st, 422, resp, "order mismatch")
	assertUntouched("order mismatch")

	// 6) 未知支付单 → 404
	unknown := callbackEvent(ids.New(), oid, 2000, "USD", "succeeded")
	st, resp = sandboxCallbackSigned(t, unknown)
	wantStatus(t, st, 404, resp, "unknown payment")
	assertUntouched("unknown")

	// 7) 未知状态枚举 → 400
	badStatus := callbackEvent(payID, oid, 2000, "USD", "weird_status")
	st, resp = sandboxCallbackSigned(t, badStatus)
	if st != 400 && st != 422 {
		t.Fatalf("invalid status accepted: %d %v", st, resp)
	}
	assertUntouched("bad status")

	// 所有拒绝都有审计（payment.callback.rejected），且未产生 payment.succeeded 事件
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id=$1::uuid AND action='payment.callback.rejected'`, tid()); got < 5 {
		t.Fatalf("expected rejected callback audits, got %d", got)
	}
	if got := outflowCount(t, "payment.succeeded", payID); got != 0 {
		t.Fatalf("payment.succeeded emitted for rejected callbacks: %d", got)
	}

	// 8) 合法签名的失败回调：支付单 failed、订单 payment_status=failed、订单仍待支付可再次发起支付
	failed := callbackEvent(payID, oid, 2000, "USD", "failed")
	st, cb := sandboxCallbackSigned(t, failed)
	wantStatus(t, st, 200, cb, "failed callback")
	st, pg := api(t, http.MethodGet, "/api/v1/payments/"+payID, nil, c.Hdr)
	wantStatus(t, st, 200, pg, "payment after failed")
	if s(pg["status"]) != "failed" {
		t.Fatalf("payment not failed: %v", pg["status"])
	}
	st, o := api(t, http.MethodGet, "/api/v1/orders/"+oid, nil, c.Hdr)
	wantStatus(t, st, 200, o, "order after failed payment")
	if s(o["status"]) != "pending_payment" || s(o["payment_status"]) != "failed" {
		t.Fatalf("order after failed payment wrong: %v/%v", o["status"], o["payment_status"])
	}
	if got := outflowCount(t, "payment.failed", payID); got != 1 {
		t.Fatalf("payment.failed outbox missing: %d", got)
	}
	// 再次创建支付 → 新支付单（不复用 failed），可继续支付
	st, pay2 := createPayment(t, c.Hdr, oid)
	wantStatus(t, st, 201, pay2, "re-create payment after failure")
	if s(pay2["id"]) == payID {
		t.Fatal("failed payment intent must not be reused")
	}
}

// UC-PAY-004：回调丢失/延迟 → Worker 超时补偿将待支付支付单与订单过期，释放库存并可审计；迟到的成功回调不生效。
func TestExpiredPaymentTimeoutCompensation(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "late-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Late Tee", "迟到回调商品", 1600, 5, "USD")
	c := registerCustomer(t, "late")
	sku := p.SKUs[0]
	order := placeOrder(t, p, sku.Code, 1, "", &c)
	oid := s(order["id"])
	st, pay := createPayment(t, c.Hdr, oid)
	wantStatus(t, st, 201, pay, "create payment")
	payID := s(pay["id"])
	oh0, rs0 := invRow(t, sku.ID)
	if rs0 != 1 {
		t.Fatalf("expected reserved 1, got %d", rs0)
	}
	// 订单超时（模拟回调丢失，30 分钟后）
	sqlExec(t, `UPDATE orders.orders SET created_at = now() - interval '31 minutes' WHERE tenant_id=$1::uuid AND id=$2::uuid`, tid(), oid)
	res := runWorkerOnce(t)
	if res.ExpiredPayments < 1 || res.ExpiredOrders < 1 {
		t.Fatalf("worker should expire payment and order: %+v", res)
	}
	// 支付单 expired、订单 cancelled + payment_status expired、库存释放
	st, pg := api(t, http.MethodGet, "/api/v1/payments/"+payID, nil, c.Hdr)
	wantStatus(t, st, 200, pg, "payment after timeout")
	if s(pg["status"]) != "expired" {
		t.Fatalf("payment not expired: %v", pg["status"])
	}
	st, o := api(t, http.MethodGet, "/api/v1/orders/"+oid, nil, c.Hdr)
	wantStatus(t, st, 200, o, "order after timeout")
	if s(o["status"]) != "cancelled" || s(o["payment_status"]) != "expired" {
		t.Fatalf("order not cancelled/expired: %v/%v", o["status"], o["payment_status"])
	}
	oh, rs := invRow(t, sku.ID)
	if oh != oh0 || rs != rs0-1 {
		t.Fatalf("stock not released: on_hand=%d reserved=%d want %d/%d", oh, rs, oh0, rs0-1)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id=$1::uuid AND action='payment.expired' AND resource_id=$2`, tid(), payID); got != 1 {
		t.Fatalf("payment.expired audit missing: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM orders.status_history WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND field='payment_status' AND from_value='pending' AND to_value='expired'`, tid(), oid); got != 1 {
		t.Fatalf("payment_status expired history missing: %d", got)
	}
	// 再次运行 Worker 幂等：不重复过期
	res2 := runWorkerOnce(t)
	if res2.ExpiredPayments != 0 || res2.ExpiredOrders != 0 {
		t.Fatalf("worker not idempotent: %+v", res2)
	}
	// 迟到的成功回调：被拒绝，不改变已过期支付单与已取消订单，不提交库存
	late := callbackEvent(payID, oid, 2100, "USD", "succeeded")
	st, cb := sandboxCallbackSigned(t, late)
	if st == 200 && cb["duplicate"] != true {
		t.Fatalf("late success callback accepted for expired payment: %d %v", st, cb)
	}
	st, pg2 := api(t, http.MethodGet, "/api/v1/payments/"+payID, nil, c.Hdr)
	wantStatus(t, st, 200, pg2, "payment after late callback")
	if s(pg2["status"]) != "expired" {
		t.Fatalf("late callback changed payment status: %v", pg2["status"])
	}
	st, o2 := api(t, http.MethodGet, "/api/v1/orders/"+oid, nil, c.Hdr)
	wantStatus(t, st, 200, o2, "order after late callback")
	if s(o2["status"]) != "cancelled" || s(o2["payment_status"]) != "expired" {
		t.Fatalf("late callback changed order: %v/%v", o2["status"], o2["payment_status"])
	}
	if oh2, rs2 := invRow(t, sku.ID); oh2 != oh0 || rs2 != rs0-1 {
		t.Fatalf("late callback changed inventory: %d/%d", oh2, rs2)
	}
	if got := outflowCount(t, "payment.succeeded", payID); got != 0 {
		t.Fatalf("late callback emitted payment.succeeded: %d", got)
	}
}

// UC-PAY-005：重复创建支付意图复用/幂等，不产生多个有效支付单；不支持的 provider 拒绝。
func TestDuplicatePaymentIntentReuse(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "intent-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Intent Tee", "支付意图商品", 1300, 5, "USD")
	c := registerCustomer(t, "intent")
	sku := p.SKUs[0]
	order := placeOrder(t, p, sku.Code, 1, "", &c)
	oid := s(order["id"])

	st, p1 := api(t, http.MethodPost, "/api/v1/orders/"+oid+"/payments", map[string]any{"provider": "sandbox"}, with(c.Hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, p1, "payment 1")
	// 相同 Idempotency-Key 重放
	key2 := idemKey()
	st, p2 := api(t, http.MethodPost, "/api/v1/orders/"+oid+"/payments", map[string]any{"provider": "sandbox"}, with(c.Hdr, "Idempotency-Key", key2))
	wantStatus(t, st, 201, p2, "payment 2")
	st, p3 := api(t, http.MethodPost, "/api/v1/orders/"+oid+"/payments", map[string]any{"provider": "sandbox"}, with(c.Hdr, "Idempotency-Key", key2))
	wantStatus(t, st, 201, p3, "payment 2 replay")
	if s(p1["id"]) != s(p2["id"]) || s(p2["id"]) != s(p3["id"]) {
		t.Fatalf("payment intents not reused: %v %v %v", p1["id"], p2["id"], p3["id"])
	}
	if got := sqlInt(t, `SELECT count(*) FROM payment.payments WHERE tenant_id=$1::uuid AND order_id=$2::uuid`, tid(), oid); got != 1 {
		t.Fatalf("expected single payment row, got %d", got)
	}
	if got := outflowCount(t, "payment.succeeded", s(p1["id"])); got != 0 {
		t.Fatal("creating payment intent must not mark it succeeded")
	}
	// 不支持的 provider → 422
	st, bad := api(t, http.MethodPost, "/api/v1/orders/"+oid+"/payments", map[string]any{"provider": "stripe"}, with(c.Hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, bad, "unsupported provider")
	// 缺少 Idempotency-Key → 400
	st, nokey := api(t, http.MethodPost, "/api/v1/orders/"+oid+"/payments", map[string]any{"provider": "sandbox"}, c.Hdr)
	wantStatus(t, st, 400, nokey, "missing idempotency key")
}
