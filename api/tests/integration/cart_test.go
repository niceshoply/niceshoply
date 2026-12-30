//go:build integration

// spec: UC-CART-001, UC-CART-002, UC-CART-003, UC-CART-004
package integration

import (
	"net/http"
	"strings"
	"testing"

	"niceshoply/api/internal/platform/ids"
)

// UC-CART-001：游客加购后登录合并，同款（同 SKU + 同选项）数量相加，不重复商品行、不丢数量，合并幂等。
func TestGuestCartMergeOnLogin(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "merge-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Merge Tee", "合并 T 恤", 1999, 20, "USD")
	sku := p.SKUs[0]

	// 游客加购 2 件（带自由文本），另加 1 件不同自由文本（应为独立行）
	st, gcart := addItem(t, nil, sku.ID, 2, lineOptions(p, "Happy Birthday"))
	wantStatus(t, st, 201, gcart, "guest add")
	gt := s(gcart["cart_token"])
	st, gcart = addItem(t, map[string]string{"X-Cart-Token": gt}, sku.ID, 1, lineOptions(p, "Other Text"))
	wantStatus(t, st, 201, gcart, "guest add second line")
	if len(list(gcart["items"])) != 2 {
		t.Fatalf("expected 2 distinct lines for different free-text values: %v", gcart["items"])
	}

	// 加入会员：会员先加同款 1 件（同自由文本 "Happy Birthday"）与另一 SKU
	c := registerCustomer(t, "merge")
	st, ccart := addItem(t, c.Hdr, sku.ID, 1, lineOptions(p, "Happy Birthday"))
	wantStatus(t, st, 201, ccart, "customer add")
	st, ccart = addItem(t, c.Hdr, p.SKUs[1].ID, 1, lineOptions(p, "Gift"))
	wantStatus(t, st, 201, ccart, "customer add second sku")

	st, merged := api(t, http.MethodPost, "/api/v1/cart/merge", map[string]any{"guest_cart_token": gt}, with(c.Hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, merged, "merge cart")
	rows := map[string]int{}
	for _, it := range list(merged["items"]) {
		im := m(it)
		rows[s(im["sku_code"])+"|"+s(im["sku_id"])] += int(n(im["quantity"]))
		if s(im["sku_code"]) == sku.Code && int(n(im["quantity"])) == 3 {
			// Happy Birthday 行：2 + 1 合并为 3
			found := false
			for _, o := range list(im["options"]) {
				if s(m(o)["value"]) == "Happy Birthday" {
					found = true
				}
			}
			if !found {
				t.Fatalf("merged line lost option snapshot: %v", im["options"])
			}
		}
	}
	items := list(merged["items"])
	if len(items) != 3 {
		t.Fatalf("expected 3 lines after merge (merged same line + different text + other sku), got %d: %v", len(items), items)
	}
	totalQty := 0
	var happyQty, otherQty int64
	for _, it := range items {
		im := m(it)
		totalQty += int(n(im["quantity"]))
		text := ""
		for _, o := range list(im["options"]) {
			if s(m(o)["option_name"]) == "Embroidery" {
				text = s(m(o)["value"])
			}
		}
		if s(im["sku_code"]) == sku.Code && text == "Happy Birthday" {
			happyQty = n(im["quantity"])
		}
		if text == "Other Text" {
			otherQty = n(im["quantity"])
		}
	}
	if happyQty != 3 || otherQty != 1 || totalQty != 5 {
		t.Fatalf("merge quantities wrong: happy=%d other=%d total=%d items=%v", happyQty, otherQty, totalQty, rows)
	}
	// 幂等：重复合并同一游客车不重复累加
	st, merged2 := api(t, http.MethodPost, "/api/v1/cart/merge", map[string]any{"guest_cart_token": gt}, with(c.Hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, merged2, "merge replay")
	sum2 := int64(0)
	for _, it := range list(merged2["items"]) {
		sum2 += n(m(it)["quantity"])
	}
	if sum2 != 5 {
		t.Fatalf("merge not idempotent: total=%d", sum2)
	}
	// 游客车已合并，用旧游客 token 继续加购会新建购物车而不是复活已合并车
	st, again := addItem(t, map[string]string{"X-Cart-Token": gt}, sku.ID, 1, lineOptions(p, "Z"))
	if st == 201 && len(list(again["items"])) == 1 {
		// 新建游客车合法；确保会员车未受影响
	} else if st != 409 && st != 410 {
		t.Fatalf("unexpected guest add after merge: %d %v", st, again)
	}
	st, getc := api(t, http.MethodGet, "/api/v1/cart", nil, c.Hdr)
	wantStatus(t, st, 200, getc, "customer cart after merge")
	if len(list(getc["items"])) != 3 {
		t.Fatalf("customer cart changed after merge replay: %v", getc["items"])
	}
}

// UC-CART-002：结算前价格变化重新计价并返回变化标记；下单时 pricing_version 冲突返回 409 PRICE_CHANGED 而不是静默改价。
func TestPriceChangeDetectedAtCheckout(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "pc-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Price Change Tee", "变价商品", 1000, 10, "USD")
	c := registerCustomer(t, "pc")
	st, cart := addItem(t, c.Hdr, p.SKUs[0].ID, 1, lineOptions(p, "x"))
	wantStatus(t, st, 201, cart, "add item")
	st, q1 := getQuote(t, c.Hdr, "standard")
	wantStatus(t, st, 200, q1, "quote before change")
	if n(m(q1["subtotal"])["amount_minor"]) != 1000 || q1["price_changed"] != false {
		t.Fatalf("initial quote wrong: %v", q1)
	}
	pv1 := s(q1["pricing_version"])

	// 改价 1000 → 1500
	st, upd := api(t, http.MethodPatch, "/api/admin/v1/products/"+p.ID+"/skus/"+p.SKUs[0].ID, map[string]any{
		"sku_code": p.SKUs[0].Code, "price_minor": 1500, "currency": "USD",
		"option_values": []map[string]any{{"option_name": "Color", "value": "Black"}, {"option_name": "Size", "value": "M"}},
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upd, "update price")

	// 使用旧 pricing_version 下单 → 409 PRICE_CHANGED，不创建订单、不预占库存
	onHandBefore, reservedBefore := invRow(t, p.SKUs[0].ID)
	ordersBefore := sqlInt(t, `SELECT count(*) FROM orders.orders WHERE tenant_id = $1::uuid`, tid())
	st, conflict := postOrder(t, c.Hdr, c.Email, pv1, idemKey())
	wantStatus(t, st, 409, conflict, "stale order")
	wantErrCode(t, conflict, "PRICE_CHANGED")
	if got := sqlInt(t, `SELECT count(*) FROM orders.orders WHERE tenant_id = $1::uuid`, tid()); got != ordersBefore {
		t.Fatalf("stale pricing_version created an order: %d → %d", ordersBefore, got)
	}
	if oh, rs := invRow(t, p.SKUs[0].ID); oh != onHandBefore || rs != reservedBefore {
		t.Fatalf("stale order reserved inventory: %d/%d → %d/%d", onHandBefore, reservedBefore, oh, rs)
	}

	// 重新报价：按新价格计算并标记 price_changed；版本变化
	st, q2 := getQuote(t, c.Hdr, "standard")
	wantStatus(t, st, 200, q2, "quote after change")
	if n(m(q2["subtotal"])["amount_minor"]) != 1500 {
		t.Fatalf("quote not repriced: %v", q2)
	}
	if q2["price_changed"] != true {
		t.Fatalf("price_changed flag should be true after price change: %v", q2)
	}
	if s(q2["pricing_version"]) == pv1 {
		t.Fatal("pricing version must change after repricing")
	}
	// 购物车行标记 price_changed / 新快照价
	st, gotCart := api(t, http.MethodGet, "/api/v1/cart", nil, c.Hdr)
	wantStatus(t, st, 200, gotCart, "get cart")
	if m(list(gotCart["items"])[0])["price_changed"] != true {
		t.Fatalf("cart line price_changed not set: %v", gotCart["items"])
	}
	// 使用新版本下单成功，金额为新价格 + 运费
	st, order := postOrder(t, c.Hdr, c.Email, s(q2["pricing_version"]), idemKey())
	wantStatus(t, st, 201, order, "order with new price")
	if n(m(order["subtotal"])["amount_minor"]) != 1500 || n(m(order["grand_total"])["amount_minor"]) != 2000 {
		t.Fatalf("order totals not repriced: %v", order)
	}
}

// UC-CART-003：客户端篡改价格/优惠/运费参数被忽略，服务端按 SKU 与配置规则计算。
func TestTamperedPriceAndDiscountIgnored(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "tamper-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Tamper Tee", "防篡改商品", 1999, 10, "USD")
	sku := p.SKUs[0]

	// 加购请求夹带伪造价格/优惠字段 → 被忽略
	st, cart := api(t, http.MethodPost, "/api/v1/cart/items", map[string]any{
		"sku_id": sku.ID, "quantity": 2, "options": lineOptions(p, "x"),
		"unit_price": 1, "unit_price_minor": 1, "price_minor": 1, "price": map[string]any{"amount_minor": 1, "currency": "USD"},
		"discount": 99999, "discount_minor": 99999, "line_total": 1,
	}, map[string]string{"Idempotency-Key": idemKey()})
	wantStatus(t, st, 201, cart, "add with tampered fields")
	item := m(list(cart["items"])[0])
	if n(m(item["unit_price"])["amount_minor"]) != 1999 || n(m(cart["subtotal"])["amount_minor"]) != 3998 {
		t.Fatalf("tampered price accepted: %v", cart)
	}
	gh := map[string]string{"X-Cart-Token": s(cart["cart_token"])}

	// 报价请求夹带伪造小计/优惠/运费/税率 → 忽略；伪造配送方式 → 422
	st, q := api(t, http.MethodPost, "/api/v1/checkout/quote", map[string]any{
		"address": shipping, "shipping_method_id": "standard",
		"subtotal": 1, "discount_total": 99999, "shipping_total": 0, "tax_total": -500, "grand_total": 1, "tax_rate_bps": -100,
	}, with(gh, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, q, "quote with tampered fields")
	if n(m(q["subtotal"])["amount_minor"]) != 3998 || n(m(q["shipping_total"])["amount_minor"]) != 500 ||
		n(m(q["grand_total"])["amount_minor"]) != 4498 || n(q["tax_total"].(map[string]any)["amount_minor"]) != 0 {
		t.Fatalf("tampered quote fields accepted: %v", q)
	}
	st, bad := api(t, http.MethodPost, "/api/v1/checkout/quote", map[string]any{
		"address": shipping, "shipping_method_id": "free-hack",
	}, with(gh, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 422, bad, "fake shipping method")
	wantErrCode(t, bad, "VALIDATION_UNSUPPORTED_VALUE")

	// 篡改数量（负数 / 超上限）被拒绝
	for _, q2 := range []int{-1, 1000} {
		st, body := api(t, http.MethodPatch, "/api/v1/cart/items/"+s(item["id"]), map[string]any{"quantity": q2}, with(gh, "Idempotency-Key", idemKey()))
		if st == 200 {
			t.Fatalf("invalid quantity %d accepted: %v", q2, body)
		}
	}
	// 数量 0 表示删除该行（不参与计价）
	st, delCart := api(t, http.MethodPatch, "/api/v1/cart/items/"+s(item["id"]), map[string]any{"quantity": 0}, with(gh, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, delCart, "delete line via quantity 0")
	if len(list(delCart["items"])) != 0 {
		t.Fatalf("quantity 0 should remove line: %v", delCart["items"])
	}
	// 重新加购 2 件后下单（金额与报价一致）
	st, cart = addItem(t, gh, sku.ID, 2, lineOptions(p, "x"))
	wantStatus(t, st, 201, cart, "re-add after delete")
	st, q = getQuote(t, gh, "standard")
	wantStatus(t, st, 200, q, "requote")
	// 下单金额与报价一致
	st, order := postOrder(t, gh, "tamper@example.test", s(q["pricing_version"]), idemKey())
	wantStatus(t, st, 201, order, "order")
	if n(m(order["grand_total"])["amount_minor"]) != 4498 {
		t.Fatalf("order total tampered: %v", order["grand_total"])
	}
}

// UC-CART-004：多币种不混用：购物车拒绝混币种加购；订单固化单一结算币种与金额。
func TestMultiCurrencyCartRejectsMixing(t *testing.T) {
	adminHdr := adminAuth(t)
	suffix := strings.ReplaceAll(ids.New(), "-", "")[:8]
	usd := createProduct(t, adminHdr, "usd-"+suffix, "USD Tee", "美元商品", 1999, 10, "USD")
	eur := createProduct(t, adminHdr, "eur-"+suffix, "EUR Tee", "欧元商品", 1800, 10, "EUR")

	// 游客 USD 车加入 EUR SKU → 422，不改变购物车
	st, cart := addItem(t, nil, usd.SKUs[0].ID, 1, lineOptions(usd, "x"))
	wantStatus(t, st, 201, cart, "add usd")
	gh := map[string]string{"X-Cart-Token": s(cart["cart_token"])}
	st, mix := addItem(t, gh, eur.SKUs[0].ID, 1, lineOptions(eur, "x"))
	wantStatus(t, st, 422, mix, "add eur to usd cart")
	wantErrCode(t, mix, "VALIDATION_UNSUPPORTED_VALUE")
	st, got := api(t, http.MethodGet, "/api/v1/cart", nil, gh)
	wantStatus(t, st, 200, got, "cart after rejected mix")
	if len(list(got["items"])) != 1 || n(m(got["subtotal"])["amount_minor"]) != 1999 || s(m(got["subtotal"])["currency"]) != "USD" {
		t.Fatalf("cart contaminated by mixed currency: %v", got)
	}
	// 下单固化 USD 金额
	st, q := getQuote(t, gh, "standard")
	wantStatus(t, st, 200, q, "quote usd")
	st, order := postOrder(t, gh, "usd@example.test", s(q["pricing_version"]), idemKey())
	wantStatus(t, st, 201, order, "order usd")
	if s(m(order["grand_total"])["currency"]) != "USD" || n(m(order["grand_total"])["amount_minor"]) != 2499 {
		t.Fatalf("order currency/amount wrong: %v", order["grand_total"])
	}
	// 独立的 EUR 购物车可正常报价下单（EUR 无运费配置 → 运费 0；金额保持 EUR，不换算/不混币种）
	st, ecart := addItem(t, nil, eur.SKUs[0].ID, 1, lineOptions(eur, "x"))
	wantStatus(t, st, 201, ecart, "add eur")
	eh := map[string]string{"X-Cart-Token": s(ecart["cart_token"])}
	st, eq := api(t, http.MethodPost, "/api/v1/checkout/quote", map[string]any{"address": shipping}, with(eh, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, eq, "quote eur")
	if s(m(eq["grand_total"])["currency"]) != "EUR" || n(m(eq["grand_total"])["amount_minor"]) != 1800 {
		t.Fatalf("eur quote wrong: %v", eq)
	}
	st, eorder := postOrder(t, eh, "eur@example.test", s(eq["pricing_version"]), idemKey())
	wantStatus(t, st, 201, eorder, "order eur")
	if s(m(eorder["grand_total"])["currency"]) != "EUR" || n(m(eorder["grand_total"])["amount_minor"]) != 1800 {
		t.Fatalf("eur order wrong: %v", eorder["grand_total"])
	}
}
