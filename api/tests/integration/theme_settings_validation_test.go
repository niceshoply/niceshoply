//go:build integration

// spec: UC-THEME-022
package integration

// theme_settings_validation_test.go：主题发布（ParseBundle）与设置更新入口（preview/activate/rollback）对
// settings_data 的深度校验集成测试（UC-THEME-022）。
// 覆盖：发布含合法/非法 settings_data 或畸形 settings_schema 的主题包；设置更新提交非法值返回 400 且 DB 中
// settings_data 不变；提交合法值返回 200 并持久化；rollback 覆盖按 previous 版本 schema 校验；默认主题与 starter 样例可发布。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// integrationSettingsSchema 集成测试用全字段类型 schema（image 默认值 logo.svg 依赖包内 assets/logo.svg）。
const integrationSettingsSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "brand_name": {"type": "text", "default": "Demo", "maxLength": 20},
    "show_banner": {"type": "boolean", "default": true},
    "columns": {"type": "number", "default": 3, "min": 1, "max": 6},
    "overlay": {"type": "range", "default": 30, "min": 0, "max": 80, "step": 5},
    "layout": {"type": "select", "default": "grid", "options": [{"value": "grid", "label": "Grid"}, {"value": "list", "label": "List"}]},
    "accent": {"type": "color", "default": "#2563eb"},
    "logo": {"type": "image", "default": "logo.svg"},
    "cta": {"type": "url", "default": "/products"},
    "notice": {"type": "richtext", "default": "Hello [shop](/products)"}
  }
}`

// integrationV2SettingsSchema v2 版本 schema（用于验证 rollback 覆盖按 previous 版本 schema 校验与嵌套路径图片语义）。
const integrationV2SettingsSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "headline": {"type": "text", "maxLength": 30},
    "flag": {"type": "boolean"},
    "hero": {"type": "image", "default": ""}
  }
}`

// defaultThemeSettingsSchema / defaultThemeSettingsData 复制自 niceshoply/storefront/themes/default/config/（集成容器仅挂载 api/）。
const defaultThemeSettingsSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "announcement_text": {"type": "text", "default": "", "labelKey": "schema.announcement_text.label", "info": "Shown in the top announcement bar; plain text only."},
    "announcement_link": {"type": "url", "default": "", "labelKey": "schema.announcement_link.label"},
    "header_logo": {"type": "url", "default": "/theme-assets/logo.svg", "labelKey": "schema.header_logo.label", "info": "Header logo served from the theme assets route."},
    "header_show_search": {"type": "boolean", "default": true, "labelKey": "schema.header_show_search.label"},
    "header_show_cart": {"type": "boolean", "default": true, "labelKey": "schema.header_show_cart.label"},
    "header_sticky": {"type": "boolean", "default": true, "labelKey": "schema.header_sticky.label"},
    "footer_text": {"type": "textarea", "default": "NiceShoply — modular commerce core.", "labelKey": "schema.footer_text.label"},
    "footer_show_payment_icons": {"type": "boolean", "default": false, "labelKey": "schema.footer_show_payment_icons.label"}
  }
}`

const defaultThemeSettingsData = `{
  "announcement_text": "",
  "announcement_link": "",
  "header_logo": "/theme-assets/logo.svg",
  "header_show_search": true,
  "header_show_cart": true,
  "header_sticky": true,
  "footer_text": "NiceShoply — 模块化电商内核默认主题。",
  "footer_show_payment_icons": false
}`

// starterThemeSettingsSchema / starterThemeSettingsData 来自 tests/parity/fixtures/theme/starter-theme/theme/config/（与 theme-kit 真实产物夹具同源）。
const starterThemeSettingsSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "brand_name": {"type": "text", "default": "NiceShoply Demo Store", "maxLength": 100, "labelKey": "schema.brand_name.label", "info": "Shown in the header when no logo image is set."},
    "logo": {"type": "image", "default": "assets/logo.svg", "labelKey": "schema.logo.label"},
    "accent_color": {"type": "color", "default": "#2563eb", "labelKey": "schema.accent_color.label"},
    "show_announcement": {"type": "boolean", "default": true, "labelKey": "schema.show_announcement.label"},
    "announcement_text": {"type": "text", "default": "Free shipping on orders over $50", "maxLength": 200, "labelKey": "schema.announcement_text.label"},
    "footer_text": {"type": "textarea", "default": "Demo store powered by NiceShoply. All data is mock data for preview.", "maxLength": 2000, "labelKey": "schema.footer_text.label"},
    "social_url": {"type": "url", "default": "", "labelKey": "schema.social_url.label"}
  }
}`

const starterThemeSettingsData = `{
  "brand_name": "NiceShoply Demo Store",
  "logo": "assets/logo.svg",
  "accent_color": "#2563eb",
  "show_announcement": true,
  "announcement_text": "Free shipping on orders over $50",
  "footer_text": "Demo store powered by NiceShoply. All data is mock data for preview.",
  "social_url": "https://example.com/niceshoply"
}`

// defaultThemeSettingsLocale / starterThemeSettingsLocale 分别为对应的默认语言文件（labelKey 存在性校验依赖）：
// default 为嵌套对象形态（复制自 niceshoply/storefront/themes/default/locales/en.default.json），
// starter 为点号 key 形态（复制自 tests/parity/fixtures/theme/starter-theme/theme/locales/en.default.json）。
const defaultThemeSettingsLocale = `{
  "schema": {
    "announcement_text": {
      "label": "Announcement text",
      "info": "Shown in the top announcement bar; plain text only."
    },
    "announcement_link": { "label": "Announcement link" },
    "header_logo": {
      "label": "Header logo",
      "info": "Header logo image path (for example /theme-assets/logo.svg)."
    },
    "header_show_search": { "label": "Show search in header" },
    "header_show_cart": { "label": "Show cart entry in header" },
    "header_sticky": { "label": "Sticky header" },
    "footer_text": { "label": "Footer text" },
    "footer_show_payment_icons": { "label": "Show payment icons" }
  },
  "component": {
    "product": {
      "add_to_cart": "Add to cart",
      "sold_out": "Sold out",
      "buy_now": "Buy now"
    },
    "cart": {
      "checkout": "Checkout",
      "empty": "Your cart is empty."
    },
    "order": {
      "lookup": "Lookup order",
      "number": "Order number",
      "email": "Email"
    }
  }
}`

const starterThemeSettingsLocale = `{
  "schema": {
    "brand_name.label": "Brand name",
    "logo.label": "Logo image",
    "accent_color.label": "Accent color",
    "show_announcement.label": "Show announcement bar",
    "announcement_text.label": "Announcement text",
    "footer_text.label": "Footer text",
    "social_url.label": "Social profile URL"
  },
  "component": {
    "product.add_to_cart": "Add to cart",
    "product.sold_out": "Sold out",
    "product.quantity": "Quantity",
    "product.sku": "SKU",
    "product.attributes": "Attributes",
    "product.description": "Description",
    "product.share": "Share",
    "product.copy_link": "Copy link",
    "product.recommendations": "You may also like",
    "cart.checkout": "Checkout",
    "cart.empty": "Your cart is empty",
    "cart.subtotal": "Subtotal",
    "cart.shipping": "Shipping",
    "cart.total": "Total",
    "cart.note": "Order note",
    "cart.coupon": "Coupon code",
    "search.placeholder": "Search products",
    "search.submit": "Search",
    "search.results": "Search results",
    "newsletter.email": "Email address",
    "order.lookup.number": "Order number",
    "order.lookup.email": "Email",
    "order.lookup.submit": "Look up order",
    "order.status": "Order status",
    "footer.payment": "We accept",
    "nav.home": "Home",
    "nav.cart": "Cart",
    "nav.search": "Search"
  }
}`

// themeSettingsTestFiles 基于 themeTestFiles 覆盖 settings_schema / settings_data；data 为空串表示不提供 settings_data.json。
func themeSettingsTestFiles(key, version, schema, data, logo string) map[string][]byte {
	files := themeTestFiles(key, version, logo)
	if schema != "" {
		files["config/settings_schema.json"] = []byte(schema)
	}
	if data == "" {
		delete(files, "config/settings_data.json")
	} else {
		files["config/settings_data.json"] = []byte(data)
	}
	return files
}

// themeHasDetail 判断错误响应 details 中存在指定 field 且 reason 含指定片段的条目。
func themeHasDetail(body map[string]any, field, reasonSub string) bool {
	for _, d := range list(body["details"]) {
		dm := m(d)
		if s(dm["field"]) == field && strings.Contains(s(dm["reason"]), reasonSub) {
			return true
		}
	}
	return false
}

// themePointerSettingsDB 读取指定槽位在 DB 中持久化的 settings_data（JSONB -> map）。
func themePointerSettingsDB(t *testing.T, tenantID, slot string) map[string]any {
	t.Helper()
	var raw string
	if err := env.db.Pool.QueryRow(context.Background(),
		`SELECT settings_data::text FROM theme.theme_pointers WHERE tenant_id = $1::uuid AND slot = $2`,
		tenantID, slot).Scan(&raw); err != nil {
		t.Fatalf("query theme pointer %s settings_data: %v", slot, err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode theme pointer %s settings_data: %v (%s)", slot, err, raw)
	}
	return out
}

// spec: UC-THEME-022
func TestThemePublishSettingsValidation(t *testing.T) {
	ts, tenantID, hdr := themeTenant(t)
	base := "com.example.w43pub-" + suffix8()

	// 1) 含合法 settings_data（覆盖 9 种字段类型；image 为 "logo.svg" → 命中包内 assets/logo.svg）的主题包发布 201。
	validKey := base + "ok"
	validData := `{"brand_name":"Demo","show_banner":true,"columns":4,"overlay":35,"layout":"list","accent":"#112233","logo":"logo.svg","cta":"https://example.com/x","notice":"**Hi** [shop](/products)"}`
	pub := themePublish(t, ts, hdr, themeArtifact(t, themeSettingsTestFiles(validKey, "1.0.0", integrationSettingsSchema, validData, themeLogoV1)))
	if s(pub["theme_key"]) != validKey || s(pub["version"]) != "1.0.0" || s(pub["checksum"]) == "" {
		t.Fatalf("unexpected publish response: %v", pub)
	}

	// 2) 普通 ZIP、不提供 settings_data.json → 201（schema default 仍须合法且 image default 存在）。
	if pub2 := themePublish(t, ts, hdr, themeOrdinary(t, themeSettingsTestFiles(base+"nodata", "1.0.0", integrationSettingsSchema, "", themeLogoV1), "")); s(pub2["theme_key"]) != base+"nodata" {
		t.Fatalf("unexpected publish response without settings_data: %v", pub2)
	}

	// 3) image 值为 "assets/logo.svg"（含 "/" 视为主题相对路径）、空串、合法 URL 列表均通过。
	assetPathData := `{"logo":"assets/logo.svg","cta":"mailto:hi@example.com","notice":"plain text","overlay":80}`
	if pub3 := themePublish(t, ts, hdr, themeArtifact(t, themeSettingsTestFiles(base+"assetpath", "1.0.0", integrationSettingsSchema, assetPathData, themeLogoV1))); s(pub3["theme_key"]) != base+"assetpath" {
		t.Fatalf("unexpected publish response with asset path: %v", pub3)
	}
	emptyImageData := `{"logo":"","brand_name":"","cta":"tel:+123-456"}`
	if pub4 := themePublish(t, ts, hdr, themeArtifact(t, themeSettingsTestFiles(base+"emptyimg", "1.0.0", integrationSettingsSchema, emptyImageData, themeLogoV1))); s(pub4["theme_key"]) != base+"emptyimg" {
		t.Fatalf("unexpected publish response with empty image: %v", pub4)
	}

	// 4) storefront 默认主题样例与 starter 主题样例（parity fixture）settings_schema/settings_data/locales 可发布
	//    （labelKey 均存在于各自 en.default.json；嵌套对象与点号 key 两种 locale 形态）。
	defaultSample := themeSettingsTestFiles(base+"default", "1.0.0", defaultThemeSettingsSchema, defaultThemeSettingsData, themeLogoV1)
	defaultSample["locales/en.default.json"] = []byte(defaultThemeSettingsLocale)
	if pub5 := themePublish(t, ts, hdr, themeArtifact(t, defaultSample)); s(pub5["theme_key"]) != base+"default" {
		t.Fatalf("unexpected publish response for default theme sample: %v", pub5)
	}
	starterSample := themeSettingsTestFiles(base+"starter", "1.0.0", starterThemeSettingsSchema, starterThemeSettingsData, themeLogoV1)
	starterSample["locales/en.default.json"] = []byte(starterThemeSettingsLocale)
	if pub6 := themePublish(t, ts, hdr, themeArtifact(t, starterSample)); s(pub6["theme_key"]) != base+"starter" {
		t.Fatalf("unexpected publish response for starter theme sample: %v", pub6)
	}

	// 5) 非法 settings_data / 非法 settings_schema → 400 VALIDATION_FAILED（details 指出字段），不产生主题/版本行。
	invalidCases := []struct {
		name       string
		key        string
		schema     string
		data       string
		wantField  string
		wantReason string
	}{
		{
			"boolean given string", base + "badbool", integrationSettingsSchema, `{"show_banner":"yes"}`,
			"config/settings_data.json.show_banner", "expected boolean",
		},
		{
			"unknown settings key", base + "badunknown", integrationSettingsSchema, `{"mystery":1}`,
			"config/settings_data.json.mystery", `unknown settings key "mystery"`,
		},
		{
			"image asset missing", base + "badimg", integrationSettingsSchema, `{"logo":"missing.svg"}`,
			"config/settings_data.json.logo", `image "missing.svg" not found in package assets`,
		},
		{
			"image path traversal", base + "badtraversal", integrationSettingsSchema, `{"logo":"assets/../logo.svg"}`,
			"config/settings_data.json.logo", "not found in package assets",
		},
		{
			"color not hex", base + "badcolor", integrationSettingsSchema, `{"accent":"red"}`,
			"config/settings_data.json.accent", "expected #RRGGBB color",
		},
		{
			"range not aligned step", base + "badstep", integrationSettingsSchema, `{"overlay":33}`,
			"config/settings_data.json.overlay", "not aligned to step 5",
		},
		{
			"select not in options", base + "badselect", integrationSettingsSchema, `{"layout":"table"}`,
			"config/settings_data.json.layout", "not in options [grid, list]",
		},
		{
			"text exceeds maxLength", base + "badtext", integrationSettingsSchema, `{"brand_name":"123456789012345678901"}`,
			"config/settings_data.json.brand_name", "longer than maxLength 20",
		},
		{
			"textarea contains html", base + "badhtml", integrationSettingsSchema, `{"brand_name":"<b>x</b>"}`,
			"config/settings_data.json.brand_name", "HTML is not allowed",
		},
		{
			"richtext disallowed link", base + "badlink", integrationSettingsSchema, `{"notice":"[x](javascript:alert(1))"}`,
			"config/settings_data.json.notice", "richtext link URL",
		},
		{
			"url disallowed scheme", base + "badurl", integrationSettingsSchema, `{"cta":"javascript:alert(1)"}`,
			"config/settings_data.json.cta", "URL must be empty",
		},
		{
			"settings_data not object", base + "badobj", integrationSettingsSchema, `["not","object"]`,
			"config/settings_data.json", "must be a JSON object",
		},
		{
			"schema additionalProperties true", base + "badschema",
			`{"type":"object","additionalProperties":true,"properties":{"flag":{"type":"boolean"}}}`,
			`{"flag":"x"}`, "config/settings_schema.json.additionalProperties", "must be false",
		},
		{
			"schema unknown field type", base + "badtype",
			`{"type":"object","additionalProperties":false,"properties":{"raw":{"type":"html"}}}`,
			`{}`, "config/settings_schema.json.properties.raw.type", `unknown field type "html"`,
		},
		{
			"schema select without options", base + "badopts",
			`{"type":"object","additionalProperties":false,"properties":{"layout":{"type":"select","default":"grid"}}}`,
			`{}`, "config/settings_schema.json.properties.layout.options", "requires a non-empty options array",
		},
		{
			"schema default image missing", base + "baddefault",
			`{"type":"object","additionalProperties":false,"properties":{"hero":{"type":"image","default":"hero.jpg"}}}`,
			`{}`, "config/settings_schema.json.properties.hero.default", `image "hero.jpg" not found in package assets`,
		},
		{
			"schema default color invalid", base + "badcolor2",
			`{"type":"object","additionalProperties":false,"properties":{"accent":{"type":"color","default":"red"}}}`,
			`{}`, "config/settings_schema.json.properties.accent.default", "expected #RRGGBB color",
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			st, body, _ := themeUploadOn(t, ts, themeArtifact(t, themeSettingsTestFiles(tc.key, "1.0.0", tc.schema, tc.data, themeLogoV1)),
				with(hdr, "Idempotency-Key", idemKey()))
			wantStatus(t, st, 400, body, "publish theme with invalid settings")
			wantErrCode(t, body, "VALIDATION_FAILED")
			if !themeHasDetail(body, tc.wantField, tc.wantReason) {
				t.Fatalf("details = %v, want field %q reason contains %q", list(body["details"]), tc.wantField, tc.wantReason)
			}
			if cnt := sqlInt(t, `SELECT count(*) FROM theme.themes WHERE tenant_id = $1::uuid AND theme_key = $2`, tenantID, tc.key); cnt != 0 {
				t.Fatalf("rejected package must not create theme rows, count=%d", cnt)
			}
		})
	}
}

// spec: UC-THEME-022
func TestThemeSettingsUpdateValidation(t *testing.T) {
	ts, tenantID, hdr := themeTenant(t)
	key := "com.example.w43set-" + suffix8()
	filesV1 := themeSettingsTestFiles(key, "1.0.0", integrationSettingsSchema, `{}`, themeLogoV1)
	filesV2 := themeSettingsTestFiles(key, "1.1.0", integrationV2SettingsSchema, `{}`, themeLogoV1)
	filesV2["assets/images/hero.svg"] = []byte(themeHeroV2)
	pub1 := themePublish(t, ts, hdr, themeArtifact(t, filesV1))
	pub2 := themePublish(t, ts, hdr, themeArtifact(t, filesV2))
	themeID := s(pub1["theme_id"])
	if s(pub2["theme_id"]) != themeID {
		t.Fatalf("versions must share theme id: %s vs %s", themeID, s(pub2["theme_id"]))
	}

	// 1) preview 提交合法 settings_data（全字段类型）→ 200 并持久化到 DB。
	validPreview := map[string]any{
		"brand_name": "Hello", "show_banner": false, "columns": 4, "overlay": 35,
		"layout": "list", "accent": "#112233", "logo": "logo.svg", "cta": "https://example.com/x",
		"notice": "**Hi** [shop](/products)",
	}
	st, body := themeVersionAction(t, ts, hdr, "preview", themeID, "1.0.0", validPreview)
	wantStatus(t, st, 200, body, "preview valid settings")
	prev := themeSlot(t, body, "preview")
	if s(prev["version"]) != "1.0.0" || s(m(prev["settings_data"])["brand_name"]) != "Hello" ||
		s(m(prev["settings_data"])["layout"]) != "list" || s(m(prev["settings_data"])["logo"]) != "logo.svg" ||
		s(m(prev["settings_data"])["accent"]) != "#112233" {
		t.Fatalf("unexpected preview pointer: %v", prev)
	}
	previewDB := themePointerSettingsDB(t, tenantID, "preview")
	if s(previewDB["brand_name"]) != "Hello" || s(previewDB["layout"]) != "list" || s(previewDB["logo"]) != "logo.svg" ||
		previewDB["show_banner"] != false || n(previewDB["overlay"]) != 35 {
		t.Fatalf("preview settings_data not persisted: %v", previewDB)
	}

	// 2) preview 提交非法 settings_data → 400 VALIDATION_FAILED（details 含 settings_data.<key>），DB 中 preview 快照不变。
	invalidPreviewCases := []struct {
		name       string
		settings   map[string]any
		wantField  string
		wantReason string
	}{
		{"boolean given string", map[string]any{"show_banner": "yes"}, "settings_data.show_banner", "expected boolean"},
		{"unknown key", map[string]any{"brand_name": "ok", "mystery": true}, "settings_data.mystery", `unknown settings key "mystery"`},
		{"color not hex", map[string]any{"accent": "red"}, "settings_data.accent", "expected #RRGGBB color"},
		{"image missing asset", map[string]any{"logo": "missing.svg"}, "settings_data.logo", `image "missing.svg" not found in package assets`},
		{"image traversal", map[string]any{"logo": "assets/../logo.svg"}, "settings_data.logo", "not found in package assets"},
		{"range step", map[string]any{"overlay": 33}, "settings_data.overlay", "not aligned to step 5"},
		{"select not option", map[string]any{"layout": "table"}, "settings_data.layout", "not in options [grid, list]"},
		{"text too long", map[string]any{"brand_name": strings.Repeat("x", 21)}, "settings_data.brand_name", "longer than maxLength 20"},
		{"number below min", map[string]any{"columns": 0}, "settings_data.columns", "below min 1"},
		{"richtext html", map[string]any{"notice": "<b>x</b>"}, "settings_data.notice", "HTML is not allowed"},
		{"richtext bad link", map[string]any{"notice": "[x](//evil.com)"}, "settings_data.notice", "richtext link URL"},
		{"url javascript", map[string]any{"cta": "javascript:alert(1)"}, "settings_data.cta", "URL must be empty"},
	}
	for _, tc := range invalidPreviewCases {
		t.Run("preview "+tc.name, func(t *testing.T) {
			st, body := themeVersionAction(t, ts, hdr, "preview", themeID, "1.0.0", tc.settings)
			wantStatus(t, st, 400, body, "preview invalid settings")
			wantErrCode(t, body, "VALIDATION_FAILED")
			if !themeHasDetail(body, tc.wantField, tc.wantReason) {
				t.Fatalf("details = %v, want field %q reason contains %q", list(body["details"]), tc.wantField, tc.wantReason)
			}
			db := themePointerSettingsDB(t, tenantID, "preview")
			if s(db["brand_name"]) != "Hello" || s(db["accent"]) != "#112233" || len(db) != len(validPreview) {
				t.Fatalf("failed preview must not change preview settings_data in DB: %v", db)
			}
		})
	}

	// 3) activate 提交非法 settings_data → 400，且不创建 active 槽位。
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "1.0.0", map[string]any{"show_banner": "yes"})
	wantStatus(t, st, 400, body, "activate invalid settings before active exists")
	wantErrCode(t, body, "VALIDATION_FAILED")
	if !themeHasDetail(body, "settings_data.show_banner", "expected boolean") {
		t.Fatalf("activate details = %v", list(body["details"]))
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM theme.theme_pointers WHERE tenant_id = $1::uuid AND slot = 'active'`, tenantID); cnt != 0 {
		t.Fatalf("failed activate must not create active slot, count=%d", cnt)
	}

	// 4) activate 提交合法 settings_data → 200 并持久化 active 快照。
	validActive := map[string]any{
		"brand_name": "Active", "show_banner": true, "columns": 6, "overlay": 80, "layout": "grid",
		"accent": "#445566", "logo": "assets/logo.svg", "cta": "/products", "notice": "plain",
	}
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "1.0.0", validActive)
	wantStatus(t, st, 200, body, "activate valid settings")
	active := themeSlot(t, body, "active")
	if active == nil || s(active["version"]) != "1.0.0" || s(m(active["settings_data"])["brand_name"]) != "Active" ||
		s(m(active["settings_data"])["logo"]) != "assets/logo.svg" || n(m(active["settings_data"])["overlay"]) != 80 {
		t.Fatalf("unexpected active pointer: %v", body)
	}
	activeDB := themePointerSettingsDB(t, tenantID, "active")
	if s(activeDB["brand_name"]) != "Active" || s(activeDB["logo"]) != "assets/logo.svg" || s(activeDB["accent"]) != "#445566" ||
		activeDB["show_banner"] != true || n(activeDB["overlay"]) != 80 {
		t.Fatalf("active settings_data not persisted: %v", activeDB)
	}

	// 5) activate v2 提交非法值 → 400，active 仍为 v1 且 settings_data 不变。
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "1.1.0", map[string]any{"flag": "yes"})
	wantStatus(t, st, 400, body, "activate v2 invalid flag")
	wantErrCode(t, body, "VALIDATION_FAILED")
	if !themeHasDetail(body, "settings_data.flag", "expected boolean") {
		t.Fatalf("activate v2 details = %v", list(body["details"]))
	}
	state := themeStateOn(t, ts, hdr)
	if s(themeSlot(t, state, "active")["version"]) != "1.0.0" || themeSlot(t, state, "previous") != nil {
		t.Fatalf("failed activate v2 must not change pointers: %v", state)
	}
	if db := themePointerSettingsDB(t, tenantID, "active"); s(db["brand_name"]) != "Active" {
		t.Fatalf("failed activate v2 must not change active settings_data: %v", db)
	}

	// 6) 图片路径语义对齐 theme-kit resolveImageSetting：含 "/" 视为主题相对路径（不做 assets/ 前缀回退）。
	//    v2 追加了 assets/images/hero.svg；"images/hero.svg" 查找 <root>/images/hero.svg 不存在 → 400；
	//    "assets/images/hero.svg" 存在 → 200。
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "1.1.0", map[string]any{"hero": "images/hero.svg", "headline": "Hi", "flag": true})
	wantStatus(t, st, 400, body, "activate v2 with root-relative slash image path")
	if !themeHasDetail(body, "settings_data.hero", `image "images/hero.svg" not found in package assets`) {
		t.Fatalf("hero image details = %v", list(body["details"]))
	}
	st, body = themeVersionAction(t, ts, hdr, "activate", themeID, "1.1.0", map[string]any{"hero": "assets/images/hero.svg", "headline": "Hi", "flag": true})
	wantStatus(t, st, 200, body, "activate v2 with nested asset image")
	active = themeSlot(t, body, "active")
	prevSlot := themeSlot(t, body, "previous")
	if s(active["version"]) != "1.1.0" || s(m(active["settings_data"])["hero"]) != "assets/images/hero.svg" || s(m(active["settings_data"])["headline"]) != "Hi" {
		t.Fatalf("unexpected active v2 pointer: %v", active)
	}
	if prevSlot == nil || s(prevSlot["version"]) != "1.0.0" || s(m(prevSlot["settings_data"])["brand_name"]) != "Active" {
		t.Fatalf("previous must keep v1 settings snapshot: %v", prevSlot)
	}
	if db := themePointerSettingsDB(t, tenantID, "active"); s(db["hero"]) != "assets/images/hero.svg" || s(db["headline"]) != "Hi" || db["flag"] != true {
		t.Fatalf("v2 settings_data not persisted: %v", db)
	}

	// 7) rollback 覆盖 settings_data 按 previous 版本（v1）schema 校验：
	//    - 非法颜色 → 400；
	//    - v1 未声明的 key "flag"（虽然 active v2 schema 声明）→ 400 unknown settings key，证明校验用的是 previous 版本 schema；
	//    两种失败都不改变 active/previous 指针与 DB 快照。
	v2ActiveDB := themePointerSettingsDB(t, tenantID, "active")
	st, body = themeRollbackOn(t, ts, hdr, map[string]any{"settings_data": map[string]any{"accent": "red"}})
	wantStatus(t, st, 400, body, "rollback override invalid color")
	wantErrCode(t, body, "VALIDATION_FAILED")
	if !themeHasDetail(body, "settings_data.accent", "expected #RRGGBB color") {
		t.Fatalf("rollback invalid color details = %v", list(body["details"]))
	}
	st, body = themeRollbackOn(t, ts, hdr, map[string]any{"settings_data": map[string]any{"flag": true}})
	wantStatus(t, st, 400, body, "rollback override validated against previous version schema")
	wantErrCode(t, body, "VALIDATION_FAILED")
	if !themeHasDetail(body, "settings_data.flag", `unknown settings key "flag"`) {
		t.Fatalf("rollback schema-scoped details = %v", list(body["details"]))
	}
	state = themeStateOn(t, ts, hdr)
	if s(themeSlot(t, state, "active")["version"]) != "1.1.0" || s(themeSlot(t, state, "previous")["version"]) != "1.0.0" {
		t.Fatalf("failed rollback must not change pointers: %v", state)
	}
	afterFailed := themePointerSettingsDB(t, tenantID, "active")
	if s(afterFailed["hero"]) != s(v2ActiveDB["hero"]) || s(afterFailed["headline"]) != "Hi" || afterFailed["flag"] != true {
		t.Fatalf("failed rollback must not change active settings_data: %v", afterFailed)
	}

	// 8) rollback 带合法 settings_data 覆盖 → 200：active=v1 且使用覆盖后的设置；previous=v2 保留其快照。
	st, body = themeRollbackOn(t, ts, hdr, map[string]any{"settings_data": map[string]any{"accent": "#ff0000", "show_banner": false}})
	wantStatus(t, st, 200, body, "rollback with valid override")
	active = themeSlot(t, body, "active")
	prevSlot = themeSlot(t, body, "previous")
	if s(active["version"]) != "1.0.0" || s(m(active["settings_data"])["accent"]) != "#ff0000" || m(active["settings_data"])["show_banner"] != false {
		t.Fatalf("unexpected active after rollback override: %v", active)
	}
	if prevSlot == nil || s(prevSlot["version"]) != "1.1.0" || s(m(prevSlot["settings_data"])["hero"]) != "assets/images/hero.svg" {
		t.Fatalf("previous after rollback must be v2 with snapshot: %v", prevSlot)
	}
	if db := themePointerSettingsDB(t, tenantID, "active"); s(db["accent"]) != "#ff0000" || db["show_banner"] != false {
		t.Fatalf("rollback override not persisted: %v", db)
	}

	// 9) rollback 省略 settings_data（空 body）→ 恢复 previous 快照（v2 及其 hero 设置），不重复校验但快照保留。
	st, body = themeRollbackOn(t, ts, hdr, nil)
	wantStatus(t, st, 200, body, "rollback without override restores v2 snapshot")
	active = themeSlot(t, body, "active")
	if s(active["version"]) != "1.1.0" || s(m(active["settings_data"])["hero"]) != "assets/images/hero.svg" || s(m(active["settings_data"])["headline"]) != "Hi" {
		t.Fatalf("rollback must restore v2 settings snapshot: %v", active)
	}
	if db := themePointerSettingsDB(t, tenantID, "active"); s(db["hero"]) != "assets/images/hero.svg" || db["flag"] != true {
		t.Fatalf("restored v2 snapshot not persisted: %v", db)
	}
}
