// spec: UC-THEME-023
package domain

// labelkey_test.go：settings_schema.labelKey 在默认语言 locales/en.default.json 中的存在性校验
// （对齐 theme-kit sdk/validate.ts Rule 8 / LABELKEY_MISSING 的服务端实现，UC-THEME-023）。
// 覆盖：嵌套对象 locale（storefront 默认主题形态）与点号 key locale（theme-kit starter 形态）的展开、
// labelKey 缺失报错、无 labelKey 字段通过、schema 非法时不做 labelKey 检查，以及 ParseBundle 集成。

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// labelKeyNestedThemeSchema / labelKeyNestedThemeLocale 复制自 niceshoply/storefront/themes/default/config/settings_schema.json
// 与 locales/en.default.json：labelKey 形如 schema.<field>.label，locale 为嵌套对象（{"schema":{"announcement_text":{"label":...}}}）。
const labelKeyNestedThemeSchema = `{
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

const labelKeyNestedThemeLocale = `{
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

// labelKeyDottedThemeSchema / labelKeyDottedThemeLocale 复制自 theme-kit starter 主题（与
// tests/parity/fixtures/theme/starter-theme/theme/ 及真实产物夹具同源）：locale 为 {"schema":{"brand_name.label":...}} 点号 key 形态。
const labelKeyDottedThemeSchema = `{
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

const labelKeyDottedThemeLocale = `{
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

// labelKeySimpleSchema 两个带 labelKey 的字段（无 default / image），用于缺失、非法值与 ParseBundle 用例。
const labelKeySimpleSchema = `{"type":"object","additionalProperties":false,"properties":{
  "brand_name":{"type":"text","labelKey":"schema.brand_name.label"},
  "social_url":{"type":"url","labelKey":"schema.social_url.label"}
}}`

const labelKeySimpleNestedLocale = `{"schema":{"brand_name":{"label":"Brand name"},"social_url":{"label":"Social profile URL"}}}`
const labelKeySimpleDottedLocale = `{"schema":{"brand_name.label":"Brand name","social_url.label":"Social profile URL"}}`

func labelKeyIssues(t *testing.T, schemaRaw, localeRaw, schemaPrefix string) []Issue {
	t.Helper()
	schema, shapeIssues := ValidateSettingsSchemaShape([]byte(schemaRaw), nil)
	if len(shapeIssues) > 0 {
		t.Fatalf("schema unexpectedly invalid: %v", shapeIssues)
	}
	return ValidateSettingsLabelKeys(schema, FlattenLocaleKeys([]byte(localeRaw)), schemaPrefix)
}

// spec: UC-THEME-023
func TestFlattenLocaleKeys(t *testing.T) {
	// 嵌套对象逐层以 "." 展开（storefront 默认主题形态）；父对象自身不作为 key。
	nested := FlattenLocaleKeys([]byte(labelKeyNestedThemeLocale))
	for _, want := range []string{
		"schema.announcement_text.label",
		"schema.announcement_text.info",
		"schema.header_logo.label",
		"schema.footer_show_payment_icons.label",
		"component.cart.checkout",
		"component.cart.empty",
		"component.order.lookup",
		"component.order.number",
	} {
		if !nested[want] {
			t.Errorf("nested locale missing flattened key %q", want)
		}
	}
	for _, absent := range []string{"schema", "schema.announcement_text", "component", "component.cart"} {
		if nested[absent] {
			t.Errorf("nested locale must not yield parent object key %q", absent)
		}
	}

	// 点号 key：嵌套对象内的点号 key 与顶层点号 key 都原样保留为扁平 key（theme-kit starter 形态）。
	dotted := FlattenLocaleKeys([]byte(labelKeyDottedThemeLocale))
	for _, want := range []string{
		"schema.brand_name.label",
		"schema.logo.label",
		"schema.social_url.label",
		"component.order.lookup.number",
		"component.order.lookup.email",
		"component.nav.home",
		"component.nav.search",
	} {
		if !dotted[want] {
			t.Errorf("dotted locale missing flattened key %q", want)
		}
	}
	flatTop := FlattenLocaleKeys([]byte(`{"schema.brand_name.label":"Brand name","a.b.c":"x"}`))
	if !flatTop["schema.brand_name.label"] || !flatTop["a.b.c"] {
		t.Errorf("top-level dotted keys must be kept verbatim: %v", flatTop)
	}

	// 深层嵌套与空对象：{"a":{"b":{"c":"d"}}} → a.b.c；空对象不产生 key。
	deep := FlattenLocaleKeys([]byte(`{"a":{"b":{"c":"d"},"empty":{}}}`))
	if len(deep) != 1 || !deep["a.b.c"] {
		t.Errorf("deep flatten = %v, want only a.b.c", deep)
	}

	// 数组视为叶子值不展开；仅非空字符串且不含 HTML 的叶子计入 defaultLocale（theme-kit validateLocales 的 good 过滤）。
	filtered := FlattenLocaleKeys([]byte(`{
		"arr":{"list":["x","y"]},
		"empty":"",
		"html":"<b>x</b>",
		"comment":"<!-- c -->",
		"num":1,
		"flag":true,
		"nil":null,
		"ok":"text"
	}`))
	if len(filtered) != 1 || !filtered["ok"] {
		t.Errorf("filtered flatten = %v, want only ok", filtered)
	}

	// JSON 非法 / 根不是对象 / 空输入 → 空集合。
	for _, raw := range []string{"", "{bad", "[]", `"str"`, "null", "1"} {
		if keys := FlattenLocaleKeys([]byte(raw)); len(keys) != 0 {
			t.Errorf("FlattenLocaleKeys(%q) = %v, want empty", raw, keys)
		}
	}
}

// spec: UC-THEME-023
func TestValidateSettingsLabelKeysNestedLocale(t *testing.T) {
	// 嵌套对象 locale：storefront 默认主题样例全部 labelKey 均存在 → 无 issue。
	if issues := labelKeyIssues(t, labelKeyNestedThemeSchema, labelKeyNestedThemeLocale, ""); len(issues) != 0 {
		t.Fatalf("nested locale should satisfy all labelKeys, got %v", issues)
	}

	// 删除一个嵌套 labelKey（schema.footer_text.label → 移除 footer_text 对象）→ 精确报该字段缺失。
	var locale map[string]any
	if err := json.Unmarshal([]byte(labelKeyNestedThemeLocale), &locale); err != nil {
		t.Fatalf("unmarshal locale: %v", err)
	}
	schemaObj := locale["schema"].(map[string]any)
	delete(schemaObj, "footer_text")
	broken, err := json.Marshal(locale)
	if err != nil {
		t.Fatalf("marshal locale: %v", err)
	}
	issues := labelKeyIssues(t, labelKeyNestedThemeSchema, string(broken), "")
	if len(issues) != 1 {
		t.Fatalf("expected exactly 1 labelKey issue, got %v", issues)
	}
	if issues[0].Field != "config/settings_schema.json.properties.footer_text.labelKey" ||
		issues[0].Reason != `labelKey "schema.footer_text.label" not found in locales/en.default.json` {
		t.Fatalf("unexpected issue: %+v", issues[0])
	}

	// 空 locale：全部 8 个 labelKey 按字段 key 排序报缺失。
	issues = labelKeyIssues(t, labelKeyNestedThemeSchema, `{}`, "")
	wantKeys := []string{
		"announcement_link", "announcement_text", "footer_show_payment_icons", "footer_text",
		"header_logo", "header_show_cart", "header_show_search", "header_sticky",
	}
	if len(issues) != len(wantKeys) {
		t.Fatalf("empty locale issues = %d (%v), want %d", len(issues), issues, len(wantKeys))
	}
	for i, key := range wantKeys {
		wantField := "config/settings_schema.json.properties." + key + ".labelKey"
		if issues[i].Field != wantField || !strings.Contains(issues[i].Reason, "not found in locales/en.default.json") {
			t.Errorf("issue[%d] = %+v, want field %q", i, issues[i], wantField)
		}
	}

	// 自定义 schema 前缀（与 ValidateSettingsSchemaShape / ValidateSettingsData 的 prefix 参数一致）。
	custom := labelKeyIssues(t, labelKeyNestedThemeSchema, `{}`, "schema.json")
	if len(custom) == 0 || custom[0].Field != "schema.json.properties.announcement_link.labelKey" {
		t.Errorf("custom prefix issue = %+v", custom)
	}
}

// spec: UC-THEME-023
func TestValidateSettingsLabelKeysDottedLocale(t *testing.T) {
	// 点号 key locale（starter 形态，值为 {"schema":{"brand_name.label":...}}）：全部 labelKey 命中 → 无 issue。
	if issues := labelKeyIssues(t, labelKeyDottedThemeSchema, labelKeyDottedThemeLocale, ""); len(issues) != 0 {
		t.Fatalf("dotted locale should satisfy all labelKeys, got %v", issues)
	}

	// 移除一个点号 labelKey → 精确报缺失。
	var locale map[string]any
	if err := json.Unmarshal([]byte(labelKeyDottedThemeLocale), &locale); err != nil {
		t.Fatalf("unmarshal locale: %v", err)
	}
	schemaObj := locale["schema"].(map[string]any)
	delete(schemaObj, "social_url.label")
	broken, err := json.Marshal(locale)
	if err != nil {
		t.Fatalf("marshal locale: %v", err)
	}
	issues := labelKeyIssues(t, labelKeyDottedThemeSchema, string(broken), "")
	if len(issues) != 1 ||
		issues[0].Field != "config/settings_schema.json.properties.social_url.labelKey" ||
		issues[0].Reason != `labelKey "schema.social_url.label" not found in locales/en.default.json` {
		t.Fatalf("unexpected issues: %v", issues)
	}

	// 顶层扁平点号 key（不包在 schema 对象内）与嵌套点号 key 等价：{"schema.brand_name.label":"..."}。
	topLevelFlat := `{"schema.brand_name.label":"Brand name","schema.social_url.label":"Social profile URL"}`
	if issues := labelKeyIssues(t, labelKeySimpleSchema, topLevelFlat, ""); len(issues) != 0 {
		t.Fatalf("top-level dotted locale should satisfy labelKeys, got %v", issues)
	}
	if issues := labelKeyIssues(t, labelKeySimpleSchema, labelKeySimpleNestedLocale, ""); len(issues) != 0 {
		t.Fatalf("simple nested locale should satisfy labelKeys, got %v", issues)
	}
	if issues := labelKeyIssues(t, labelKeySimpleSchema, labelKeySimpleDottedLocale, ""); len(issues) != 0 {
		t.Fatalf("simple dotted locale should satisfy labelKeys, got %v", issues)
	}

	// 值不合法的 locale 条目不计入默认语言映射（theme-kit good 过滤：空串/含 HTML/非字符串）→ labelKey 缺失。
	badValues := `{"schema":{"brand_name.label":"","social_url.label":"<b>URL</b>"}}`
	issues = labelKeyIssues(t, labelKeySimpleSchema, badValues, "")
	if len(issues) != 2 {
		t.Fatalf("invalid locale values should yield 2 labelKey issues, got %v", issues)
	}
	if issues[0].Field != "config/settings_schema.json.properties.brand_name.labelKey" ||
		issues[1].Field != "config/settings_schema.json.properties.social_url.labelKey" {
		t.Fatalf("unexpected fields: %v", issues)
	}
	nonString := `{"schema":{"brand_name.label":1,"social_url.label":null}}`
	if issues := labelKeyIssues(t, labelKeySimpleSchema, nonString, ""); len(issues) != 2 {
		t.Fatalf("non-string locale values should yield 2 labelKey issues, got %v", issues)
	}
}

// spec: UC-THEME-023
func TestValidateSettingsLabelKeysNoLabelKeyFields(t *testing.T) {
	// 无任何 labelKey 字段的 schema：即便 locale 为空/缺失也不报 issue。
	if issues := labelKeyIssues(t, fullSettingsSchema, `{}`, ""); len(issues) != 0 {
		t.Fatalf("schema without labelKey should pass with empty locale, got %v", issues)
	}
	if issues := labelKeyIssues(t, emptySettingsSchema, `{}`, ""); len(issues) != 0 {
		t.Fatalf("empty-properties schema should pass, got %v", issues)
	}

	// 仅对声明了 labelKey 的字段检查；未声明 labelKey 的字段（plain）不参与。
	mixed := `{"type":"object","additionalProperties":false,"properties":{
		"plain":{"type":"text","default":"hi"},
		"labeled":{"type":"color","labelKey":"schema.labeled.label"},
		"other":{"type":"boolean"}
	}}`
	issues := labelKeyIssues(t, mixed, `{"unrelated":"x"}`, "")
	if len(issues) != 1 || issues[0].Field != "config/settings_schema.json.properties.labeled.labelKey" ||
		issues[0].Reason != `labelKey "schema.labeled.label" not found in locales/en.default.json` {
		t.Fatalf("mixed schema issues = %v", issues)
	}

	// locale 里存在多余 key 不影响；nil schema 返回 nil。
	if issues := labelKeyIssues(t, mixed, `{"schema":{"labeled":{"label":"Label"}},"extra":"y"}`, ""); len(issues) != 0 {
		t.Fatalf("extra locale keys should not fail, got %v", issues)
	}
	if issues := ValidateSettingsLabelKeys(nil, map[string]bool{}, ""); len(issues) != 0 {
		t.Fatalf("nil schema should return no issues, got %v", issues)
	}
}

// spec: UC-THEME-023
func TestParseBundleLabelKeyValidation(t *testing.T) {
	labelKeyBundle := func(t *testing.T, schema, locale string, omitLocale bool, extra ...zipEntry) []byte {
		t.Helper()
		entries := make([]zipEntry, 0, len(minimalThemeEntries(""))+len(extra))
		for _, e := range minimalThemeEntries("") {
			switch e.name {
			case "config/settings_schema.json":
				e.data = []byte(schema)
			case "locales/en.default.json":
				if omitLocale {
					continue
				}
				e.data = []byte(locale)
			}
			entries = append(entries, e)
		}
		entries = append(entries, extra...)
		return buildZip(t, entries)
	}
	bundleIssues := func(t *testing.T, zipBytes []byte) (bool, []Issue) {
		t.Helper()
		_, err := ParseBundle(zipBytes)
		if err == nil {
			return true, nil
		}
		var ve *ValidationError
		if !errors.As(err, &ve) {
			t.Fatalf("expected *ValidationError, got %T: %v", err, err)
		}
		return false, ve.Issues
	}
	wantIssue := func(t *testing.T, issues []Issue, field, reason string) {
		t.Helper()
		for _, is := range issues {
			if is.Field == field && strings.Contains(is.Reason, reason) {
				return
			}
		}
		t.Fatalf("issues = %v, want field %q reason contains %q", issues, field, reason)
	}
	hasLabelKeyIssue := func(issues []Issue) bool {
		for _, is := range issues {
			if strings.Contains(is.Reason, "not found in locales/en.default.json") {
				return true
			}
		}
		return false
	}

	// 1) 嵌套对象 locale（默认主题形态）与点号 key locale（starter 形态）均通过 ParseBundle。
	if ok, issues := bundleIssues(t, labelKeyBundle(t, labelKeySimpleSchema, labelKeySimpleNestedLocale, false)); !ok {
		t.Fatalf("bundle with nested locale rejected: %v", issues)
	}
	if ok, issues := bundleIssues(t, labelKeyBundle(t, labelKeySimpleSchema, labelKeySimpleDottedLocale, false)); !ok {
		t.Fatalf("bundle with dotted locale rejected: %v", issues)
	}
	// 真实默认主题与 starter 样例的 schema + locale 组合通过（starter 的 logo 默认值需要包内 assets/logo.svg）。
	if ok, issues := bundleIssues(t, labelKeyBundle(t, labelKeyNestedThemeSchema, labelKeyNestedThemeLocale, false)); !ok {
		t.Fatalf("default theme schema+locale bundle rejected: %v", issues)
	}
	logoAsset := zipEntry{name: "assets/logo.svg", data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)}
	if ok, issues := bundleIssues(t, labelKeyBundle(t, labelKeyDottedThemeSchema, labelKeyDottedThemeLocale, false, logoAsset)); !ok {
		t.Fatalf("starter theme schema+locale bundle rejected: %v", issues)
	}

	// 2) labelKey 缺失 → 拒绝，字段 config/settings_schema.json.properties.<key>.labelKey。
	ok, issues := bundleIssues(t, labelKeyBundle(t, labelKeySimpleSchema,
		`{"schema":{"brand_name":{"label":"Brand name"}}}`, false))
	if ok {
		t.Fatalf("bundle with missing labelKey must be rejected")
	}
	wantIssue(t, issues, "config/settings_schema.json.properties.social_url.labelKey",
		`labelKey "schema.social_url.label" not found in locales/en.default.json`)

	// 3) 默认 locale 文件缺失（保留 locales/ 目录下的其他语言文件）：同时报 locale 缺失与 labelKey 缺失（对齐 theme-kit
	//    “rejects missing default locale and missing labelKey”：LOCALE_MISSING + LABELKEY_MISSING）。
	ok, issues = bundleIssues(t, labelKeyBundle(t, labelKeySimpleSchema, "", true,
		zipEntry{name: "locales/zh-CN.json", data: []byte(`{"hello":"你好"}`)}))
	if ok {
		t.Fatalf("bundle without default locale must be rejected")
	}
	wantIssue(t, issues, "locales/en.default.json", "default locale file is required")
	wantIssue(t, issues, "config/settings_schema.json.properties.brand_name.labelKey",
		`labelKey "schema.brand_name.label" not found in locales/en.default.json`)
	wantIssue(t, issues, "config/settings_schema.json.properties.social_url.labelKey",
		`labelKey "schema.social_url.label" not found in locales/en.default.json`)

	// 4) schema 形状非法时提前返回、不做 labelKey 检查（即使 locale 缺失/为空且字段带 labelKey）。
	badShape := `{"type":"object","additionalProperties":true,"properties":{
		"brand_name":{"type":"text","labelKey":"schema.brand_name.label"}
	}}`
	ok, issues = bundleIssues(t, labelKeyBundle(t, badShape, `{}`, false))
	if ok {
		t.Fatalf("bundle with invalid schema shape must be rejected")
	}
	wantIssue(t, issues, "config/settings_schema.json.additionalProperties", "must be false")
	if hasLabelKeyIssue(issues) {
		t.Fatalf("labelKey must not be checked when schema shape is invalid: %v", issues)
	}
	// labelKey 自身形状非法（非字符串）同样只报 schema 形状错误，不再追加 labelKey 缺失。
	badLabelKey := `{"type":"object","additionalProperties":false,"properties":{"a":{"type":"text","labelKey":1}}}`
	ok, issues = bundleIssues(t, labelKeyBundle(t, badLabelKey, `{}`, false))
	if ok {
		t.Fatalf("bundle with non-string labelKey must be rejected")
	}
	wantIssue(t, issues, "config/settings_schema.json.properties.a.labelKey", "non-empty string")
	if hasLabelKeyIssue(issues) {
		t.Fatalf("labelKey existence must not be checked when schema shape is invalid: %v", issues)
	}

	// 5) schema 不含 labelKey 字段：空/无关 locale 均通过。
	if ok, issues := bundleIssues(t, labelKeyBundle(t, emptySettingsSchema, `{}`, false)); !ok {
		t.Fatalf("schema without labelKey should pass with empty locale: %v", issues)
	}
}
