//go:build integration

// spec: UC-CAT-001, UC-CAT-002, UC-CAT-003, UC-CAT-004, UC-CAT-005
package integration

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"niceshoply/api/internal/platform/ids"
)

// UC-CAT-001：创建含多 SKU、类型化属性、自由文本选项的商品并上架；前台可展示/选择；选项与属性进入购物车与订单快照。
func TestProductWithOptionsAndOrderSnapshot(t *testing.T) {
	adminHdr := adminAuth(t)
	suffix := strings.ReplaceAll(ids.New(), "-", "")[:8]
	// 类型化属性（select）
	st, attr := api(t, http.MethodPost, "/api/admin/v1/attributes", map[string]any{
		"code": "material_" + suffix, "name": "Material", "type": "select", "filterable": true,
		"options": []map[string]any{{"value": "cotton", "label": "Cotton"}, {"value": "wool", "label": "Wool"}},
	}, adminHdr)
	wantStatus(t, st, 201, attr, "create attribute definition")
	attrID := s(attr["id"])

	handle := "tee-" + suffix
	req := map[string]any{
		"handle": handle, "brand": "NiceShoply",
		"translations": []map[string]any{
			{"locale": "en", "name": "Classic Cotton Tee", "description": "Soft cotton tee"},
			{"locale": "zh-CN", "name": "经典纯棉 T 恤", "description": "柔软纯棉 T 恤"},
		},
		"images": []map[string]any{{"url": "/images/" + handle + ".svg", "alt": "tee"}},
		"options": []map[string]any{
			{"name": "Color", "type": "select", "values": []map[string]any{{"value": "Black"}, {"value": "White"}}},
			{"name": "Size", "type": "select", "values": []map[string]any{{"value": "M"}, {"value": "L"}}},
			{"name": "Embroidery", "type": "input"},
		},
		"attributes": []map[string]any{{"definition_id": attrID, "value": "cotton", "position": 1}},
		"skus": []map[string]any{
			{"sku_code": "TEE-" + suffix + "-BM", "price_minor": 1999, "currency": "USD", "initial_on_hand": 5,
				"option_values": []map[string]any{{"option_name": "Color", "value": "Black"}, {"option_name": "Size", "value": "M"}}},
			{"sku_code": "TEE-" + suffix + "-BL", "price_minor": 1999, "currency": "USD", "initial_on_hand": 5,
				"option_values": []map[string]any{{"option_name": "Color", "value": "Black"}, {"option_name": "Size", "value": "L"}}},
			{"sku_code": "TEE-" + suffix + "-WM", "price_minor": 2199, "currency": "USD", "initial_on_hand": 5,
				"option_values": []map[string]any{{"option_name": "Color", "value": "White"}, {"option_name": "Size", "value": "M"}}},
		},
	}
	st, created := api(t, http.MethodPost, "/api/admin/v1/products", req, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, created, "create product")
	pid := s(created["id"])

	// 下架前不可公开访问 → 上架后可见
	st, body := api(t, http.MethodPost, "/api/admin/v1/products/"+pid+"/publish", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, body, "publish product")
	st, prod := api(t, http.MethodGet, "/api/v1/catalog/products/"+pid, nil, map[string]string{"Accept-Language": "en"})
	wantStatus(t, st, 200, prod, "public product")
	if len(list(prod["skus"])) != 3 {
		t.Fatalf("expected 3 skus, got %v", prod["skus"])
	}
	if len(list(prod["options"])) != 3 || len(list(prod["attributes"])) != 1 {
		t.Fatalf("options/attributes not exposed: %v / %v", prod["options"], prod["attributes"])
	}
	skuID := ""
	for _, sk := range list(prod["skus"]) {
		sm := m(sk)
		if s(sm["sku_code"]) == "TEE-"+suffix+"-BM" {
			skuID = s(sm["id"])
		}
		if len(list(sm["option_values"])) != 2 {
			t.Fatalf("sku option_values missing: %v", sm)
		}
	}
	if skuID == "" {
		t.Fatal("sku not found")
	}
	embID := ""
	for _, o := range list(prod["options"]) {
		if s(m(o)["name"]) == "Embroidery" {
			embID = s(m(o)["id"])
		}
	}
	// 自由文本缺失 → 400 校验失败；提供后进入购物车快照
	st, bad := addItem(t, nil, skuID, 1, []map[string]any{})
	wantStatus(t, st, 400, bad, "add item missing free-text")
	st, cart := addItem(t, nil, skuID, 2, []map[string]any{{"option_id": embID, "value": "Happy Birthday"}})
	wantStatus(t, st, 201, cart, "add item with free-text")
	items := list(cart["items"])
	if len(items) != 1 {
		t.Fatalf("unexpected cart items: %v", items)
	}
	opts := map[string]string{}
	for _, o := range list(m(items[0])["options"]) {
		om := m(o)
		opts[s(om["option_name"])] = s(om["value"])
	}
	if opts["Color"] != "Black" || opts["Size"] != "M" || opts["Embroidery"] != "Happy Birthday" {
		t.Fatalf("cart option snapshot wrong: %v", opts)
	}

	// 下单：订单明细快照包含选项与属性
	gh := map[string]string{"X-Cart-Token": s(cart["cart_token"])}
	st, q := getQuote(t, gh, "standard")
	wantStatus(t, st, 200, q, "quote")
	st, order := postOrder(t, gh, "snap@example.test", s(q["pricing_version"]), idemKey())
	wantStatus(t, st, 201, order, "create order")
	item := m(list(order["items"])[0])
	itemOpts := map[string]string{}
	for _, o := range list(item["options"]) {
		itemOpts[s(m(o)["option_name"])] = s(m(o)["value"])
	}
	if itemOpts["Embroidery"] != "Happy Birthday" || itemOpts["Color"] != "Black" || itemOpts["Size"] != "M" {
		t.Fatalf("order option snapshot wrong: %v", itemOpts)
	}
	attrs := list(item["attributes"])
	if len(attrs) != 1 || s(m(attrs[0])["value"]) != "Cotton" && s(m(attrs[0])["value"]) != "cotton" {
		t.Fatalf("order attribute snapshot wrong: %v", attrs)
	}
	if n(m(item["unit_price"])["amount_minor"]) != 1999 || n(item["quantity"]) != 2 {
		t.Fatalf("order line price snapshot wrong: %v", item)
	}
}

// UC-CAT-002：修改商品 slug 自动生成单跳 301；链式修改折叠为最终目标，旧路径无死链。
func TestProductSlugRedirectChainFolded(t *testing.T) {
	adminHdr := adminAuth(t)
	suffix := strings.ReplaceAll(ids.New(), "-", "")[:8]
	h1, h2, h3 := "slug-a-"+suffix, "slug-b-"+suffix, "slug-c-"+suffix
	p := createProduct(t, adminHdr, h1, "Slug Product", "Slug 商品", 1000, 5, "USD")

	st, ap := api(t, http.MethodGet, "/api/admin/v1/products/"+p.ID, nil, adminHdr)
	wantStatus(t, st, 200, ap, "admin product")
	st, upd := api(t, http.MethodPatch, "/api/admin/v1/products/"+p.ID, map[string]any{"version": n(ap["version"]), "handle": h2}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upd, "rename to h2")
	st, ap = api(t, http.MethodGet, "/api/admin/v1/products/"+p.ID, nil, adminHdr)
	wantStatus(t, st, 200, ap, "admin product v2")
	st, upd = api(t, http.MethodPatch, "/api/admin/v1/products/"+p.ID, map[string]any{"version": n(ap["version"]), "handle": h3}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upd, "rename to h3")

	// h1 → h3（单跳，链式折叠）；h2 → h3；当前路径有效
	st, r1 := api(t, http.MethodGet, "/api/v1/catalog/redirects?path=/products/"+h1, nil, nil)
	wantStatus(t, st, 200, r1, "redirect h1")
	if r1["found"] != true || n(r1["status"]) != 301 || s(r1["to"]) != "/products/"+h3 {
		t.Fatalf("h1 redirect wrong: %v", r1)
	}
	st, r2 := api(t, http.MethodGet, "/api/v1/catalog/redirects?path=/products/"+h2, nil, nil)
	wantStatus(t, st, 200, r2, "redirect h2")
	if r2["found"] != true || n(r2["status"]) != 301 || s(r2["to"]) != "/products/"+h3 {
		t.Fatalf("h2 redirect wrong: %v", r2)
	}
	st, r3 := api(t, http.MethodGet, "/api/v1/catalog/redirects?path=/products/"+h3, nil, nil)
	wantStatus(t, st, 200, r3, "current path")
	if r3["found"] != true || n(r3["status"]) != 200 {
		t.Fatalf("current path resolution wrong: %v", r3)
	}
	// 不存在的路径 → found=false
	st, r4 := api(t, http.MethodGet, "/api/v1/catalog/redirects?path=/products/nope-"+suffix, nil, nil)
	wantStatus(t, st, 200, r4, "unknown path")
	if r4["found"] != false {
		t.Fatalf("unknown path must not resolve: %v", r4)
	}
	// slug 变更发出契约事件 slug.changed
	events := sqlInt(t, `SELECT count(*) FROM platform.outbox WHERE tenant_id = $1::uuid AND aggregate_id = $2::uuid AND event_type = 'slug.changed'`, tid(), p.ID)
	if events != 2 {
		t.Fatalf("expected 2 slug.changed events, got %d", events)
	}
}

// UC-CAT-003：商品改价后已下单订单快照不变；新结算按新价格重算。
func TestOrderSnapshotImmutableAfterPriceChange(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "price-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Price Product", "改价商品", 1999, 10, "USD")
	c := registerCustomer(t, "price")
	order := placeOrder(t, p, p.SKUs[0].Code, 1, "", &c)
	oid := s(order["id"])
	before := adminOrder(t, adminHdr, oid)
	beforeItem := m(list(before["items"])[0])
	if n(m(beforeItem["unit_price"])["amount_minor"]) != 1999 {
		t.Fatalf("unexpected initial unit price: %v", beforeItem["unit_price"])
	}

	// 管理端改价 1999 → 2499
	sku := p.SKUs[0]
	st, upd := api(t, http.MethodPatch, "/api/admin/v1/products/"+p.ID+"/skus/"+sku.ID, map[string]any{
		"sku_code": sku.Code, "price_minor": 2499, "currency": "USD",
		"option_values": []map[string]any{{"option_name": "Color", "value": "Black"}, {"option_name": "Size", "value": "M"}},
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upd, "update sku price")

	// 订单快照不变
	after := adminOrder(t, adminHdr, oid)
	afterItem := m(list(after["items"])[0])
	if n(m(afterItem["unit_price"])["amount_minor"]) != 1999 || n(m(afterItem["line_total"])["amount_minor"]) != 1999 {
		t.Fatalf("order snapshot mutated after price change: %v", afterItem)
	}
	if n(m(after["grand_total"])["amount_minor"]) != n(m(before["grand_total"])["amount_minor"]) {
		t.Fatalf("order total mutated: %v", after["grand_total"])
	}
	// 新结算按新价格：新客户加购 → 购物车单价 2499、报价 2499
	c2 := registerCustomer(t, "price2")
	st, cart := addItem(t, c2.Hdr, sku.ID, 1, lineOptions(p, "x"))
	wantStatus(t, st, 201, cart, "add after price change")
	if n(m(m(list(cart["items"])[0])["unit_price"])["amount_minor"]) != 2499 {
		t.Fatalf("cart did not pick new price: %v", cart["items"])
	}
	st, q := getQuote(t, c2.Hdr, "standard")
	wantStatus(t, st, 200, q, "quote after price change")
	if n(m(q["subtotal"])["amount_minor"]) != 2499 {
		t.Fatalf("quote did not use new price: %v", q)
	}
}

// UC-CAT-004：多语言内容按 Accept-Language 正确显示，不串语言；缺语言回退英文。
func TestLocalizedCatalogAndContent(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "l10n-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "English Tee", "中文 T 恤", 1200, 5, "USD")
	st, en := api(t, http.MethodGet, "/api/v1/catalog/products/"+p.ID, nil, map[string]string{"Accept-Language": "en-US,en;q=0.9"})
	wantStatus(t, st, 200, en, "en product")
	if s(en["name"]) != "English Tee" || !strings.Contains(s(en["description"]), "English description") {
		t.Fatalf("en localization wrong: %v", en["name"])
	}
	st, zh := api(t, http.MethodGet, "/api/v1/catalog/products/"+p.ID, nil, map[string]string{"Accept-Language": "zh-CN,zh;q=0.9"})
	wantStatus(t, st, 200, zh, "zh product")
	if s(zh["name"]) != "中文 T 恤" || !strings.Contains(s(zh["description"]), "中文描述") {
		t.Fatalf("zh-CN localization wrong: %v / %v", zh["name"], zh["description"])
	}
	// 未提供语言 → 回退英文（不串用到 zh-CN）
	st, fr := api(t, http.MethodGet, "/api/v1/catalog/products/"+p.ID, nil, map[string]string{"Accept-Language": "fr-FR"})
	wantStatus(t, st, 200, fr, "fr fallback")
	if s(fr["name"]) != "English Tee" {
		t.Fatalf("fallback locale wrong: %v", fr["name"])
	}
	// 列表接口同样本地化
	st, listZh := api(t, http.MethodGet, "/api/v1/catalog/products?query=English%20Tee", nil, map[string]string{"Accept-Language": "zh-CN"})
	wantStatus(t, st, 200, listZh, "list zh")
	found := false
	for _, it := range list(listZh["items"]) {
		if s(m(it)["id"]) == p.ID && s(m(it)["name"]) == "中文 T 恤" {
			found = true
		}
	}
	if !found {
		t.Fatalf("list not localized: %v", listZh["items"])
	}
	// 内容页：精确语言 → 主语言 → en 回退
	st, pg := api(t, http.MethodGet, "/api/v1/content/pages/about", nil, map[string]string{"Accept-Language": "zh-CN"})
	wantStatus(t, st, 200, pg, "page zh")
	if s(pg["title"]) != "关于 NiceShoply" {
		t.Fatalf("page zh title wrong: %v", pg["title"])
	}
	st, pgEn := api(t, http.MethodGet, "/api/v1/content/pages/about", nil, map[string]string{"Accept-Language": "de-DE"})
	wantStatus(t, st, 200, pgEn, "page fallback")
	if s(pgEn["title"]) != "About NiceShoply" {
		t.Fatalf("page fallback wrong: %v", pgEn["title"])
	}
}

// UC-CAT-005：富文本内容含脚本时服务端净化后输出，不执行 XSS。
func TestRichTextContentSanitizedOnRead(t *testing.T) {
	slug := "xss-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	raw := `<h2>Safe</h2><script>alert(1)</script><p onclick="steal()">Body</p><a href="javascript:alert(2)">bad</a><a href="https://example.com">good</a><iframe src="https://evil.example"></iframe><img src="x" onerror="hack()">`
	sqlExec(t, `INSERT INTO content.pages (tenant_id, id, slug, locale, title, body_html, status, published_at) VALUES ($1::uuid, $2::uuid, $3, 'en', 'XSS Page', $4, 'published', $5)`,
		tid(), ids.New(), slug, raw, time.Now().UTC())
	st, pg := api(t, http.MethodGet, "/api/v1/content/pages/"+slug, nil, nil)
	wantStatus(t, st, 200, pg, "get page")
	out := strings.ToLower(s(pg["body_html"]))
	for _, bad := range []string{"<script", "alert(1)", "onclick", "steal()", "javascript:", "<iframe", "evil.example", "onerror", "hack()"} {
		if strings.Contains(out, bad) {
			t.Fatalf("unsafe content %q survived sanitization: %s", bad, out)
		}
	}
	if !strings.Contains(out, "<h2>safe</h2>") || !strings.Contains(out, "body") || !strings.Contains(out, `href="https://example.com"`) {
		t.Fatalf("safe markup lost: %s", out)
	}
	// 即使存储层出现脏数据，读取时再次净化；博客正文同样处理
	postSlug := "post-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	sqlExec(t, `INSERT INTO content.blog_posts (tenant_id, id, slug, locale, title, excerpt, body_html, author, tags, status, published_at) VALUES ($1::uuid, $2::uuid, $3, 'en', 'Post', 'ex', $4, 'Team', ARRAY['news'], 'published', $5)`,
		tid(), ids.New(), postSlug, `<p>Hi</p><script>evil()</script>`, time.Now().UTC())
	st, post := api(t, http.MethodGet, "/api/v1/content/blog/posts/"+postSlug, nil, nil)
	wantStatus(t, st, 200, post, "get post")
	if strings.Contains(strings.ToLower(s(post["body_html"])), "script") || !strings.Contains(s(post["body_html"]), "Hi") {
		t.Fatalf("post not sanitized: %v", post["body_html"])
	}
}
