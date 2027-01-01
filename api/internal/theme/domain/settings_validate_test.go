// spec: UC-THEME-021
package domain

// settings_validate_test.go：config/settings_schema.json 形状校验与 settings_data 深度校验单测。
// 覆盖 10 种字段类型、URL/HTML/富文本链接/图片路径规则、未知 key 与 required、schema 畸形处理、
// ParseBundle 对主题包默认 settings_data 的校验，以及 storefront 默认主题与 starter 主题样例的兼容性。

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
)

// fullSettingsSchema 覆盖 10 种字段类型的合法 schema（与 niceshoply-shared/contracts/tests/fixtures/theme-settings/valid/basic.json 同构）。
const fullSettingsSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "title": {"type": "text", "default": "Welcome", "maxLength": 10},
    "bio": {"type": "textarea", "default": "", "maxLength": 20},
    "notice": {"type": "richtext", "default": "**New** [shop](/products)"},
    "flag": {"type": "boolean", "default": true},
    "count": {"type": "number", "default": 3, "min": 1, "max": 6},
    "overlay": {"type": "range", "default": 30, "min": 0, "max": 80, "step": 5},
    "layout": {"type": "select", "default": "grid", "options": [{"value": "grid", "label": "Grid"}, {"value": "list", "label": "List"}]},
    "accent": {"type": "color", "default": "#2563eb"},
    "logo": {"type": "image", "default": "assets/logo.svg"},
    "cta": {"type": "url", "default": "/products"}
  }
}`

const emptySettingsSchema = `{"type":"object","additionalProperties":false,"properties":{}}`

func testSettingsSchema(t *testing.T, raw string, hasAsset func(string) bool) *SettingsSchema {
	t.Helper()
	schema, issues := ValidateSettingsSchemaShape([]byte(raw), hasAsset)
	if len(issues) > 0 {
		t.Fatalf("schema unexpectedly invalid: %v", issues)
	}
	return schema
}

// settingValueReason 校验单 key data 并返回唯一 issue 的 reason（合法时返回空串）。
func settingValueReason(t *testing.T, schemaRaw, key string, value any, hasAsset func(string) bool) string {
	t.Helper()
	schema := testSettingsSchema(t, schemaRaw, nil)
	issues := ValidateSettingsData(schema, map[string]any{key: value}, hasAsset, "settings_data")
	if len(issues) == 0 {
		return ""
	}
	if len(issues) != 1 {
		t.Fatalf("expected exactly 1 issue for key %q, got %v", key, issues)
	}
	if issues[0].Field != "settings_data."+key {
		t.Fatalf("issue field = %q, want settings_data.%s", issues[0].Field, key)
	}
	return issues[0].Reason
}

func assetsOf(paths ...string) func(string) bool {
	set := make(map[string]bool, len(paths))
	for _, p := range paths {
		set[p] = true
	}
	return func(rel string) bool { return set[rel] }
}

// spec: UC-THEME-021
func TestValidateSettingsFieldTypes(t *testing.T) {
	hasAsset := assetsOf("assets/logo.svg", "images/hero.svg")
	valid := []struct {
		key   string
		value any
	}{
		{"title", "ok"},
		{"title", ""},
		{"bio", ""},
		{"bio", strings.Repeat("a", 20)},
		{"notice", "**New** [shop](/products) [mail](mailto:hi@example.com) [tel](tel:+123-456) [rel](/a/b)"},
		{"flag", true},
		{"flag", false},
		{"count", float64(1)},
		{"count", 1.5},
		{"count", float64(6)},
		{"overlay", float64(0)},
		{"overlay", float64(30)},
		{"overlay", float64(80)},
		{"layout", "grid"},
		{"layout", "list"},
		{"accent", "#2563eb"},
		{"accent", "#FFFFFF"},
		{"logo", ""},
		{"logo", "assets/logo.svg"},
		{"logo", "images/hero.svg"},
		{"logo", "logo.svg"}, // 不含 "/" → 在 assets/ 下查找
		{"cta", ""},
		{"cta", "/products"},
		{"cta", "https://example.com/x?y=1"},
		{"cta", "mailto:hi@example.com"},
		{"cta", "tel:+123-456"},
		{"cta", "HTTPS://EXAMPLE.COM"},
	}
	for _, tc := range valid {
		if reason := settingValueReason(t, fullSettingsSchema, tc.key, tc.value, hasAsset); reason != "" {
			t.Errorf("valid %s=%v rejected: %s", tc.key, tc.value, reason)
		}
	}

	invalid := []struct {
		name       string
		key        string
		value      any
		hasAsset   func(string) bool
		wantReason string
	}{
		{"text non-string", "title", float64(1), hasAsset, "expected string"},
		{"text too long", "title", strings.Repeat("a", 11), hasAsset, "longer than maxLength 10"},
		{"text html", "title", "<b>x</b>", hasAsset, "HTML is not allowed"},
		{"textarea too long", "bio", strings.Repeat("a", 21), hasAsset, "longer than maxLength 20"},
		{"textarea html comment", "bio", "<!-- hidden -->", hasAsset, "HTML is not allowed"},
		{"richtext link javascript", "notice", "[x](javascript:alert(1))", hasAsset, `richtext link URL "javascript:alert(1" is not allowed`},
		{"richtext link protocol-relative", "notice", "[x](//evil.com)", hasAsset, "is not allowed"},
		{"boolean string", "flag", "true", hasAsset, "expected boolean"},
		{"boolean number", "flag", float64(1), hasAsset, "expected boolean"},
		{"number string", "count", "3", hasAsset, "expected number"},
		{"number NaN", "count", math.NaN(), hasAsset, "expected number"},
		{"number Inf", "count", math.Inf(1), hasAsset, "expected number"},
		{"number below min", "count", 0.5, hasAsset, "below min 1"},
		{"number above max", "count", float64(7), hasAsset, "above max 6"},
		{"range non-integer", "overlay", 30.5, hasAsset, "expected integer"},
		{"range below min", "overlay", float64(-5), hasAsset, "below min 0"},
		{"range above max", "overlay", float64(85), hasAsset, "above max 80"},
		{"range not aligned", "overlay", float64(33), hasAsset, "not aligned to step 5"},
		{"select non-string", "layout", float64(1), hasAsset, "expected string"},
		{"select not in options", "layout", "table", hasAsset, "not in options [grid, list]"},
		{"color word", "accent", "red", hasAsset, "expected #RRGGBB color"},
		{"color short", "accent", "#fff", hasAsset, "expected #RRGGBB color"},
		{"color non-string", "accent", float64(1), hasAsset, "expected #RRGGBB color"},
		{"image non-string", "logo", float64(1), hasAsset, "expected string path"},
		{"image missing asset", "logo", "missing.svg", hasAsset, `image "missing.svg" not found in package assets`},
		{"image traversal", "logo", "../secret.png", hasAsset, `image "../secret.png" not found in package assets`},
		{"image inner traversal", "logo", "assets/../logo.svg", hasAsset, `image "assets/../logo.svg" not found in package assets`},
		{"image absolute", "logo", "/assets/logo.svg", hasAsset, `image "/assets/logo.svg" not found in package assets`},
		{"image backslash", "logo", "assets\\logo.svg", hasAsset, "not found in package assets"},
		{"image bad extension", "logo", "logo.gif", hasAsset, `image "logo.gif" not found in package assets`},
		{"image with slash relative root", "logo", "sub/pic.webp", assetsOf("assets/sub/pic.webp"), `image "sub/pic.webp" not found in package assets`},
		{"url non-string", "cta", float64(1), hasAsset, "URL must be empty, root-relative, https://, mailto: or tel:"},
		{"url javascript", "cta", "javascript:alert(1)", hasAsset, "URL must be empty"},
		{"url http", "cta", "http://example.com", hasAsset, "URL must be empty"},
		{"url protocol-relative", "cta", "//evil.com", hasAsset, "URL must be empty"},
		{"url data", "cta", "data:text/html,x", hasAsset, "URL must be empty"},
		{"url spaces", "cta", "https://example.com/a b", hasAsset, "URL must be empty"},
		{"url tel bad", "cta", "tel:abc", hasAsset, "URL must be empty"},
		{"url angle", "cta", "/x<y", hasAsset, "URL must be empty"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			reason := settingValueReason(t, fullSettingsSchema, tc.key, tc.value, tc.hasAsset)
			if reason == "" {
				t.Fatalf("expected rejection for %s=%v", tc.key, tc.value)
			}
			if !strings.Contains(reason, tc.wantReason) {
				t.Fatalf("reason = %q, want contains %q", reason, tc.wantReason)
			}
		})
	}
}

// spec: UC-THEME-021
func TestValidateSettingsTextAndRichTextRules(t *testing.T) {
	// 默认 maxLength：text 200、textarea 2000、richtext 4000（与 theme-kit checkFieldValue 一致）。
	defaultLimitSchema := `{"type":"object","additionalProperties":false,"properties":{
		"t":{"type":"text"},"ta":{"type":"textarea"},"rt":{"type":"richtext"}
	}}`
	hasAsset := assetsOf()
	for _, tc := range []struct {
		key  string
		n    int
		want string
	}{
		{"t", 200, ""},
		{"t", 201, "longer than maxLength 200"},
		{"ta", 2000, ""},
		{"ta", 2001, "longer than maxLength 2000"},
		{"rt", 4000, ""},
		{"rt", 4001, "longer than maxLength 4000"},
	} {
		reason := settingValueReason(t, defaultLimitSchema, tc.key, strings.Repeat("x", tc.n), hasAsset)
		if tc.want == "" {
			if reason != "" {
				t.Errorf("%s len %d should be valid, got %q", tc.key, tc.n, reason)
			}
		} else if !strings.Contains(reason, tc.want) {
			t.Errorf("%s len %d reason = %q, want contains %q", tc.key, tc.n, reason, tc.want)
		}
	}

	// maxLength 计数按 UTF-16 code unit（JavaScript String.length）：非 BMP 字符占 2。
	emojiSchema := `{"type":"object","additionalProperties":false,"properties":{"t":{"type":"text","maxLength":2}}}`
	if reason := settingValueReason(t, emojiSchema, "t", "😀", hasAsset); reason != "" {
		t.Errorf("emoji with UTF-16 length 2 should pass maxLength 2: %q", reason)
	}
	if reason := settingValueReason(t, emojiSchema, "t", "😀a", hasAsset); !strings.Contains(reason, "longer than maxLength 2") {
		t.Errorf("emoji+a length 3 should exceed maxLength 2: %q", reason)
	}

	// HTML 检测：标签/注释拒绝；纯文本 "a < b"/"1<2>3" 不误报。
	htmlSchema := `{"type":"object","additionalProperties":false,"properties":{"t":{"type":"text"}}}`
	for _, s := range []string{"<b>x</b>", "<a href=\"x\">", "<br/>", "<!-- comment -->", "<SCRIPT>x</SCRIPT>", "<img src=x onerror=1>"} {
		if reason := settingValueReason(t, htmlSchema, "t", s, hasAsset); !strings.Contains(reason, "HTML is not allowed") {
			t.Errorf("containsHtml expected for %q, got %q", s, reason)
		}
	}
	for _, s := range []string{"a < b", "2 < 3 > 1", "x<y", "a <b", "1<2>3"} {
		if reason := settingValueReason(t, htmlSchema, "t", s, hasAsset); reason != "" {
			t.Errorf("plain %q should not be treated as HTML: %q", s, reason)
		}
	}

	// richtext 链接 URL 白名单：允许空/站内根相对/https/mailto/tel；拒绝 javascript/data/协议相对等。
	rtSchema := `{"type":"object","additionalProperties":false,"properties":{"rt":{"type":"richtext"}}}`
	for _, s := range []string{
		"[a](/products)", "[b](https://example.com/x)", "[c](mailto:hi@example.com)", "[d](tel:+123-456)", "无链接 **粗体**",
	} {
		if reason := settingValueReason(t, rtSchema, "rt", s, hasAsset); reason != "" {
			t.Errorf("allowed richtext link %q rejected: %q", s, reason)
		}
	}
	for _, tc := range []struct{ s, want string }{
		{"[x](javascript:alert(1))", "javascript:alert(1"},
		{"[x](data:text/html,x)", "data:text/html,x"},
		{"[x](//evil.com)", "//evil.com"},
		{"[x](http://example.com)", "http://example.com"},
	} {
		reason := settingValueReason(t, rtSchema, "rt", tc.s, hasAsset)
		if !strings.Contains(reason, "richtext link URL") || !strings.Contains(reason, tc.want) || !strings.Contains(reason, "is not allowed") {
			t.Errorf("richtext link %q: reason = %q, want disallowed link %q", tc.s, reason, tc.want)
		}
	}
}

// spec: UC-THEME-021
func TestValidateSettingsImageRules(t *testing.T) {
	schemaRaw := `{"type":"object","additionalProperties":false,"properties":{"logo":{"type":"image"}}}`
	cases := []struct {
		name     string
		value    string
		hasAsset func(string) bool
		wantOK   bool
	}{
		{"empty always allowed", "", nil, true},
		{"bare filename under assets", "logo.svg", assetsOf("assets/logo.svg"), true},
		{"bare filename missing", "logo.svg", assetsOf(), false},
		{"theme relative path", "assets/logo.svg", assetsOf("assets/logo.svg"), true},
		{"nested under assets via bare name not found", "images/hero.svg", assetsOf("assets/images/hero.svg"), false},
		{"nested theme relative path", "images/hero.svg", assetsOf("images/hero.svg"), true},
		{"webp/avif/jpeg allowed", "pic.webp", assetsOf("assets/pic.webp"), true},
		{"jpeg allowed", "pic.jpeg", assetsOf("assets/pic.jpeg"), true},
		{"avif allowed", "pic.avif", assetsOf("assets/pic.avif"), true},
		{"jpg allowed", "pic.jpg", assetsOf("assets/pic.jpg"), true},
		{"png allowed", "pic.png", assetsOf("assets/pic.png"), true},
		{"gif rejected", "pic.gif", assetsOf("assets/pic.gif"), false},
		{"uppercase extension rejected", "logo.SVG", assetsOf("assets/logo.SVG"), false},
		{"traversal rejected", "../secret.png", assetsOf("../secret.png"), false},
		{"inner traversal rejected", "assets/../logo.svg", assetsOf("assets/logo.svg"), false},
		{"double slash rejected", "assets//logo.svg", assetsOf("assets//logo.svg"), false},
		{"leading slash rejected", "/assets/logo.svg", assetsOf("assets/logo.svg"), false},
		{"dot hidden not in package", "assets/.hidden.png", assetsOf(), false},
		{"dot segment rejected", "assets/./logo.svg", assetsOf("assets/./logo.svg"), false},
		{"backslash rejected", "assets\\logo.svg", assetsOf("assets/logo.svg"), false},
		{"nil hasAsset skips existence", "logo.svg", nil, true},
		{"nil hasAsset still rejects traversal", "../secret.png", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schema := testSettingsSchema(t, schemaRaw, nil)
			issues := ValidateSettingsData(schema, map[string]any{"logo": tc.value}, tc.hasAsset, "settings_data")
			if tc.wantOK && len(issues) != 0 {
				t.Fatalf("value %q should be valid, got %v", tc.value, issues)
			}
			if !tc.wantOK {
				if len(issues) != 1 || issues[0].Field != "settings_data.logo" {
					t.Fatalf("value %q should be rejected at settings_data.logo, got %v", tc.value, issues)
				}
			}
		})
	}

	// 非字符串值。
	if reason := settingValueReason(t, schemaRaw, "logo", float64(1), nil); !strings.Contains(reason, "expected string path") {
		t.Errorf("non-string image reason = %q", reason)
	}
}

// spec: UC-THEME-021
func TestValidateSettingsURLRules(t *testing.T) {
	allowed := []string{
		"", "   ", " /products ", "/", "/a/b?x=1#h", "/theme-assets/logo.svg",
		"https://example.com", "HTTPS://EXAMPLE.COM", "https://example.com/a?b=c",
		"mailto:hi@example.com", "MAILTO:hi@example.com",
		"tel:+123-456", "tel:123", " tel:1 ",
	}
	for _, v := range allowed {
		if !isAllowedURL(v) {
			t.Errorf("isAllowedURL(%q) = false, want true", v)
		}
	}
	denied := []string{
		"//evil.com", "/a b", "/x<y", "https://", "https://a b", "https://example.com/<>",
		"http://example.com", "javascript:alert(1)", "data:text/html,x", "ftp://example.com",
		"tel:abc", "mailto:", "relative/path", "<script>", "java\nscript:alert(1)",
	}
	for _, v := range denied {
		if isAllowedURL(v) {
			t.Errorf("isAllowedURL(%q) = true, want false", v)
		}
	}

	// schema default 额外受 theme-settings.schema.json pattern（协议前缀区分大小写）约束。
	urlDefaultSchema := func(d string) string {
		return `{"type":"object","additionalProperties":false,"properties":{"cta":{"type":"url","default":` + d + `}}}`
	}
	for _, d := range []string{`""`, `"/products"`, `"https://example.com"`, `"mailto:hi@example.com"`, `"tel:+123"`} {
		if _, issues := ValidateSettingsSchemaShape([]byte(urlDefaultSchema(d)), nil); len(issues) != 0 {
			t.Errorf("url default %s should be valid, got %v", d, issues)
		}
	}
	for _, d := range []string{`"javascript:alert(1)"`, `"//evil.com"`, `"HTTPS://example.com"`, `"http://example.com"`, `"tel:abc"`} {
		if _, issues := ValidateSettingsSchemaShape([]byte(urlDefaultSchema(d)), nil); len(issues) == 0 {
			t.Errorf("url default %s should be rejected", d)
		}
	}

	// data 值走 isAllowedURL（大小写不敏感），HTTPS:// 大写协议在 data 中允许、在 default 中因 schema pattern 被拒。
	hasAsset := assetsOf()
	if reason := settingValueReason(t, fullSettingsSchema, "cta", "HTTPS://EXAMPLE.COM", hasAsset); reason != "" {
		t.Errorf("data HTTPS:// should be allowed by isAllowedUrl: %q", reason)
	}
}

// spec: UC-THEME-021
func TestValidateSettingsUnknownAndRequiredKeys(t *testing.T) {
	schemaRaw := `{"type":"object","additionalProperties":false,"properties":{"title":{"type":"text"},"flag":{"type":"boolean"}}}`
	schema := testSettingsSchema(t, schemaRaw, nil)
	hasAsset := assetsOf()

	// 未提供 default 的可选字段可缺省。
	if issues := ValidateSettingsData(schema, map[string]any{}, hasAsset, "config/settings_data.json"); len(issues) != 0 {
		t.Fatalf("empty data should be valid for optional schema: %v", issues)
	}
	if issues := ValidateSettingsData(schema, map[string]any{"title": "ok"}, hasAsset, "config/settings_data.json"); len(issues) != 0 {
		t.Fatalf("partial data should be valid: %v", issues)
	}

	// 未知 key 被拒绝（有效 schema additionalProperties 必为 false，与 theme-kit SETTINGS_DATA_UNKNOWN_KEY 一致）。
	issues := ValidateSettingsData(schema, map[string]any{"mystery": map[string]any{"nested": true}}, hasAsset, "")
	if len(issues) != 1 || issues[0].Field != "config/settings_data.json.mystery" ||
		!strings.Contains(issues[0].Reason, `unknown settings key "mystery"`) {
		t.Fatalf("unknown key issues = %v", issues)
	}

	// 多个问题按 key 排序聚合；prefix 可定制（设置更新接口使用 settings_data）。
	issues = ValidateSettingsData(schema, map[string]any{"flag": "yes", "zzz": 1, "aaa": 2}, hasAsset, "settings_data")
	if len(issues) != 3 {
		t.Fatalf("expected 3 issues, got %v", issues)
	}
	if issues[0].Field != "settings_data.aaa" || issues[1].Field != "settings_data.flag" || issues[2].Field != "settings_data.zzz" {
		t.Fatalf("issue order/fields unexpected: %v", issues)
	}
	if !strings.Contains(issues[1].Reason, "expected boolean") {
		t.Fatalf("flag reason = %q", issues[1].Reason)
	}

	// 顶层 required（兼容扩展）：缺失被拒，满足则通过；required 指向未声明 key → schema 形状错误。
	reqSchemaRaw := `{"type":"object","additionalProperties":false,"required":["title","flag"],"properties":{"title":{"type":"text"},"flag":{"type":"boolean"}}}`
	reqSchema := testSettingsSchema(t, reqSchemaRaw, nil)
	issues = ValidateSettingsData(reqSchema, map[string]any{"title": "ok"}, hasAsset, "config/settings_data.json")
	if len(issues) != 1 || issues[0].Field != "config/settings_data.json.flag" || !strings.Contains(issues[0].Reason, "required settings key is missing") {
		t.Fatalf("required missing issues = %v", issues)
	}
	if issues := ValidateSettingsData(reqSchema, map[string]any{"title": "ok", "flag": true}, hasAsset, ""); len(issues) != 0 {
		t.Fatalf("required satisfied should pass: %v", issues)
	}
	badReq := `{"type":"object","additionalProperties":false,"required":["ghost"],"properties":{"title":{"type":"text"}}}`
	if _, issues := ValidateSettingsSchemaShape([]byte(badReq), nil); len(issues) == 0 || issues[0].Field != "config/settings_schema.json.required" {
		t.Fatalf("required unknown key should fail schema shape: %v", issues)
	}

	// 空 schema（nil）不产生问题；data 非 nil 但 schema 无 properties 时未知 key 被拒。
	if issues := ValidateSettingsData(nil, map[string]any{"x": 1}, hasAsset, ""); len(issues) != 0 {
		t.Fatalf("nil schema should return no issues: %v", issues)
	}
}

// spec: UC-THEME-021
func TestValidateSettingsSchemaShapeValid(t *testing.T) {
	hasAsset := assetsOf("assets/logo.svg", "assets/hero.jpg")
	cases := []string{
		emptySettingsSchema,
		fullSettingsSchema,
		`{"type":"object","additionalProperties":false,"properties":{"img":{"type":"image","default":"hero.jpg"},"empty_img":{"type":"image","default":""}}}`,
		`{"type":"object","additionalProperties":false,"properties":{"cta":{"type":"url","default":"mailto:hi@example.com"},"tel":{"type":"url","default":"tel:+1-234"}}}`,
		`{"type":"object","additionalProperties":false,"required":["title"],"properties":{"title":{"type":"text","default":"","labelKey":"schema.title.label","info":"shown at top"}}}`,
		// 对齐 shared contracts fixtures valid/with-info.json
		`{"type":"object","additionalProperties":false,"properties":{"heading":{"type":"text","default":"","labelKey":"schema.heading.label","info":"Shown at the top"},"mail":{"type":"url","default":"mailto:hi@example.com"}}}`,
	}
	for i, raw := range cases {
		if _, issues := ValidateSettingsSchemaShape([]byte(raw), hasAsset); len(issues) != 0 {
			t.Errorf("case %d should be valid, got %v", i, issues)
		}
	}
	schema := testSettingsSchema(t, fullSettingsSchema, hasAsset)
	if len(schema.Properties) != 10 {
		t.Fatalf("properties = %d, want 10", len(schema.Properties))
	}
	if schema.Properties["layout"].Options[0] != "grid" || schema.Properties["layout"].Options[1] != "list" {
		t.Fatalf("select options = %v", schema.Properties["layout"].Options)
	}

	// image default 存在性：hasAsset 提供时通过；未提供时在 .default 报错。
	imgSchema := `{"type":"object","additionalProperties":false,"properties":{"hero":{"type":"image","default":"hero.jpg"}}}`
	if _, issues := ValidateSettingsSchemaShape([]byte(imgSchema), assetsOf("assets/hero.jpg")); len(issues) != 0 {
		t.Fatalf("image default with asset present should be valid: %v", issues)
	}
	_, issues := ValidateSettingsSchemaShape([]byte(imgSchema), assetsOf())
	if len(issues) != 1 || issues[0].Field != "config/settings_schema.json.properties.hero.default" ||
		!strings.Contains(issues[0].Reason, `image "hero.jpg" not found in package assets`) {
		t.Fatalf("image default missing asset issues = %v", issues)
	}
}

// spec: UC-THEME-021
func TestValidateSettingsSchemaShapeInvalid(t *testing.T) {
	tooManyProps := func() string {
		var b strings.Builder
		b.WriteString(`{"type":"object","additionalProperties":false,"properties":{`)
		for i := 0; i < 101; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`"p`)
			b.WriteString(strings.Repeat("x", i%3))
			b.WriteString(itoaSmall(i))
			b.WriteString(`":{"type":"text"}`)
		}
		b.WriteString(`}}`)
		return b.String()
	}()
	tooManyOptions := func() string {
		var b strings.Builder
		b.WriteString(`{"type":"object","additionalProperties":false,"properties":{"s":{"type":"select","options":[`)
		for i := 0; i < 51; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"value":"v`)
			b.WriteString(itoaSmall(i))
			b.WriteString(`","label":"L"}`)
		}
		b.WriteString(`]}}}`)
		return b.String()
	}()
	longLabelKey := strings.Repeat("k", 121)
	longInfo := strings.Repeat("i", 501)
	longTextDefault := strings.Repeat("d", 201)
	longImageDefault := strings.Repeat("a", 301) + ".png"

	cases := []struct {
		name       string
		raw        string
		hasAsset   func(string) bool
		wantField  string
		wantReason string
	}{
		{"invalid json", `{bad`, nil, "config/settings_schema.json", "invalid JSON"},
		{"root array", `[]`, nil, "config/settings_schema.json", "must be a JSON object"},
		{"root null", `null`, nil, "config/settings_schema.json", "must be a JSON object"},
		{"missing type", `{"additionalProperties":false,"properties":{}}`, nil, "config/settings_schema.json.type", `must be "object"`},
		{"wrong type", `{"type":"array","additionalProperties":false,"properties":{}}`, nil, "config/settings_schema.json.type", `must be "object"`},
		{"additionalProperties true", `{"type":"object","additionalProperties":true,"properties":{}}`, nil, "config/settings_schema.json.additionalProperties", "must be false"},
		{"missing additionalProperties", `{"type":"object","properties":{}}`, nil, "config/settings_schema.json.additionalProperties", "must be false"},
		{"missing properties", `{"type":"object","additionalProperties":false}`, nil, "config/settings_schema.json.properties", "required field is missing"},
		{"properties array", `{"type":"object","additionalProperties":false,"properties":[]}`, nil, "config/settings_schema.json.properties", "must be an object"},
		{"too many properties", tooManyProps, nil, "config/settings_schema.json.properties", "must not have more than 100 properties"},
		{"unknown top-level property", `{"type":"object","additionalProperties":false,"properties":{},"version":1}`, nil, "config/settings_schema.json.version", "unknown property"},
		{"required not array", `{"type":"object","additionalProperties":false,"properties":{},"required":"x"}`, nil, "config/settings_schema.json.required", "must be an array"},
		{"required empty name", `{"type":"object","additionalProperties":false,"properties":{},"required":[""]}`, nil, "config/settings_schema.json.required", "non-empty"},
		{"field not object", `{"type":"object","additionalProperties":false,"properties":{"a":"text"}}`, nil, "config/settings_schema.json.properties.a", "must be an object"},
		{"field missing type", `{"type":"object","additionalProperties":false,"properties":{"a":{"default":""}}}`, nil, "config/settings_schema.json.properties.a.type", "required field is missing"},
		{"unknown field type", `{"type":"object","additionalProperties":false,"properties":{"raw":{"type":"html","default":"<b>x</b>"}}}`, nil, "config/settings_schema.json.properties.raw.type", `unknown field type "html"`},
		{"unknown field property", `{"type":"object","additionalProperties":false,"properties":{"accent":{"type":"color","label":"Color"}}}`, nil, "config/settings_schema.json.properties.accent.label", `property "label" is not allowed for type "color"`},
		{"richtext maxLength not allowed", `{"type":"object","additionalProperties":false,"properties":{"rt":{"type":"richtext","maxLength":100}}}`, nil, "config/settings_schema.json.properties.rt.maxLength", "not allowed for type"},
		{"labelKey non-string", `{"type":"object","additionalProperties":false,"properties":{"a":{"type":"text","labelKey":1}}}`, nil, "config/settings_schema.json.properties.a.labelKey", "non-empty string"},
		{"labelKey too long", `{"type":"object","additionalProperties":false,"properties":{"a":{"type":"text","labelKey":"` + longLabelKey + `"}}}`, nil, "config/settings_schema.json.properties.a.labelKey", "at most 120"},
		{"info non-string", `{"type":"object","additionalProperties":false,"properties":{"a":{"type":"text","info":1}}}`, nil, "config/settings_schema.json.properties.a.info", "at most 500"},
		{"info too long", `{"type":"object","additionalProperties":false,"properties":{"a":{"type":"text","info":"` + longInfo + `"}}}`, nil, "config/settings_schema.json.properties.a.info", "at most 500"},
		{"text maxLength too large", `{"type":"object","additionalProperties":false,"properties":{"title":{"type":"text","default":"","maxLength":500}}}`, nil, "config/settings_schema.json.properties.title.maxLength", "between 1 and 200"},
		{"text maxLength zero", `{"type":"object","additionalProperties":false,"properties":{"title":{"type":"text","maxLength":0}}}`, nil, "config/settings_schema.json.properties.title.maxLength", "between 1 and 200"},
		{"text maxLength fraction", `{"type":"object","additionalProperties":false,"properties":{"title":{"type":"text","maxLength":1.5}}}`, nil, "config/settings_schema.json.properties.title.maxLength", "between 1 and 200"},
		{"textarea maxLength too large", `{"type":"object","additionalProperties":false,"properties":{"body":{"type":"textarea","maxLength":2001}}}`, nil, "config/settings_schema.json.properties.body.maxLength", "between 1 and 2000"},
		{"number min non-number", `{"type":"object","additionalProperties":false,"properties":{"cols":{"type":"number","min":"1"}}}`, nil, "config/settings_schema.json.properties.cols.min", "must be a number"},
		{"number min greater than max", `{"type":"object","additionalProperties":false,"properties":{"cols":{"type":"number","min":6,"max":1}}}`, nil, "config/settings_schema.json.properties.cols", "min must not be greater than max"},
		{"range step zero", `{"type":"object","additionalProperties":false,"properties":{"ov":{"type":"range","step":0}}}`, nil, "config/settings_schema.json.properties.ov.step", "greater than 0"},
		{"range step negative", `{"type":"object","additionalProperties":false,"properties":{"ov":{"type":"range","step":-1}}}`, nil, "config/settings_schema.json.properties.ov.step", "greater than 0"},
		{"select without options", `{"type":"object","additionalProperties":false,"properties":{"layout":{"type":"select","default":"grid"}}}`, nil, "config/settings_schema.json.properties.layout.options", "requires a non-empty options array"},
		{"select empty options", `{"type":"object","additionalProperties":false,"properties":{"layout":{"type":"select","options":[]}}}`, nil, "config/settings_schema.json.properties.layout.options", "must be a non-empty array"},
		{"select option missing label", `{"type":"object","additionalProperties":false,"properties":{"layout":{"type":"select","options":[{"value":"grid"}]}}}`, nil, "config/settings_schema.json.properties.layout.options[0].label", "non-empty string"},
		{"select option empty value", `{"type":"object","additionalProperties":false,"properties":{"layout":{"type":"select","options":[{"value":"","label":"Grid"}]}}}`, nil, "config/settings_schema.json.properties.layout.options[0].value", "non-empty string"},
		{"select option unknown prop", `{"type":"object","additionalProperties":false,"properties":{"layout":{"type":"select","options":[{"value":"grid","label":"Grid","labelKey":"x"}]}}}`, nil, "config/settings_schema.json.properties.layout.options[0].labelKey", "unknown property"},
		{"select too many options", tooManyOptions, nil, "config/settings_schema.json.properties.s.options", "must not have more than 50 options"},
		{"select default not in options", `{"type":"object","additionalProperties":false,"properties":{"layout":{"type":"select","default":"table","options":[{"value":"grid","label":"Grid"},{"value":"list","label":"List"}]}}}`, nil, "config/settings_schema.json.properties.layout.default", "not in options [grid, list]"},
		{"color bad default", `{"type":"object","additionalProperties":false,"properties":{"accent":{"type":"color","default":"red"}}}`, nil, "config/settings_schema.json.properties.accent.default", "expected #RRGGBB color"},
		{"url bad default", `{"type":"object","additionalProperties":false,"properties":{"cta":{"type":"url","default":"javascript:alert(1)"}}}`, nil, "config/settings_schema.json.properties.cta.default", "URL must be empty"},
		{"image traversal default", `{"type":"object","additionalProperties":false,"properties":{"img":{"type":"image","default":"../secret.png"}}}`, nil, "config/settings_schema.json.properties.img.default", "not found in package assets"},
		{"image default missing asset", `{"type":"object","additionalProperties":false,"properties":{"img":{"type":"image","default":"hero.jpg"}}}`, assetsOf(), "config/settings_schema.json.properties.img.default", "not found in package assets"},
		{"image default too long", `{"type":"object","additionalProperties":false,"properties":{"img":{"type":"image","default":"` + longImageDefault + `"}}}`, assetsOf("assets/" + longImageDefault), "config/settings_schema.json.properties.img.default", "longer than maxLength 300"},
		{"text default html", `{"type":"object","additionalProperties":false,"properties":{"title":{"type":"text","default":"<b>x</b>"}}}`, nil, "config/settings_schema.json.properties.title.default", "HTML is not allowed"},
		{"text default too long", `{"type":"object","additionalProperties":false,"properties":{"title":{"type":"text","default":"` + longTextDefault + `"}}}`, nil, "config/settings_schema.json.properties.title.default", "longer than maxLength 200"},
		{"text default exceeds field maxLength", `{"type":"object","additionalProperties":false,"properties":{"title":{"type":"text","default":"abcdef","maxLength":5}}}`, nil, "config/settings_schema.json.properties.title.default", "longer than maxLength 5"},
		{"richtext default bad link", `{"type":"object","additionalProperties":false,"properties":{"notice":{"type":"richtext","default":"[x](javascript:alert(1))"}}}`, nil, "config/settings_schema.json.properties.notice.default", "richtext link URL"},
		{"boolean default string", `{"type":"object","additionalProperties":false,"properties":{"flag":{"type":"boolean","default":"yes"}}}`, nil, "config/settings_schema.json.properties.flag.default", "expected boolean"},
		{"number default string", `{"type":"object","additionalProperties":false,"properties":{"cols":{"type":"number","default":"3"}}}`, nil, "config/settings_schema.json.properties.cols.default", "expected number"},
		{"number default out of range", `{"type":"object","additionalProperties":false,"properties":{"cols":{"type":"number","default":9,"min":1,"max":6}}}`, nil, "config/settings_schema.json.properties.cols.default", "above max 6"},
		{"range default not aligned", `{"type":"object","additionalProperties":false,"properties":{"ov":{"type":"range","default":33,"min":0,"max":80,"step":5}}}`, nil, "config/settings_schema.json.properties.ov.default", "not aligned to step 5"},
		{"range default non-integer", `{"type":"object","additionalProperties":false,"properties":{"ov":{"type":"range","default":3.5}}}`, nil, "config/settings_schema.json.properties.ov.default", "expected integer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, issues := ValidateSettingsSchemaShape([]byte(tc.raw), tc.hasAsset)
			if len(issues) == 0 {
				t.Fatalf("expected schema issue %s (%s), got none", tc.wantField, tc.wantReason)
			}
			found := false
			for _, is := range issues {
				if is.Field == tc.wantField && strings.Contains(is.Reason, tc.wantReason) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("issues = %v, want field %q reason contains %q", issues, tc.wantField, tc.wantReason)
			}
		})
	}
}

func itoaSmall(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [8]byte
	n := len(buf)
	for i > 0 {
		n--
		buf[n] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[n:])
}

// spec: UC-THEME-021
func TestParseBundleSettingsValidation(t *testing.T) {
	settingsSchemaJSON := `{"type":"object","additionalProperties":false,"properties":{
		"title":{"type":"text","maxLength":10},
		"flag":{"type":"boolean"},
		"logo":{"type":"image"},
		"accent":{"type":"color"},
		"overlay":{"type":"range","min":0,"max":80,"step":5}
	}}`
	settingsThemeZip := func(t *testing.T, schema, data string, extra ...zipEntry) []byte {
		t.Helper()
		entries := make([]zipEntry, 0, len(minimalThemeEntries(""))+len(extra)+1)
		for _, e := range minimalThemeEntries("") {
			if e.name == "config/settings_schema.json" {
				if schema == "" {
					continue
				}
				e.data = []byte(schema)
			}
			entries = append(entries, e)
		}
		if data != "" {
			entries = append(entries, zipEntry{name: "config/settings_data.json", data: []byte(data)})
		}
		entries = append(entries, extra...)
		return buildZip(t, entries)
	}
	logoAsset := zipEntry{name: "assets/logo.svg", data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)}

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
	wantIssue := func(t *testing.T, issues []Issue, field, reasonSub string) {
		t.Helper()
		for _, is := range issues {
			if is.Field == field && strings.Contains(is.Reason, reasonSub) {
				return
			}
		}
		t.Fatalf("issues = %v, want field %q reason contains %q", issues, field, reasonSub)
	}

	// 合法 settings_data（覆盖 text/boolean/image/color/range）通过；无 settings_data 文件与空对象也通过。
	ok, issues := bundleIssues(t, settingsThemeZip(t, settingsSchemaJSON,
		`{"title":"Hi","flag":true,"logo":"logo.svg","accent":"#2563eb","overlay":25}`, logoAsset))
	if !ok {
		t.Fatalf("valid settings_data rejected: %v", issues)
	}
	if ok, issues := bundleIssues(t, settingsThemeZip(t, settingsSchemaJSON, "")); !ok {
		t.Fatalf("theme without settings_data rejected: %v", issues)
	}
	if ok, issues := bundleIssues(t, settingsThemeZip(t, settingsSchemaJSON, `{}`)); !ok {
		t.Fatalf("empty settings_data rejected: %v", issues)
	}
	// 空白图片允许，且不要求存在资源。
	if ok, issues := bundleIssues(t, settingsThemeZip(t, settingsSchemaJSON, `{"logo":""}`)); !ok {
		t.Fatalf("empty image setting rejected: %v", issues)
	}
	// assets/<value> 与 <value> 两种存在性候选。
	if ok, issues := bundleIssues(t, settingsThemeZip(t, settingsSchemaJSON, `{"logo":"assets/logo.svg"}`, logoAsset)); !ok {
		t.Fatalf("image assets/logo.svg rejected: %v", issues)
	}

	// 非法设置值：boolean 给 string → 字段 config/settings_data.json.flag。
	for _, tc := range []struct {
		name, data, field, reason string
	}{
		{"boolean string", `{"flag":"yes"}`, "config/settings_data.json.flag", "expected boolean"},
		{"color word", `{"accent":"red"}`, "config/settings_data.json.accent", "expected #RRGGBB color"},
		{"range misaligned", `{"overlay":33}`, "config/settings_data.json.overlay", "not aligned to step 5"},
		{"text too long", `{"title":"12345678901"}`, "config/settings_data.json.title", "longer than maxLength 10"},
		{"unknown key", `{"mystery":true}`, "config/settings_data.json.mystery", `unknown settings key "mystery"`},
		{"image missing", `{"logo":"missing.svg"}`, "config/settings_data.json.logo", `image "missing.svg" not found in package assets`},
		{"image traversal", `{"logo":"assets/../logo.svg"}`, "config/settings_data.json.logo", "not found in package assets"},
		{"settings_data null", `null`, "config/settings_data.json", "must be a JSON object"},
		{"settings_data array", `[]`, "config/settings_data.json", "must be a JSON object"},
		{"settings_data bad json", `{bad`, "config/settings_data.json", "invalid JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ok, issues := bundleIssues(t, settingsThemeZip(t, settingsSchemaJSON, tc.data, logoAsset))
			if ok {
				t.Fatalf("expected rejection for %s", tc.data)
			}
			wantIssue(t, issues, tc.field, tc.reason)
		})
	}

	// schema 畸形：additionalProperties 缺失/为 true → 报 config/settings_schema.json.additionalProperties，且不再继续校验 settings_data。
	badSchema := `{"type":"object","additionalProperties":true,"properties":{"flag":{"type":"boolean"}}}`
	ok, issues = bundleIssues(t, settingsThemeZip(t, badSchema, `{"flag":"not-a-bool"}`))
	if ok {
		t.Fatalf("expected schema rejection")
	}
	wantIssue(t, issues, "config/settings_schema.json.additionalProperties", "must be false")
	for _, is := range issues {
		if is.Field == "config/settings_data.json.flag" {
			t.Fatalf("data must not be validated when schema shape is invalid: %v", issues)
		}
	}

	// schema default 非法（image 默认值指向不存在的资源 / color 非 #RRGGBB）→ 拒绝发布包。
	badDefaultSchema := `{"type":"object","additionalProperties":false,"properties":{"hero":{"type":"image","default":"hero.jpg"}}}`
	if ok, issues := bundleIssues(t, settingsThemeZip(t, badDefaultSchema, `{}`)); ok {
		t.Fatalf("schema default image missing from package must be rejected")
	} else {
		wantIssue(t, issues, "config/settings_schema.json.properties.hero.default", `image "hero.jpg" not found in package assets`)
	}
	if ok, issues := bundleIssues(t, settingsThemeZip(t, `{"type":"object","additionalProperties":false,"properties":{"accent":{"type":"color","default":"red"}}}`, `{}`)); ok {
		t.Fatalf("schema default bad color must be rejected")
	} else {
		wantIssue(t, issues, "config/settings_schema.json.properties.accent.default", "expected #RRGGBB color")
	}
	// 补上默认图片资源后通过。
	if ok, issues := bundleIssues(t, settingsThemeZip(t, badDefaultSchema, `{}`, zipEntry{name: "assets/hero.jpg", data: []byte("not-a-real-jpeg")})); !ok {
		t.Fatalf("schema default image present in package should pass: %v", issues)
	}

	// 顶层 required 扩展：settings_data 缺少 required key 时拒绝。
	reqSchema := `{"type":"object","additionalProperties":false,"required":["title"],"properties":{"title":{"type":"text"}}}`
	if ok, issues := bundleIssues(t, settingsThemeZip(t, reqSchema, `{}`)); ok {
		t.Fatalf("missing required settings key must be rejected")
	} else {
		wantIssue(t, issues, "config/settings_data.json.title", "required settings key is missing")
	}
}

// spec: UC-THEME-021
func TestValidateSettingsDefaultThemeSample(t *testing.T) {
	// 以下两份样例逐字节复制自 niceshoply/storefront/themes/default/config/（单元测试容器仅挂载 api/，故内联保存样例）。
	defaultThemeSchema := `{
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
	defaultThemeData := `{
  "announcement_text": "",
  "announcement_link": "",
  "header_logo": "/theme-assets/logo.svg",
  "header_show_search": true,
  "header_show_cart": true,
  "header_sticky": true,
  "footer_text": "NiceShoply — 模块化电商内核默认主题。",
  "footer_show_payment_icons": false
}`
	// 以下两份样例来自 tests/parity/fixtures/theme/starter-theme/theme/config/（与 theme-kit 真实产物夹具同源）。
	starterThemeSchema := `{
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
	starterThemeData := `{
  "brand_name": "NiceShoply Demo Store",
  "logo": "assets/logo.svg",
  "accent_color": "#2563eb",
  "show_announcement": true,
  "announcement_text": "Free shipping on orders over $50",
  "footer_text": "Demo store powered by NiceShoply. All data is mock data for preview.",
  "social_url": "https://example.com/niceshoply"
}`

	cases := []struct {
		name     string
		schema   string
		data     string
		hasAsset func(string) bool
	}{
		{"default theme sample", defaultThemeSchema, defaultThemeData, assetsOf("assets/logo.svg")},
		{"default theme empty data", defaultThemeSchema, `{}`, assetsOf("assets/logo.svg")},
		{"starter theme sample", starterThemeSchema, starterThemeData, assetsOf("assets/logo.svg")},
		{"starter theme empty data", starterThemeSchema, `{}`, assetsOf("assets/logo.svg")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schema, shapeIssues := ValidateSettingsSchemaShape([]byte(tc.schema), tc.hasAsset)
			if len(shapeIssues) != 0 {
				t.Fatalf("schema issues: %v", shapeIssues)
			}
			var data map[string]any
			if err := json.Unmarshal([]byte(tc.data), &data); err != nil {
				t.Fatalf("unmarshal data: %v", err)
			}
			if issues := ValidateSettingsData(schema, data, tc.hasAsset, ""); len(issues) != 0 {
				t.Fatalf("data issues: %v", issues)
			}
		})
	}

	// starter 样例的 image 值 "assets/logo.svg" 必须存在于包内；缺失时被拒（防止回归为仅格式校验）。
	schema, shapeIssues := ValidateSettingsSchemaShape([]byte(starterThemeSchema), nil)
	if len(shapeIssues) != 0 {
		t.Fatalf("shape-only schema issues: %v", shapeIssues)
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(starterThemeData), &data); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	if issues := ValidateSettingsData(schema, data, assetsOf(), ""); len(issues) != 1 || issues[0].Field != "config/settings_data.json.logo" {
		t.Fatalf("missing starter logo asset issues = %v", issues)
	}
	// 未知 key 拒绝。
	data["extra_key"] = "x"
	if issues := ValidateSettingsData(schema, data, assetsOf("assets/logo.svg"), ""); len(issues) != 1 ||
		issues[0].Field != "config/settings_data.json.extra_key" {
		t.Fatalf("unknown key issues = %v", issues)
	}
	// 空 properties schema 兼容（parity fixtures 中 404/cart-empty/... 均为空 properties）。
	if issues := ValidateSettings([]byte(emptySettingsSchema), map[string]any{}, nil, "", ""); len(issues) != 0 {
		t.Fatalf("empty-properties schema should accept empty data: %v", issues)
	}
	if issues := ValidateSettings([]byte(emptySettingsSchema), map[string]any{"x": 1}, nil, "", ""); len(issues) != 1 {
		t.Fatalf("empty-properties schema should reject unknown keys: %v", issues)
	}
}
