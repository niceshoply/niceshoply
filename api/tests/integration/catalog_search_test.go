//go:build integration

// spec: UC-SRCH-001, UC-SRCH-002, UC-SRCH-003, UC-SRCH-004, UC-SRCH-005, UC-SRCH-006, UC-SRCH-007
package integration

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"

	catalogapp "niceshoply/api/internal/catalog/app"
	"niceshoply/api/internal/catalog/domain"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/flags"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

// ---------- 检索测试辅助 ----------

// searchSKU 检索用商品 SKU（Color/Size 为 select 选项，Embroidery 为自由文本选项）。
type searchSKU struct {
	price      int64
	color      string // 空 = 该 SKU 不含 Color 选项
	size       string // 空 = 该 SKU 不含 Size 选项
	embroidery string // 空 = 不含自由文本
}

// searchSpec 检索用商品参数。
type searchSpec struct {
	enName, zhName string
	enDesc, zhDesc string
	skus           []searchSKU
	attrs          map[string]string // 属性 code → value（需先 ensureSearchAttribute）
	attrIDs        map[string]string // 属性 code → definition id
	categoryIDs    []string
	publish        bool
}

// ensureSearchAttribute 创建（或复用）属性定义并返回 id。
func ensureSearchAttribute(t *testing.T, adminHdr map[string]string, code, typ string, options ...string) string {
	t.Helper()
	body := map[string]any{"code": code, "name": "Search " + code, "type": typ, "filterable": true}
	if len(options) > 0 {
		opts := []map[string]any{}
		for _, o := range options {
			opts = append(opts, map[string]any{"value": o, "label": strings.ToUpper(o[:1]) + o[1:]})
		}
		body["options"] = opts
	}
	st, created := api(t, http.MethodPost, "/api/admin/v1/attributes", body, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, created, "create attribute "+code)
	return s(created["id"])
}

// createSearchCategory 创建已发布分类并返回 id。
func createSearchCategory(t *testing.T, adminHdr map[string]string, handle string) string {
	t.Helper()
	st, body := api(t, http.MethodPost, "/api/admin/v1/categories", map[string]any{"handle": handle, "name": "Search " + handle, "is_published": true}, adminHdr)
	wantStatus(t, st, 201, body, "create category "+handle)
	return s(body["id"])
}

// uniq 返回 UUIDv7 的随机段（前 12 位为毫秒时间戳，同一毫秒内会重复，不能用作唯一后缀）。
func uniq() string { return strings.ReplaceAll(ids.New(), "-", "")[20:] }

// createSearchProduct 通过管理端 API 创建商品（spec.publish 时上架），返回商品 ID 与 handle。
func createSearchProduct(t *testing.T, adminHdr map[string]string, handle string, spec searchSpec) (string, string) {
	t.Helper()
	suffix := strings.ToUpper(strings.ReplaceAll(handle, "-", ""))
	skus := []map[string]any{}
	for i, sk := range spec.skus {
		ovs := []map[string]any{}
		if sk.color != "" {
			ovs = append(ovs, map[string]any{"option_name": "Color", "value": sk.color})
		}
		if sk.size != "" {
			ovs = append(ovs, map[string]any{"option_name": "Size", "value": sk.size})
		}
		if sk.embroidery != "" {
			ovs = append(ovs, map[string]any{"option_name": "Embroidery", "value": sk.embroidery})
		}
		skus = append(skus, map[string]any{"sku_code": "S" + suffix + "-" + itoa(int64(i)), "price_minor": sk.price, "currency": "USD", "initial_on_hand": 3, "option_values": ovs})
	}
	body := map[string]any{
		"handle": handle,
		"translations": []map[string]any{
			{"locale": "en", "name": spec.enName, "description": spec.enDesc},
			{"locale": "zh-CN", "name": spec.zhName, "description": spec.zhDesc},
		},
		"options": []map[string]any{
			{"name": "Color", "type": "select", "values": []map[string]any{{"value": "Black"}, {"value": "White"}}},
			{"name": "Size", "type": "select", "values": []map[string]any{{"value": "M"}, {"value": "L"}}},
			{"name": "Embroidery", "type": "input"},
		},
		"skus": skus,
	}
	if len(spec.attrs) > 0 {
		attrs := []map[string]any{}
		pos := 1
		for code, v := range spec.attrs {
			attrs = append(attrs, map[string]any{"definition_id": spec.attrIDs[code], "value": v, "position": pos})
			pos++
		}
		body["attributes"] = attrs
	}
	if len(spec.categoryIDs) > 0 {
		body["category_ids"] = spec.categoryIDs
	}
	st, created := api(t, http.MethodPost, "/api/admin/v1/products", body, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, created, "create product "+handle)
	pid := s(created["id"])
	if spec.publish {
		st, pub := api(t, http.MethodPost, "/api/admin/v1/products/"+pid+"/publish", nil, with(adminHdr, "Idempotency-Key", idemKey()))
		wantStatus(t, st, 200, pub, "publish "+handle)
	}
	return pid, handle
}

// listPage 请求公开列表/搜索接口，返回 handle 列表与 next_cursor。
func listPage(t *testing.T, path string, headers map[string]string) ([]string, string) {
	t.Helper()
	st, body := api(t, http.MethodGet, path, nil, headers)
	wantStatus(t, st, 200, body, path)
	handles := []string{}
	for _, it := range list(body["items"]) {
		handles = append(handles, s(m(it)["handle"]))
	}
	return handles, s(body["next_cursor"])
}

// wantBad 断言 400 与错误码。
func wantBad(t *testing.T, path, code string) {
	t.Helper()
	st, body := api(t, http.MethodGet, path, nil, nil)
	if st != 400 {
		t.Fatalf("%s: expected 400, got %d %v", path, st, body)
	}
	wantErrCode(t, body, code)
}

func sortedCopy(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func wantSet(t *testing.T, got, want []string, label string) {
	t.Helper()
	if strings.Join(sortedCopy(got), "|") != strings.Join(sortedCopy(want), "|") {
		t.Fatalf("%s: got %v want %v", label, got, want)
	}
}

func wantSeq(t *testing.T, got, want []string, label string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%s: got %v want %v", label, got, want)
	}
}

// collectPages 以 limit 逐页收集全部 handle，返回结果与页数。
func collectPages(t *testing.T, basePath string, limit int, headers map[string]string) ([]string, int) {
	t.Helper()
	var all []string
	pages := 0
	cursor := ""
	for {
		pages++
		if pages > 50 {
			t.Fatalf("too many pages for %s", basePath)
		}
		path := basePath + "&limit=" + itoa(int64(limit))
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		handles, next := listPage(t, path, headers)
		all = append(all, handles...)
		if next == "" {
			return all, pages
		}
		if len(handles) == 0 {
			t.Fatalf("empty page with cursor for %s", basePath)
		}
		cursor = next
	}
}

func searchQuery(params ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(params); i += 2 {
		q.Add(params[i], params[i+1])
	}
	return q.Encode()
}

// ---------- UC-SRCH-001 ----------

// UC-SRCH-001：关键词经 FTS（simple 分词）命中各语言名称/描述；中文与子串关键词由名称 ILIKE 回退命中；默认按最新排序。
func TestCatalogSearchKeywordFTSAndSubstringFallback(t *testing.T) {
	adminHdr := adminAuth(t)
	sfx := uniq()
	kw := "srch" + sfx
	base := searchSpec{publish: true, skus: []searchSKU{{price: 1000, color: "Black", size: "M"}}}
	_, _ = createSearchProduct(t, adminHdr, "srch-a-"+sfx, searchSpec{enName: "Aurora " + kw + " Scarf", zhName: "极光围巾", enDesc: "Soft wool scarf", zhDesc: "柔软羊毛围巾",
		skus: base.skus, publish: true})
	_, _ = createSearchProduct(t, adminHdr, "srch-b-"+sfx, searchSpec{enName: "Borealis Hat", zhName: "探险帽", enDesc: "Made for " + kw + " explorers", zhDesc: "探险帽",
		skus: base.skus, publish: true})
	_, _ = createSearchProduct(t, adminHdr, "srch-d-"+sfx, searchSpec{enName: "Delta " + kw + " Belt", zhName: "德尔塔腰带", enDesc: "Leather belt", zhDesc: "皮带",
		skus: base.skus, publish: true})
	_, _ = createSearchProduct(t, adminHdr, "srch-c-"+sfx, searchSpec{enName: "Cedar Coat", zhName: "雪松大衣", enDesc: "Warm coat", zhDesc: "保暖大衣", skus: base.skus, publish: true})

	// FTS：名称命中（A、D）与仅描述命中（B）都返回；默认按最新排序（D 最后创建）
	got, next := listPage(t, "/api/v1/catalog/search?q="+kw, nil)
	wantSeq(t, got, []string{"srch-d-" + sfx, "srch-b-" + sfx, "srch-a-" + sfx}, "fts keyword search")
	if next != "" {
		t.Fatalf("3 items must fit one default page, got cursor %q", next)
	}
	// 多词按词匹配（与顺序无关），无需连续子串
	wantSeq(t, mustList(t, "/api/v1/catalog/search?q="+url.QueryEscape("scarf aurora")), []string{"srch-a-" + sfx}, "multi-word fts")
	// 中文：simple 分词无法切分“极光”，由名称 ILIKE 子串回退命中（zh-CN 名称）
	wantSeq(t, mustList(t, "/api/v1/catalog/search?q="+url.QueryEscape("极光")), []string{"srch-a-" + sfx}, "chinese substring fallback")
	// 英文子串（非完整词）同样回退命中
	wantSeq(t, mustList(t, "/api/v1/catalog/search?q=urora"), []string{"srch-a-" + sfx}, "substring fallback")
	// 列表接口 query 与搜索共用同一实现
	wantSet(t, mustList(t, "/api/v1/catalog/products?query="+kw), []string{"srch-a-" + sfx, "srch-b-" + sfx, "srch-d-" + sfx}, "list query")
	// 无命中返回空数组
	if got := mustList(t, "/api/v1/catalog/search?q=nothing-"+sfx); len(got) != 0 {
		t.Fatalf("expected no matches, got %v", got)
	}
}

func mustList(t *testing.T, path string, headers ...map[string]string) []string {
	t.Helper()
	hdr := map[string]string(nil)
	if len(headers) > 0 {
		hdr = headers[0]
	}
	handles, _ := listPage(t, path, hdr)
	return handles
}

// ---------- UC-SRCH-002 ----------

// UC-SRCH-002：价格区间按任一 SKU price_minor 闭区间命中（含边界），价格排序以最低 SKU 价为键；非法价格参数返回 400。
func TestCatalogSearchPriceRangeFilter(t *testing.T) {
	adminHdr := adminAuth(t)
	sfx := uniq()
	kw := "price" + sfx
	coll := createSearchCategory(t, adminHdr, "srch-price-"+sfx)
	mk := func(name string, prices ...int64) string {
		skus := []searchSKU{}
		for _, p := range prices {
			skus = append(skus, searchSKU{price: p, color: "Black", size: "M"})
		}
		handle := "srch-price-" + strings.ToLower(name) + "-" + sfx
		_, _ = createSearchProduct(t, adminHdr, handle, searchSpec{enName: strings.ToUpper(name) + " " + kw, zhName: name + "商品",
			skus: skus, categoryIDs: []string{coll}, publish: true})
		return handle
	}
	p1 := mk("alto", 1000, 1200)
	p2 := mk("bravo", 2500)
	p3 := mk("charlie", 500, 1500)
	p4 := mk("delta", 2000)
	// 未归入分类的同名前缀商品：不应出现在 collection 过滤结果中（但仍可被搜索接口按价格范围命中/排除）
	_, _ = createSearchProduct(t, adminHdr, "srch-price-echo-"+sfx, searchSpec{enName: "ECHO " + kw, zhName: "echo商品",
		skus: []searchSKU{{price: 1000, color: "Black", size: "M"}}, publish: true})
	base := "/api/v1/catalog/products?" + searchQuery("collection", "srch-price-"+sfx)

	wantSet(t, mustList(t, base+"&"+searchQuery("min_price", "1000", "max_price", "2000")), []string{p1, p3, p4}, "any sku inside range")
	wantSet(t, mustList(t, base+"&"+searchQuery("min_price", "2000")), []string{p2, p4}, "min bound inclusive")
	wantSet(t, mustList(t, base+"&"+searchQuery("max_price", "500")), []string{p3}, "max bound inclusive")
	wantSet(t, mustList(t, base+"&"+searchQuery("min_price", "1000", "max_price", "1000")), []string{p1}, "exact price")
	wantSet(t, mustList(t, base+"&"+searchQuery("min_price", "3000")), []string{}, "above all")
	wantSet(t, mustList(t, base+"&"+searchQuery("min_price", "0", "max_price", "999999999999")), []string{p1, p2, p3, p4}, "wide range")
	// 搜索接口同样支持价格筛选
	wantSet(t, mustList(t, "/api/v1/catalog/search?"+searchQuery("q", kw, "min_price", "1500", "max_price", "2500")), []string{p2, p3, p4}, "search price filter")
	// 价格排序以最低 SKU 价为键
	wantSeq(t, mustList(t, base+"&"+searchQuery("sort", "price_asc")), []string{p3, p1, p4, p2}, "price_asc")
	wantSeq(t, mustList(t, base+"&"+searchQuery("sort", "price_desc")), []string{p2, p4, p1, p3}, "price_desc")

	// 非法参数 → 400
	wantBad(t, base+"&"+searchQuery("min_price", "-1"), apperr.CodeValidationFailed)
	wantBad(t, base+"&"+searchQuery("max_price", "abc"), apperr.CodeInvalidFormat)
	wantBad(t, base+"&"+searchQuery("min_price", "10.5"), apperr.CodeInvalidFormat)
	wantBad(t, base+"&"+searchQuery("min_price", "2000", "max_price", "1000"), apperr.CodeValidationFailed)
	wantBad(t, "/api/v1/catalog/search?"+searchQuery("q", kw, "min_price", "-5"), apperr.CodeValidationFailed)
	wantBad(t, "/api/v1/catalog/search?"+searchQuery("q", kw, "min_price", "5", "max_price", "1"), apperr.CodeValidationFailed)
}

// ---------- UC-SRCH-003 ----------

// UC-SRCH-003：属性（含 number 区间）与选项（select/自由文本）筛选；同 key OR、跨 key AND；按 SKU 快照匹配选项值。
func TestCatalogSearchAttributeAndOptionFilters(t *testing.T) {
	adminHdr := adminAuth(t)
	sfx := uniq()
	kw := "attr" + sfx
	material := "material_" + sfx
	weight := "weight_" + sfx
	attrIDs := map[string]string{
		material: ensureSearchAttribute(t, adminHdr, material, "select", "cotton", "wool"),
		weight:   ensureSearchAttribute(t, adminHdr, weight, "number"),
	}
	coll := createSearchCategory(t, adminHdr, "srch-attr-"+sfx)
	mk := func(name string, attrs map[string]string, skus ...searchSKU) string {
		handle := "srch-attr-" + strings.ToLower(name) + "-" + sfx
		_, _ = createSearchProduct(t, adminHdr, handle, searchSpec{enName: strings.ToUpper(name) + " " + kw, zhName: name + "商品",
			skus: skus, attrs: attrs, attrIDs: attrIDs, categoryIDs: []string{coll}, publish: true})
		return handle
	}
	a := mk("alpha", map[string]string{material: "cotton", weight: "250"}, searchSKU{price: 1000, color: "Black", size: "M", embroidery: "Happy Birthday"}, searchSKU{price: 1200, color: "Black", size: "L"})
	b := mk("bravo", map[string]string{material: "wool", weight: "600"}, searchSKU{price: 800, color: "Black", size: "M"})
	c := mk("charlie", map[string]string{material: "cotton", weight: "900"}, searchSKU{price: 900, color: "White", size: "M"}, searchSKU{price: 950, color: "White", size: "L", embroidery: "Thanks"})
	d := mk("delta", nil, searchSKU{price: 700, color: "Black", size: "M"})

	// 属性精确值；同 key 多值 OR；跨 key AND
	q := func(attrs ...string) string {
		v := url.Values{}
		v.Set("collection", "srch-attr-"+sfx)
		for _, a := range attrs {
			v.Add("attributes", a)
		}
		return "/api/v1/catalog/products?" + v.Encode()
	}
	wantSet(t, mustList(t, q(material+":cotton")), []string{a, c}, "attribute exact")
	wantSet(t, mustList(t, q(material+":cotton", material+":wool")), []string{a, b, c}, "same key OR")
	wantSet(t, mustList(t, q(material+":cotton", weight+":..500")), []string{a}, "cross key AND with range")
	wantSet(t, mustList(t, q(weight+":500..")), []string{b, c}, "open lower bound")
	wantSet(t, mustList(t, q(weight+":300..800")), []string{b}, "closed range")
	wantSet(t, mustList(t, q(weight+":..250")), []string{a}, "open upper bound")
	wantSet(t, mustList(t, q(material+":Cotton")), []string{}, "attribute value is case-sensitive")
	// 选项：key 不区分大小写、value 区分大小写；按 SKU 快照匹配（A/B 定义了 White 但没有 White SKU）
	wantSet(t, mustList(t, q("color:Black")), []string{a, b, d}, "option exact")
	wantSet(t, mustList(t, q("Color:Black")), []string{a, b, d}, "option key case-insensitive")
	wantSet(t, mustList(t, q("color:black")), []string{}, "option value case-sensitive")
	wantSet(t, mustList(t, q("color:White")), []string{c}, "option matched on sku snapshot")
	wantSet(t, mustList(t, q("color:Black", "color:White")), []string{a, b, c, d}, "option same key OR")
	wantSet(t, mustList(t, q("color:Black", material+":wool")), []string{b}, "option AND attribute")
	// 自由文本选项
	wantSet(t, mustList(t, q("Embroidery:Happy Birthday")), []string{a}, "free text option")
	wantSet(t, mustList(t, q("embroidery:Thanks")), []string{c}, "free text option key case-insensitive")
	wantSet(t, mustList(t, q("embroidery:Hello")), []string{}, "free text no match")
	wantSet(t, mustList(t, q(material+":cotton", "embroidery:Thanks")), []string{c}, "attribute AND free text")
	// 未知 key 不报错（选项名由商品自由定义），命中为空
	wantSet(t, mustList(t, q("nosuchkey:x")), []string{}, "unknown key")
	// 与关键词组合
	wantSet(t, mustList(t, "/api/v1/catalog/search?"+searchQuery("q", kw, "attributes", material+":wool")), []string{b}, "search with attribute filter")
	wantSet(t, mustList(t, "/api/v1/catalog/search?"+searchQuery("q", kw, "attributes", material+":cotton", "max_price", "950")), []string{c}, "search attribute AND price")

	// 区间语法只适用于 number 属性
	wantBad(t, q(material+":1..2"), apperr.CodeValidationFailed)
	wantBad(t, q("color:1..2"), apperr.CodeValidationFailed)
}

// ---------- UC-SRCH-004 ----------

// UC-SRCH-004：newest/price/name/relevance 排序；各排序游标分页稳定（无重复、无遗漏）；旧版游标兼容且与排序绑定；
// catalog.search_v2 开启且未传 sort 时按本地化名称升序单页返回，显式 sort 优先并正常分页。
func TestCatalogSearchSortAndCursorStability(t *testing.T) {
	adminHdr := adminAuth(t)
	sfx := uniq()
	kw := "sort" + sfx
	coll := createSearchCategory(t, adminHdr, "srch-sort-"+sfx)
	type spec struct {
		name  string
		price int64
	}
	// 创建顺序刻意与名称/价格顺序不同
	order := []spec{{"Alfa", 4500}, {"Echo", 500}, {"Bravo", 3500}, {"Delta", 1500}, {"Charlie", 2500}}
	idsByKey := map[string]string{}
	for _, sp := range order {
		idsByKey[sp.name] = "srch-sort-" + strings.ToLower(sp.name) + "-" + sfx
		_, _ = createSearchProduct(t, adminHdr, idsByKey[sp.name], searchSpec{
			enName: sp.name + " " + kw + " Tee", zhName: sp.name[0:1] + "款 " + kw, enDesc: sp.name + " tee", zhDesc: sp.name + " T 恤",
			skus: []searchSKU{{price: sp.price, color: "Black", size: "M"}}, categoryIDs: []string{coll}, publish: true,
		})
	}
	h := func(names ...string) []string {
		out := []string{}
		for _, n := range names {
			out = append(out, idsByKey[n])
		}
		return out
	}
	base := "/api/v1/catalog/products?" + searchQuery("collection", "srch-sort-"+sfx)
	// 默认与显式 newest 一致（最新优先）
	wantSeq(t, mustList(t, base+"&"+searchQuery("limit", "20")), h("Charlie", "Delta", "Bravo", "Echo", "Alfa"), "default newest")
	wantSeq(t, mustList(t, base+"&"+searchQuery("sort", "newest", "limit", "20")), h("Charlie", "Delta", "Bravo", "Echo", "Alfa"), "explicit newest")
	// 名称升序（en 与 zh-CN 本地化名称）
	wantSeq(t, mustList(t, base+"&"+searchQuery("sort", "name_asc", "limit", "20"), map[string]string{"Accept-Language": "en"}), h("Alfa", "Bravo", "Charlie", "Delta", "Echo"), "name_asc en")
	wantSeq(t, mustList(t, base+"&"+searchQuery("sort", "name_asc", "limit", "20"), map[string]string{"Accept-Language": "zh-CN"}), h("Alfa", "Bravo", "Charlie", "Delta", "Echo"), "name_asc zh")
	wantSeq(t, mustList(t, base+"&"+searchQuery("sort", "price_asc", "limit", "20")), h("Echo", "Delta", "Charlie", "Bravo", "Alfa"), "price_asc")
	wantSeq(t, mustList(t, base+"&"+searchQuery("sort", "price_desc", "limit", "20")), h("Alfa", "Bravo", "Charlie", "Delta", "Echo"), "price_desc")

	// 游标分页：limit=2 逐页收集，各排序均与整页顺序一致
	for _, c := range []struct{ sort, label string }{{"newest", "newest"}, {"name_asc", "name_asc"}, {"price_asc", "price_asc"}, {"price_desc", "price_desc"}} {
		want := mustList(t, base+"&"+searchQuery("sort", c.sort, "limit", "20"))
		got, pages := collectPages(t, base+"&"+searchQuery("sort", c.sort), 2, nil)
		wantSeq(t, got, want, "paginate "+c.label)
		if pages != 3 {
			t.Fatalf("%s: expected 3 pages, got %d", c.label, pages)
		}
	}

	// 旧版游标兼容：默认列表游标可用于 sort=newest 的下一页，但不能用于其他排序
	_, legacyCursor := listPage(t, base+"&"+searchQuery("limit", "2"), nil)
	if legacyCursor == "" || strings.HasPrefix(legacyCursor, "v2.") {
		t.Fatalf("default newest cursor must keep legacy format, got %q", legacyCursor)
	}
	wantSeq(t, mustList(t, base+"&"+searchQuery("sort", "newest", "limit", "2", "cursor", legacyCursor)), h("Bravo", "Echo"), "legacy cursor page 2")
	wantBad(t, base+"&"+searchQuery("sort", "price_asc", "limit", "2", "cursor", legacyCursor), apperr.CodeInvalidFormat)
	// v2 游标与排序绑定
	_, priceCursor := listPage(t, base+"&"+searchQuery("sort", "price_asc", "limit", "2"), nil)
	if !strings.HasPrefix(priceCursor, "v2.") {
		t.Fatalf("price_asc cursor must be v2, got %q", priceCursor)
	}
	wantBad(t, base+"&"+searchQuery("sort", "price_desc", "limit", "2", "cursor", priceCursor), apperr.CodeInvalidFormat)
	wantBad(t, base+"&"+searchQuery("sort", "name_asc", "limit", "2", "cursor", "garbage"), apperr.CodeInvalidFormat)

	// relevance：名称命中 > 仅描述命中；同分按最新
	rkw := "rel" + sfx
	rh := func(i int) string { return "srch-rel-" + itoa(int64(i)) + "-" + sfx }
	relSKU := []searchSKU{{price: 1000, color: "Black", size: "M"}}
	_, _ = createSearchProduct(t, adminHdr, rh(1), searchSpec{enName: rkw + " " + rkw + " Cape", zhName: "斗篷一", skus: relSKU, publish: true})
	_, _ = createSearchProduct(t, adminHdr, rh(2), searchSpec{enName: "Aurora " + rkw + " Cape", zhName: "斗篷二", skus: relSKU, publish: true})
	_, _ = createSearchProduct(t, adminHdr, rh(3), searchSpec{enName: "Borealis Cape", zhName: "斗篷三", enDesc: "Made for " + rkw + " hikers", skus: relSKU, publish: true})
	_, _ = createSearchProduct(t, adminHdr, rh(4), searchSpec{enName: "Cedar " + rkw + " Cape", zhName: "斗篷四", skus: relSKU, publish: true})
	wantSeq(t, mustList(t, "/api/v1/catalog/search?"+searchQuery("q", rkw, "sort", "relevance", "limit", "20")), []string{rh(1), rh(4), rh(2), rh(3)}, "relevance order")
	got, pages := collectPages(t, "/api/v1/catalog/search?"+searchQuery("q", rkw, "sort", "relevance"), 1, nil)
	wantSeq(t, got, []string{rh(1), rh(4), rh(2), rh(3)}, "relevance paginate")
	if pages != 4 {
		t.Fatalf("relevance: expected 4 pages, got %d", pages)
	}

	// catalog.search_v2：未传 sort → 本地化名称升序、单页无游标；显式 sort 优先且正常分页
	st, upd := api(t, http.MethodPut, "/api/admin/v1/feature-flags/"+flags.CatalogSearchV2, map[string]any{"enabled": true, "reason": "UC-SRCH-004"}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upd, "enable search v2")
	defer func() {
		st, off := api(t, http.MethodPut, "/api/admin/v1/feature-flags/"+flags.CatalogSearchV2, map[string]any{"enabled": false, "reason": "UC-SRCH-004 cleanup"}, with(adminHdr, "Idempotency-Key", idemKey()))
		wantStatus(t, st, 200, off, "disable search v2")
	}()
	// search_v2：未传 sort → 取最新 limit 条后按本地化名称升序、单页无游标（语义沿用 M1-11 示范 UC）
	v2Handles, v2Next := listPage(t, "/api/v1/catalog/search?"+searchQuery("q", kw, "limit", "3"), nil)
	wantSeq(t, v2Handles, h("Bravo", "Charlie", "Delta"), "search_v2 newest page sorted by name")
	if v2Next != "" {
		t.Fatalf("search_v2 must return a single page, got cursor %q", v2Next)
	}
	v2All, v2NextAll := listPage(t, "/api/v1/catalog/search?"+searchQuery("q", kw, "limit", "20"), nil)
	wantSeq(t, v2All, h("Alfa", "Bravo", "Charlie", "Delta", "Echo"), "search_v2 all sorted by name")
	if v2NextAll != "" {
		t.Fatalf("search_v2 must return a single page, got cursor %q", v2NextAll)
	}
	got, _ = collectPages(t, "/api/v1/catalog/search?"+searchQuery("q", kw, "sort", "price_desc"), 2, nil)
	wantSeq(t, got, h("Alfa", "Bravo", "Charlie", "Delta", "Echo"), "explicit sort overrides search_v2")

	// 非法 sort
	wantBad(t, base+"&"+searchQuery("sort", "bogus"), apperr.CodeValidationFailed)
	wantBad(t, base+"&"+searchQuery("sort", "relevance"), apperr.CodeValidationFailed)
	wantBad(t, "/api/v1/catalog/search?"+searchQuery("q", kw, "sort", "bogus"), apperr.CodeValidationFailed)
}

// ---------- UC-SRCH-005 ----------

// UC-SRCH-005：仅 published 商品可被检索；全部查询按 tenant_id 隔离（关键词、价格、属性、排序均不跨租户）。
func TestCatalogSearchPublishedOnlyAndTenantIsolation(t *testing.T) {
	adminHdr := adminAuth(t)
	sfx := uniq()
	kw := "pub" + sfx
	material := "material_" + sfx
	attrID := ensureSearchAttribute(t, adminHdr, material, "select", "cotton", "wool")
	coll := createSearchCategory(t, adminHdr, "srch-pub-"+sfx)
	publishedID, published := createSearchProduct(t, adminHdr, "srch-pub-on-"+sfx, searchSpec{enName: "Published " + kw, zhName: "已上架", skus: []searchSKU{{price: 1000, color: "Black", size: "M"}},
		attrs: map[string]string{material: "cotton"}, attrIDs: map[string]string{material: attrID}, categoryIDs: []string{coll}, publish: true})
	_, draft := createSearchProduct(t, adminHdr, "srch-pub-draft-"+sfx, searchSpec{enName: "Draft " + kw, zhName: "草稿", skus: []searchSKU{{price: 1000, color: "Black", size: "M"}},
		attrs: map[string]string{material: "cotton"}, attrIDs: map[string]string{material: attrID}, categoryIDs: []string{coll}, publish: false})
	base := "/api/v1/catalog/products?" + searchQuery("collection", "srch-pub-"+sfx)
	for label, path := range map[string]string{
		"list":   base + "&" + searchQuery("min_price", "0", "attributes", material+":cotton", "sort", "price_asc"),
		"search": "/api/v1/catalog/search?" + searchQuery("q", kw, "min_price", "0", "attributes", material+":cotton"),
	} {
		wantSet(t, mustList(t, path), []string{published}, label)
	}
	// 草稿即使关键词/属性/价格均匹配也不可见
	wantSet(t, mustList(t, "/api/v1/catalog/search?"+searchQuery("q", "Draft "+kw, "min_price", "0", "attributes", material+":cotton")), []string{}, "draft hidden")
	wantSet(t, mustList(t, base+"&"+searchQuery("sort", "price_asc", "attributes", material+":cotton")), []string{published}, "draft hidden in list")
	// 下架后不再可见
	st, unp := api(t, http.MethodPost, "/api/admin/v1/products/"+publishedID+"/unpublish", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, unp, "unpublish")
	wantSet(t, mustList(t, base), []string{}, "unpublished product hidden")
	st, rep := api(t, http.MethodPost, "/api/admin/v1/products/"+publishedID+"/publish", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, rep, "republish")
	wantSet(t, mustList(t, base), []string{published}, "republished product visible")
	if draft == "" {
		t.Fatalf("draft handle missing")
	}

	// 租户隔离：租户 B 的同关键词、同价格、同属性值商品不出现在默认租户结果中，反向亦然
	tenantB := ids.New()
	ctxB := tenant.WithTenant(context.Background(), tenantB)
	handleB := "srch-tenant-b-" + sfx
	prodB, err := env.srv.Catalog.CreateProduct(ctxB, catalogapp.CreateProductInput{
		Handle:       handleB,
		Translations: []catalogapp.TranslationInput{{Locale: "en", Name: "Tenant B " + kw, Description: "belongs to tenant B"}},
		Options:      []catalogapp.OptionInput{{Name: "Color", Type: "select", Values: []catalogapp.OptionValueInput{{Value: "Black"}, {Value: "White"}}}},
		SKUs: []catalogapp.SKUInput{{
			SKUCode: "TB-" + strings.ToUpper(sfx), PriceMinor: 1000, Currency: "USD", InitialOnHand: int64Ptr(5),
			OptionValues: []domain.OptionInput{{OptionName: "Color", Value: "Black"}},
		}},
	})
	if err != nil {
		t.Fatalf("create tenant B product: %v", err)
	}
	if _, err := env.srv.Catalog.PublishProduct(ctxB, prodB.ID); err != nil {
		t.Fatalf("publish tenant B product: %v", err)
	}
	for _, path := range []string{
		"/api/v1/catalog/search?q=" + kw,
		"/api/v1/catalog/products?query=" + kw,
		"/api/v1/catalog/products?" + searchQuery("min_price", "1000", "max_price", "1000", "sort", "price_asc", "limit", "100"),
		"/api/v1/catalog/search?" + searchQuery("q", "Tenant B"),
	} {
		for _, hdl := range mustList(t, path) {
			if hdl == handleB {
				t.Fatalf("tenant B product leaked into default tenant results: %s", path)
			}
		}
	}
	// 默认租户的商品不会出现在租户 B 的检索结果（经应用层 SearchPort 查询）
	for _, query := range []catalogapp.PublicProductQuery{
		{Keyword: kw, Limit: 50, Sort: "newest"},
		{Keyword: kw, Limit: 50, Sort: "relevance"},
		{Limit: 50, MinPrice: int64Ptr(1000), MaxPrice: int64Ptr(1000), Sort: "price_asc"},
		{Keyword: kw, Limit: 50, Attributes: []string{"color:Black"}, Sort: "name_asc"},
	} {
		products, _, err := env.srv.Catalog.SearchPublicProductsFiltered(ctxB, query)
		if query.Keyword == "" {
			products, _, err = env.srv.Catalog.ListPublicProductsFiltered(ctxB, query)
		}
		if err != nil {
			t.Fatalf("tenant B search %+v: %v", query, err)
		}
		for _, p := range products {
			if p.Handle != handleB {
				t.Fatalf("default tenant product %s leaked into tenant B search", p.Handle)
			}
		}
		if query.Keyword == kw {
			if len(products) != 1 || products[0].Handle != handleB {
				t.Fatalf("tenant B must see its own product for %+v, got %d", query, len(products))
			}
		}
	}
	// 默认租户检索同样不含租户 B 商品
	for _, query := range []catalogapp.PublicProductQuery{
		{Keyword: kw, Limit: 50, Sort: "newest"},
		{Keyword: kw, Limit: 50, MinPrice: int64Ptr(1000), MaxPrice: int64Ptr(1000), Sort: "price_desc"},
		{Keyword: kw, Limit: 50, Attributes: []string{"color:Black"}, Sort: "name_asc"},
	} {
		products, _, err := env.srv.Catalog.ListPublicProductsFiltered(tenant.WithTenant(context.Background(), tid()), query)
		if err != nil {
			t.Fatalf("default tenant search %+v: %v", query, err)
		}
		for _, p := range products {
			if p.Handle == handleB {
				t.Fatalf("tenant B product leaked via app query %+v", query)
			}
		}
	}
}

// ---------- UC-SRCH-006 ----------

// UC-SRCH-006：畸形 attributes、非法 sort、负价格、min>max、非法游标均返回 400，且不改变任何状态。
func TestCatalogSearchRejectsInvalidParams(t *testing.T) {
	adminHdr := adminAuth(t)
	sfx := uniq()
	kw := "bad" + sfx
	weight := "weight_" + sfx
	ensureSearchAttribute(t, adminHdr, weight, "number")
	_, _ = createSearchProduct(t, adminHdr, "srch-bad-"+sfx, searchSpec{enName: "Valid " + kw, zhName: "合法商品", skus: []searchSKU{{price: 1000, color: "Black", size: "M"}}, publish: true})
	for _, b := range []struct {
		attr, code string
	}{
		{"color", apperr.CodeValidationFailed},
		{"color:", apperr.CodeValidationFailed},
		{":red", apperr.CodeValidationFailed},
		{weight + ":..", apperr.CodeValidationFailed},
		{weight + ":abc..def", apperr.CodeValidationFailed},
		{weight + ":500..100", apperr.CodeValidationFailed},
		{weight + ":1..2..3", apperr.CodeValidationFailed},
	} {
		for _, path := range []string{
			"/api/v1/catalog/products?" + searchQuery("attributes", b.attr),
			"/api/v1/catalog/search?" + searchQuery("q", kw, "attributes", b.attr),
		} {
			wantBad(t, path, b.code)
		}
	}
	// 重复区间 / 区间与精确值混用（同一 key 两次出现）
	for _, attrs := range [][]string{{weight + ":1..2", weight + ":3..4"}, {weight + ":1..2", weight + ":5"}} {
		v := url.Values{}
		for _, a := range attrs {
			v.Add("attributes", a)
		}
		wantBad(t, "/api/v1/catalog/products?"+v.Encode(), apperr.CodeValidationFailed)
	}
	// 搜索接口 q 必填
	wantBad(t, "/api/v1/catalog/search", apperr.CodeRequiredField)
	wantBad(t, "/api/v1/catalog/search?q=%20", apperr.CodeRequiredField)
	// 超过 50 个过滤条件
	v := url.Values{}
	for i := 0; i < 51; i++ {
		v.Add("attributes", "color:Black")
	}
	wantBad(t, "/api/v1/catalog/products?"+v.Encode(), apperr.CodeValidationFailed)
	// 非法参数不影响正常查询
	wantSet(t, mustList(t, "/api/v1/catalog/search?q="+kw), []string{"srch-bad-" + sfx}, "valid query after invalid ones")
}

// ---------- UC-SRCH-007 ----------

// UC-SRCH-007（RFC-2027-011）：listProducts 新增可选 `handle` 别名精确过滤。
// 精确命中 1 条；未知/草稿 handle 返回空（items: [] 且 next_cursor 为空）；与 collection/min_price/query 等条件 AND；
// 非法 handle 返回 400 VALIDATION_FAILED；searchProducts 不读取 handle（非目标，保持原行为）。
func TestCatalogListProductsHandleFilter(t *testing.T) {
	adminHdr := adminAuth(t)
	sfx := uniq()
	kw := "handle" + sfx
	collHandle := "srch-handle-" + sfx
	otherHandle := "srch-handle-other-" + sfx
	coll := createSearchCategory(t, adminHdr, collHandle)
	other := createSearchCategory(t, adminHdr, otherHandle)
	hitHandle := "srch-handle-hit-" + sfx
	hitID, _ := createSearchProduct(t, adminHdr, hitHandle, searchSpec{
		enName: "Handle Hit " + kw, zhName: "命中别名",
		skus: []searchSKU{{price: 1500, color: "Black", size: "M"}}, categoryIDs: []string{coll}, publish: true,
	})
	// 同分类、同关键词、同价格的其他已上架商品：用于验证 handle 过滤不会放宽为模糊匹配
	peerHandle := "srch-handle-peer-" + sfx
	_, _ = createSearchProduct(t, adminHdr, peerHandle, searchSpec{
		enName: "Handle Peer " + kw, zhName: "同分类其他商品",
		skus: []searchSKU{{price: 1500, color: "Black", size: "M"}}, categoryIDs: []string{coll}, publish: true,
	})
	// 另一分类的已上架商品：用于验证与 collection 的 AND 组合
	otherCollHandle := "srch-handle-othercoll-" + sfx
	_, _ = createSearchProduct(t, adminHdr, otherCollHandle, searchSpec{
		enName: "Handle OtherColl " + kw, zhName: "其他分类商品",
		skus: []searchSKU{{price: 1500, color: "Black", size: "M"}}, categoryIDs: []string{other}, publish: true,
	})
	// 草稿（未发布）商品：即使 handle 精确匹配也不可返回
	draft := "srch-handle-draft-" + sfx
	_, _ = createSearchProduct(t, adminHdr, draft, searchSpec{
		enName: "Handle Draft " + kw, zhName: "草稿别名",
		skus: []searchSKU{{price: 1500, color: "Black", size: "M"}}, categoryIDs: []string{coll}, publish: false,
	})
	base := "/api/v1/catalog/products?"

	// 1) 按 handle 精确命中 1 条（limit=1 即可），next_cursor 为空；返回的 id 为该商品 UUID
	stHit, hitBody := api(t, http.MethodGet, base+searchQuery("handle", hitHandle, "limit", "1"), nil, nil)
	wantStatus(t, stHit, 200, hitBody, "handle exact hit")
	hitItems := list(hitBody["items"])
	if len(hitItems) != 1 || s(m(hitItems[0])["handle"]) != hitHandle || s(m(hitItems[0])["id"]) != hitID {
		t.Fatalf("handle exact hit: expected single item %s (%s), got %v", hitHandle, hitID, hitBody["items"])
	}
	if nc := s(hitBody["next_cursor"]); nc != "" {
		t.Fatalf("handle hit: expected empty next_cursor, got %q", nc)
	}
	if hitID == "" {
		t.Fatalf("hit product id missing")
	}
	// 不带 limit 也只返回该 1 条（同分类/同关键词/同价格的其他商品不混入）
	wantSeq(t, mustList(t, base+searchQuery("handle", hitHandle)), []string{hitHandle}, "handle only")

	// 2) 未知 handle：200 空列表（items: [] 而非 null，next_cursor 为空）
	unknownPath := base + searchQuery("handle", "srch-handle-none-"+sfx)
	st, body := api(t, http.MethodGet, unknownPath, nil, nil)
	wantStatus(t, st, 200, body, "unknown handle")
	if items, ok := body["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("unknown handle: expected items: [], got %#v", body["items"])
	}
	if nc := s(body["next_cursor"]); nc != "" {
		t.Fatalf("unknown handle: expected empty next_cursor, got %q", nc)
	}

	// 3) 草稿/未发布 handle 不返回（不泄露存在性）
	if got, _ := listPage(t, base+searchQuery("handle", draft), nil); len(got) != 0 {
		t.Fatalf("draft handle must not be listed, got %v", got)
	}

	// 4) 与 collection / min_price / max_price / query 等条件 AND 组合
	wantSeq(t, mustList(t, base+searchQuery("handle", hitHandle, "collection", collHandle)), []string{hitHandle}, "handle AND collection hit")
	wantSeq(t, mustList(t, base+searchQuery("handle", hitHandle, "collection", otherHandle)), []string{}, "handle AND wrong collection")
	wantSeq(t, mustList(t, base+searchQuery("handle", otherCollHandle, "collection", otherHandle)), []string{otherCollHandle}, "other handle AND own collection")
	wantSeq(t, mustList(t, base+searchQuery("handle", hitHandle, "min_price", "1500", "max_price", "1500")), []string{hitHandle}, "handle AND exact price")
	wantSeq(t, mustList(t, base+searchQuery("handle", hitHandle, "min_price", "1501")), []string{}, "handle AND min_price excludes")
	wantSeq(t, mustList(t, base+searchQuery("handle", hitHandle, "query", "Hit "+kw)), []string{hitHandle}, "handle AND query hit")
	wantSeq(t, mustList(t, base+searchQuery("handle", hitHandle, "query", "Peer "+kw)), []string{}, "handle AND query mismatch")
	// 排序/游标参数与 handle 可共存
	wantSeq(t, mustList(t, base+searchQuery("handle", hitHandle, "sort", "price_asc", "limit", "20")), []string{hitHandle}, "handle AND sort")
	// 另一 handle 精确命中自身，不命中同分类同价商品
	wantSeq(t, mustList(t, base+searchQuery("handle", peerHandle)), []string{peerHandle}, "peer handle hit")

	// 5) 非法 handle 返回 400 VALIDATION_FAILED（含大小写/下划线/超长/首尾空格）
	tooLong := strings.Repeat("ab-", 40) + "a" // 121 字符 > 120
	for _, bad := range []string{"Bad_Handle", "Classic-Tee", " classic-tee", "classic-tee ", "classic--tee", tooLong} {
		wantBad(t, base+searchQuery("handle", bad), apperr.CodeValidationFailed)
	}

	// 6) searchProducts 不读取 handle（RFC-2027-011 非目标）：带 handle 仍按关键词返回全部命中
	wantSet(t, mustList(t, "/api/v1/catalog/search?"+searchQuery("q", kw, "handle", hitHandle)), []string{hitHandle, peerHandle, otherCollHandle}, "search ignores handle")
}
