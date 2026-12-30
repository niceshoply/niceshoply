//go:build integration

// spec: UC-ORD-001, UC-ORD-002, UC-ORD-003, UC-ORD-004, UC-ORD-005
package integration

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/platform/webhook"
	"niceshoply/api/internal/worker"
)

func runWorkerOnce(t *testing.T) worker.Result {
	t.Helper()
	w := &worker.Worker{Orders: env.srv.Orders, Payment: env.srv.Payment, Dispatcher: env.srv.Webhooks, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := tenant.WithTenant(context.Background(), tid())
	res, err := w.RunOnce(ctx)
	if err != nil {
		t.Fatalf("worker RunOnce: %v", err)
	}
	return res
}

// UC-ORD-001：正常下单在一个本地事务中写订单/明细快照/库存预占/Outbox/状态历史，返回待支付。
func TestCreateOrderTransactionalWrites(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "ord-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Order Tee", "下单商品", 1999, 10, "USD")
	c := registerCustomer(t, "ord")
	sku := p.SKUs[0]
	onHandBefore, reservedBefore := invRow(t, sku.ID)

	st, cart := addItem(t, c.Hdr, sku.ID, 2, lineOptions(p, "Happy Birthday"))
	wantStatus(t, st, 201, cart, "add item")
	st, q := getQuote(t, c.Hdr, "standard")
	wantStatus(t, st, 200, q, "quote")
	st, order := postOrder(t, c.Hdr, c.Email, s(q["pricing_version"]), idemKey())
	wantStatus(t, st, 201, order, "create order")
	oid := s(order["id"])

	if s(order["status"]) != "pending_payment" || s(order["payment_status"]) != "unpaid" || s(order["fulfillment_status"]) != "unfulfilled" || s(order["refund_status"]) != "none" {
		t.Fatalf("initial order status wrong: %v", order)
	}
	orderNumber := s(order["order_number"])
	if !strings.HasPrefix(orderNumber, "ORD-") || len(orderNumber) != len("ORD-20060102-0001") {
		t.Fatalf("order number format unexpected: %q", orderNumber)
	}
	if n(m(order["subtotal"])["amount_minor"]) != 3998 || n(m(order["shipping_total"])["amount_minor"]) != 500 || n(m(order["grand_total"])["amount_minor"]) != 4498 {
		t.Fatalf("order totals wrong: %v", order)
	}
	// 明细快照：价格、数量、选项
	item := m(list(order["items"])[0])
	if n(m(item["unit_price"])["amount_minor"]) != 1999 || n(item["quantity"]) != 2 || n(m(item["line_total"])["amount_minor"]) != 3998 {
		t.Fatalf("order item snapshot wrong: %v", item)
	}
	if len(list(item["options"])) != 3 {
		t.Fatalf("order item options missing: %v", item["options"])
	}
	// 库存预占（条件更新 + 预占记录），on_hand 不变
	oh, rs := invRow(t, sku.ID)
	if oh != onHandBefore || rs != reservedBefore+2 {
		t.Fatalf("inventory reservation wrong: on_hand=%d reserved=%d (before %d/%d)", oh, rs, onHandBefore, reservedBefore)
	}
	if got := sqlInt(t, `SELECT count(*) FROM inventory.reservations WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND sku_id=$3::uuid AND status='reserved' AND quantity=2`, tid(), oid, sku.ID); got != 1 {
		t.Fatalf("reservation row missing: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM inventory.ledger WHERE tenant_id=$1::uuid AND business_key=$2`, tid(), "order:"+oid+":reserve:"+sku.ID); got != 1 {
		t.Fatalf("reserve ledger entry missing: %d", got)
	}
	// Outbox 事件（同事务）order.created
	if got := outflowCount(t, "order.created", oid); got != 1 {
		t.Fatalf("order.created outbox event missing: %d", got)
	}
	var payloadRaw string
	if err := env.db.Pool.QueryRow(context.Background(), `SELECT payload::text FROM platform.outbox WHERE tenant_id=$1::uuid AND aggregate_id=$2::uuid AND event_type='order.created'`, tid(), oid).Scan(&payloadRaw); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(payloadRaw), &payload)
	if s(payload["order_id"]) != oid || s(payload["order_number"]) != orderNumber || s(payload["status"]) != "pending_payment" {
		t.Fatalf("order.created payload wrong: %v", payload)
	}
	// 状态历史与购物车转换
	if got := sqlInt(t, `SELECT count(*) FROM orders.status_history WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND field='order_status' AND from_value='none' AND to_value='pending_payment' AND reason='created'`, tid(), oid); got != 1 {
		t.Fatalf("initial status history missing: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM cart.carts WHERE tenant_id=$1::uuid AND customer_id=(SELECT id FROM identity.customers WHERE tenant_id=$1::uuid AND email=$2) AND status='active'`, tid(), c.Email); got != 0 {
		t.Fatalf("customer still has active cart after order: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM cart.carts WHERE tenant_id=$1::uuid AND customer_id=(SELECT id FROM identity.customers WHERE tenant_id=$1::uuid AND email=$2) AND status='converted'`, tid(), c.Email); got != 1 {
		t.Fatalf("cart not marked converted after order: %d", got)
	}
	// 幂等键与订单号持久化
	if got := sqlInt(t, `SELECT count(*) FROM orders.orders WHERE tenant_id=$1::uuid AND id=$2::uuid AND tenant_id=$1::uuid`, tid(), oid); got != 1 {
		t.Fatal("order not persisted")
	}
}

// UC-ORD-002：重复提交同一 Idempotency-Key 返回同一订单，不重复建单/不重复预占；不同载荷复用同键报冲突。
func TestIdempotentOrderCreateReplay(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "idem-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Idem Tee", "幂等商品", 1500, 10, "USD")
	c := registerCustomer(t, "idem")
	sku := p.SKUs[0]
	st, cart := addItem(t, c.Hdr, sku.ID, 1, lineOptions(p, "x"))
	wantStatus(t, st, 201, cart, "add item")
	st, q := getQuote(t, c.Hdr, "standard")
	wantStatus(t, st, 200, q, "quote")
	pv := s(q["pricing_version"])
	_, rs0 := invRow(t, sku.ID)
	key := idemKey()
	st, o1 := postOrder(t, c.Hdr, c.Email, pv, key)
	wantStatus(t, st, 201, o1, "first order")
	st, o2 := postOrder(t, c.Hdr, c.Email, pv, key)
	wantStatus(t, st, 201, o2, "replay order")
	if s(o1["id"]) != s(o2["id"]) || s(o1["order_number"]) != s(o2["order_number"]) {
		t.Fatalf("idempotent replay returned different order: %v vs %v", o1["id"], o2["id"])
	}
	if got := sqlInt(t, `SELECT count(*) FROM orders.orders WHERE tenant_id=$1::uuid AND idempotency_key=$2`, tid(), "ord:"+s(o1["id"])); got != 1 {
		t.Fatalf("expected single order row, got %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM orders.orders WHERE tenant_id=$1::uuid AND customer_id=(SELECT id FROM identity.customers WHERE tenant_id=$1::uuid AND email=$2)`, tid(), c.Email); got != 1 {
		t.Fatalf("duplicate orders created: %d", got)
	}
	if _, rs := invRow(t, sku.ID); rs != rs0+1 {
		t.Fatalf("inventory reserved twice: %d → %d", rs0, rs)
	}
	if got := outflowCount(t, "order.created", s(o1["id"])); got != 1 {
		t.Fatalf("duplicate order.created outbox events: %d", got)
	}
	// 同一键但载荷不同 → 409 CONFLICT_IDEMPOTENCY（不静默返回旧订单）
	st, conflict := api(t, http.MethodPost, "/api/v1/orders", map[string]any{
		"email": "other@example.test", "shipping_address": shipping, "shipping_method_id": "express", "pricing_version": pv,
	}, with(c.Hdr, "Idempotency-Key", key))
	wantStatus(t, st, 409, conflict, "same key different payload")
	wantErrCode(t, conflict, "CONFLICT_IDEMPOTENCY")
}

// UC-ORD-003：并发抢购最后库存，只有一个订单成功预占，其余 409 STOCK_UNAVAILABLE，不超卖/不负库存。
func TestConcurrentLastStockNoOversell(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "race-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	// initial_on_hand = 1（仅一件库存）
	p := createProduct(t, adminHdr, handle, "Last One Tee", "最后一件", 2500, 1, "USD")
	sku := p.SKUs[0]
	const buyers = 4
	type buyer struct {
		c   customer
		pv  string
		key string
	}
	buyersList := make([]buyer, 0, buyers)
	for i := 0; i < buyers; i++ {
		c := registerCustomer(t, "race")
		st, cart := addItem(t, c.Hdr, sku.ID, 1, lineOptions(p, "x"))
		wantStatus(t, st, 201, cart, "add item")
		st, q := getQuote(t, c.Hdr, "standard")
		wantStatus(t, st, 200, q, "quote")
		buyersList = append(buyersList, buyer{c: c, pv: s(q["pricing_version"]), key: idemKey()})
	}

	type result struct {
		status int
		body   map[string]any
	}
	results := make([]result, buyers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, b := range buyersList {
		wg.Add(1)
		go func(i int, b buyer) {
			defer wg.Done()
			<-start
			st, body := postOrder(t, b.c.Hdr, b.c.Email, b.pv, b.key)
			results[i] = result{status: st, body: body}
		}(i, b)
	}
	close(start)
	wg.Wait()

	success, stockUnavailable := 0, 0
	for i, r := range results {
		switch r.status {
		case 201:
			success++
		case 409:
			if s(r.body["code"]) == "STOCK_UNAVAILABLE" {
				stockUnavailable++
			} else {
				t.Fatalf("buyer %d unexpected 409 code: %v", i, r.body)
			}
		default:
			t.Fatalf("buyer %d unexpected status %d: %v", i, r.status, r.body)
		}
	}
	if success != 1 || stockUnavailable != buyers-1 {
		t.Fatalf("expected 1 success and %d STOCK_UNAVAILABLE, got success=%d unavailable=%d", buyers-1, success, stockUnavailable)
	}
	oh, rs := invRow(t, sku.ID)
	if oh != 1 || rs != 1 {
		t.Fatalf("inventory after race: on_hand=%d reserved=%d (want 1/1)", oh, rs)
	}
	if got := sqlInt(t, `SELECT count(*) FROM inventory.reservations WHERE tenant_id=$1::uuid AND sku_id=$2::uuid AND status='reserved'`, tid(), sku.ID); got != 1 {
		t.Fatalf("expected exactly 1 active reservation, got %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM orders.orders WHERE tenant_id=$1::uuid AND status='pending_payment' AND id IN (SELECT order_id FROM orders.order_items WHERE sku_id=$2::uuid)`, tid(), sku.ID); got != 1 {
		t.Fatalf("expected exactly 1 order for the sku, got %d", got)
	}
	// 不允许负库存
	if got := sqlInt(t, `SELECT count(*) FROM inventory.levels WHERE tenant_id=$1::uuid AND (on_hand < 0 OR reserved < 0 OR reserved > on_hand)`, tid()); got != 0 {
		t.Fatalf("inventory invariant violated: %d rows", got)
	}
}

// UC-ORD-004：未支付超时取消释放预占、写库存流水、状态可审计。
func TestExpiredOrderAutoCancelReleasesStock(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "exp-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Expire Tee", "超时商品", 1800, 5, "USD")
	c := registerCustomer(t, "exp")
	sku := p.SKUs[0]
	order := placeOrder(t, p, sku.Code, 2, "", &c)
	oid := s(order["id"])
	oh0, rs0 := invRow(t, sku.ID)
	if rs0 != 2 {
		t.Fatalf("expected reserved 2, got %d", rs0)
	}
	// 超时前执行 Worker：不应取消
	res := runWorkerOnce(t)
	_ = res
	st, still := api(t, http.MethodGet, "/api/v1/orders/"+oid, nil, c.Hdr)
	wantStatus(t, st, 200, still, "order before timeout")
	if s(still["status"]) != "pending_payment" {
		t.Fatalf("order cancelled before timeout: %v", still["status"])
	}
	// 回拨创建时间超过 30 分钟 TTL，再执行 Worker 超时任务
	sqlExec(t, `UPDATE orders.orders SET created_at = now() - interval '31 minutes' WHERE tenant_id=$1::uuid AND id=$2::uuid`, tid(), oid)
	runWorkerOnce(t)
	st, cancelled := api(t, http.MethodGet, "/api/v1/orders/"+oid, nil, c.Hdr)
	wantStatus(t, st, 200, cancelled, "order after timeout")
	if s(cancelled["status"]) != "cancelled" || cancelled["cancelled_at"] == nil {
		t.Fatalf("order not cancelled on timeout: %v", cancelled)
	}
	// 库存预占释放，on_hand 不变，流水记录 release
	oh, rs := invRow(t, sku.ID)
	if oh != oh0 || rs != rs0-2 {
		t.Fatalf("stock not released: on_hand=%d reserved=%d (want %d/%d)", oh, rs, oh0, rs0-2)
	}
	if got := sqlInt(t, `SELECT count(*) FROM inventory.reservations WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND status='released'`, tid(), oid); got != 1 {
		t.Fatalf("reservation not marked released: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM inventory.ledger WHERE tenant_id=$1::uuid AND business_key=$2 AND delta_reserved=-2 AND delta_on_hand=0`, tid(), "order:"+oid+":release:"+sku.ID); got != 1 {
		t.Fatalf("release ledger entry missing: %d", got)
	}
	// 状态历史与 Outbox 可审计
	if got := sqlInt(t, `SELECT count(*) FROM orders.status_history WHERE tenant_id=$1::uuid AND order_id=$2::uuid AND field='order_status' AND from_value='pending_payment' AND to_value='cancelled' AND reason='payment_timeout' AND changed_by='system'`, tid(), oid); got != 1 {
		t.Fatalf("timeout history missing: %d", got)
	}
	if got := outflowCount(t, "order.cancelled", oid); got != 1 {
		t.Fatalf("order.cancelled event missing: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id=$1::uuid AND action='order.cancelled' AND resource_id=$2`, tid(), oid); got != 1 {
		t.Fatalf("order.cancelled audit missing: %d", got)
	}
	// 用户再次尝试支付已取消订单被拒绝
	st, pay := createPayment(t, c.Hdr, oid)
	if st == 201 {
		t.Fatalf("payment created for cancelled order: %v", pay)
	}
}

// UC-ORD-005：事务提交后 Worker 故障或投递失败不丢业务事件：Outbox 保留，Webhook 重试并最终送达。
func TestOutboxSurvivesWorkerFailureAndRetries(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "obx-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Outbox Tee", "事件商品", 1200, 5, "USD")
	c := registerCustomer(t, "obx")
	order := placeOrder(t, p, p.SKUs[0].Code, 1, "", &c)
	oid := s(order["id"])

	// 下单事务提交后、Worker 尚未执行：事件持久化在 Outbox（pending），不会随进程故障丢失
	var obxID, obxStatus, obxTenant string
	if err := env.db.Pool.QueryRow(context.Background(), `SELECT id::text, status, tenant_id::text FROM platform.outbox WHERE tenant_id=$1::uuid AND aggregate_id=$2::uuid AND event_type='order.created'`, tid(), oid).Scan(&obxID, &obxStatus, &obxTenant); err != nil {
		t.Fatalf("order.created outbox row missing: %v", err)
	}
	if obxStatus != "pending" || obxTenant != tid() {
		t.Fatalf("outbox row state wrong: status=%s tenant=%s", obxStatus, obxTenant)
	}

	// 订阅一个已故障的接收端（连接被拒），验证事件不丢失、投递进入重试
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	deadURL := dead.URL
	dead.Close()
	subID := ids.New()
	secret := "whsec_test_" + strings.ReplaceAll(ids.New(), "-", "")[:12]
	sqlExec(t, `INSERT INTO platform.webhook_subscriptions (tenant_id, id, url, secret, event_types, active) VALUES ($1::uuid, $2::uuid, $3, $4, ARRAY['order.created'], TRUE)`,
		tid(), subID, deadURL, secret)
	defer sqlExec(t, `UPDATE platform.webhook_subscriptions SET active = FALSE WHERE tenant_id=$1::uuid AND id=$2::uuid`, tid(), subID)

	runWorkerOnce(t)
	if got := outflowCount(t, "order.created", oid); got != 1 {
		t.Fatalf("outbox event lost after worker run: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.outbox WHERE tenant_id=$1::uuid AND id=$2::uuid AND status='published' AND published_at IS NOT NULL`, tid(), obxID); got != 1 {
		t.Fatal("outbox row not marked published")
	}
	// 投递失败进入重试（retrying），带错误与下次重试时间
	var dStatus string
	var attempts int
	var lastErr *string
	if err := env.db.Pool.QueryRow(context.Background(), `SELECT status, attempts, last_error FROM platform.webhook_deliveries WHERE tenant_id=$1::uuid AND subscription_id=$2::uuid AND event_id=$3::uuid`, tid(), subID, obxID).Scan(&dStatus, &attempts, &lastErr); err != nil {
		t.Fatalf("delivery row missing after failure: %v", err)
	}
	if dStatus != "retrying" || attempts != 1 || lastErr == nil || *lastErr == "" {
		t.Fatalf("delivery should be retrying after failure: status=%s attempts=%d err=%v", dStatus, attempts, lastErr)
	}
	// 启动可用接收端，更新订阅 URL 并让重试到期，再次运行 Dispatcher → 送达
	var gotBody []byte
	var gotHeaders http.Header
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotHeaders = r.Header.Clone()
		w.WriteHeader(200)
	}))
	defer receiver.Close()
	sqlExec(t, `UPDATE platform.webhook_subscriptions SET url=$3 WHERE tenant_id=$1::uuid AND id=$2::uuid`, tid(), subID, receiver.URL)
	sqlExec(t, `UPDATE platform.webhook_deliveries SET url=$3, next_attempt_at=now() - interval '1 second' WHERE tenant_id=$1::uuid AND subscription_id=$2::uuid AND event_id=$4::uuid`, tid(), subID, receiver.URL, obxID)
	runWorkerOnce(t)
	if gotHeaders == nil {
		t.Fatal("webhook receiver was not called on retry")
	}
	// 验签：签名头可用订阅密钥验证
	ts, _ := strconv.ParseInt(gotHeaders.Get("X-NiceShoply-Timestamp"), 10, 64)
	sig := gotHeaders.Get("X-NiceShoply-Signature")
	if !webhook.Verify(secret, ts, gotBody, sig, time.Now()) {
		t.Fatalf("webhook signature invalid: ts=%d sig=%q", ts, sig)
	}
	if gotHeaders.Get("X-NiceShoply-Event-Id") != obxID || gotHeaders.Get("X-NiceShoply-Event-Type") != "order.created" {
		t.Fatalf("webhook headers wrong: %v", gotHeaders)
	}
	var envl webhook.Envelope
	if err := json.Unmarshal(gotBody, &envl); err != nil {
		t.Fatalf("envelope not JSON: %v", err)
	}
	if envl.ID != obxID || envl.Type != "order.created" || envl.TenantID != tid() || envl.Subject != "order/"+oid {
		t.Fatalf("envelope wrong: %+v", envl)
	}
	if s(envl.Data["order_id"]) != oid {
		t.Fatalf("envelope data wrong: %v", envl.Data)
	}
	if err := env.db.Pool.QueryRow(context.Background(), `SELECT status, attempts FROM platform.webhook_deliveries WHERE tenant_id=$1::uuid AND subscription_id=$2::uuid AND event_id=$3::uuid`, tid(), subID, obxID).Scan(&dStatus, &attempts); err != nil {
		t.Fatal(err)
	}
	if dStatus != "delivered" || attempts != 2 {
		t.Fatalf("delivery should be delivered after retry: status=%s attempts=%d", dStatus, attempts)
	}
}
