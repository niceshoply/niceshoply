// spec: UC-THEME-021
package domain

// settings_validate.go：config/settings_schema.json 结构校验与 settings_data（含设置更新请求 settings_data）深度校验。
// 规则移植自 theme-kit sdk/validate.ts Rule 7（checkFieldValue / validateSettings / resolveImageSetting）与
// sdk/util.ts（containsHtml、isAllowedUrl、findDisallowedRichTextLink、isSafeRelPath、HEX_COLOR_RE），
// schema 结构对齐 niceshoply-shared/contracts/manifests/theme-settings.schema.json（与 theme-kit sdk/schemas/theme-settings.schema.json 同源）。
//
// 实现边界（服务端静态校验子集）：
//   - labelKey 在默认语言 locales/en.default.json 中的存在性检查（对齐 theme-kit Rule 8 LABELKEY_MISSING）由
//     ValidateSettingsLabelKeys 完成，并在 ParseBundle/validatePackageFiles 中与 schema 形状校验串联（schema 形状非法时跳过）；
//   - 不合并 schema default 到 settings_data（缺省合并仍由 storefront resolveSettings 完成，服务端原样保存提交值）；
//   - schema 顶层可选 required（[key...]）为兼容扩展（theme-settings.schema.json 未定义该字段，但本校验器支持）。

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SettingsSchemaPath / SettingsDataPath 主题包内配置文件的规范相对路径，同时作为 Issue.Field 的默认前缀。
// DefaultLocalePath 为默认语言 locale 文件的规范相对路径（labelKey 存在性检查的对照来源，对齐 theme-kit Rule 8）。
const (
	SettingsSchemaPath = "config/settings_schema.json"
	SettingsDataPath   = "config/settings_data.json"
	DefaultLocalePath  = "locales/en.default.json"
)

// settings_schema 的约束常量（对齐 theme-settings.schema.json）。
const (
	settingsTextDefaultMaxLength     = 200
	settingsTextareaDefaultMaxLength = 2000
	settingsRichtextDefaultMaxLength = 4000
	maxSettingsProperties            = 100
	maxSettingsOptions               = 50
	maxSettingsOptionStringLength    = 100
	maxSettingsLabelKeyLength        = 120
	maxSettingsInfoLength            = 500
	maxSettingsImageDefaultLength    = 300
	maxSettingsURLDefaultLength      = 500
)

// settingsFieldTypes 允许的字段类型（theme-settings.schema.json $defs.field oneOf 的 10 个分支）。
var settingsFieldTypes = map[string]bool{
	"text": true, "textarea": true, "boolean": true, "number": true, "range": true,
	"select": true, "color": true, "image": true, "url": true, "richtext": true,
}

// settingsFieldAllowedProps 各字段类型允许的属性集合（对应 theme-settings.schema.json 各分支 additionalProperties:false）。
var settingsFieldAllowedProps = map[string]map[string]bool{
	"text":     {"type": true, "default": true, "maxLength": true, "labelKey": true, "info": true},
	"textarea": {"type": true, "default": true, "maxLength": true, "labelKey": true, "info": true},
	"boolean":  {"type": true, "default": true, "labelKey": true, "info": true},
	"number":   {"type": true, "default": true, "min": true, "max": true, "labelKey": true, "info": true},
	"range":    {"type": true, "default": true, "min": true, "max": true, "step": true, "labelKey": true, "info": true},
	"select":   {"type": true, "default": true, "options": true, "labelKey": true, "info": true},
	"color":    {"type": true, "default": true, "labelKey": true, "info": true},
	"image":    {"type": true, "default": true, "labelKey": true, "info": true},
	"url":      {"type": true, "default": true, "labelKey": true, "info": true},
	"richtext": {"type": true, "default": true, "labelKey": true, "info": true},
}

// jsSpaceClass 是 JavaScript 正则 \s 的等价字符类（Go RE2 的 \s 仅覆盖 ASCII 空白），
// 用于逐字移植 theme-kit util.ts 的 containsHtml / isAllowedUrl / findDisallowedRichTextLink 正则。
const jsSpaceClass = `\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

var (
	// containsHTMLRe 移植 theme-kit util.ts containsHtml：
	// /<!--|<\/?[a-zA-Z][a-zA-Z0-9-]*(\s[^<>]*)?\/?>/（注释、开/闭标签；纯文本 "a < b" 不命中）。
	containsHTMLRe = regexp.MustCompile(`<!--|</?[a-zA-Z][a-zA-Z0-9-]*(` + "[" + jsSpaceClass + "]" + `[^<>]*)?/?>`)

	// settingsImageRe 移植 theme-kit validate.ts IMAGE_SETTING_RE。
	settingsImageRe = regexp.MustCompile(`^(|[A-Za-z0-9_-][A-Za-z0-9_./-]*\.(png|jpg|jpeg|webp|avif|svg))$`)

	// richTextLinkRe 移植 theme-kit util.ts findDisallowedRichTextLink 的链接正则 /\[([^\]\n]*)\]\(([^)\s]+)\)/。
	richTextLinkRe = regexp.MustCompile(`\[[^\]\n]*\]\(([^)` + jsSpaceClass + `]+)\)`)

	// URL 允许集合（移植 theme-kit util.ts isAllowedUrl）。
	urlSpaceOrAngleRe = regexp.MustCompile(`[` + jsSpaceClass + `<>]`)
	urlHTTPSRe        = regexp.MustCompile(`(?i)^https://[^` + jsSpaceClass + `<>]+$`)
	urlMailtoRe       = regexp.MustCompile(`(?i)^mailto:[^` + jsSpaceClass + `<>]+$`)
	urlTelRe          = regexp.MustCompile(`(?i)^tel:[+\d][\d-` + jsSpaceClass + `]*$`)
	// urlDefaultPatternRe 对应 theme-settings.schema.json 中 url 字段 default 的 pattern（协议前缀区分大小写）。
	urlDefaultPatternRe = regexp.MustCompile(`^(/[^` + jsSpaceClass + `<>]*|https://[^` + jsSpaceClass + `<>]+|mailto:[^` + jsSpaceClass + `<>]+|tel:[^` + jsSpaceClass + `<>]+)?$`)
)

// SettingsField settings_schema.properties.<key> 的规范化字段定义（只保留服务端校验所需信息）。
type SettingsField struct {
	Key        string
	Type       string
	HasDefault bool
	Default    any
	MaxLength  *float64
	Min        *float64
	Max        *float64
	Step       *float64
	Options    []string // select 的合法 value 列表
	LabelKey   string
	Info       string
}

// SettingsSchema config/settings_schema.json 解析后的规范结构。
type SettingsSchema struct {
	Properties map[string]*SettingsField
	Required   []string // 顶层可选 required（兼容扩展）
}

// ValidateSettingsSchemaShape 校验 config/settings_schema.json 的结构（对齐 theme-kit theme-settings.schema.json）并返回解析结果。
//   - 顶层：type=="object"、additionalProperties===false、properties 为对象（≤100 项）；
//   - 字段：type 属于 10 种之一；属性仅允许该类型声明的集合（未知属性拒绝）；labelKey/info/maxLength/min/max/step/options 类型与范围合法；
//   - select 必须声明非空 options（1..50 项，每项 {value,label} 非空字符串 ≤100 字符）；
//   - default 必须通过字段值规则（含 HTML/URL/颜色/图片路径/长度/枚举/范围/步长）；hasAsset 非 nil 时 image 类型 default 必须指向包内存在的资源；
//   - 顶层可选 required（[key...]）为兼容扩展：列出的 key 必须已在 properties 中声明。
//
// 任一问题以 Issue{Field: "config/settings_schema.json[.properties.<key>...]", Reason} 返回。
func ValidateSettingsSchemaShape(raw []byte, hasAsset func(rel string) bool) (*SettingsSchema, []Issue) {
	return validateSettingsSchemaAt(raw, hasAsset, SettingsSchemaPath)
}

func validateSettingsSchemaAt(raw []byte, hasAsset func(rel string) bool, prefix string) (*SettingsSchema, []Issue) {
	if prefix == "" {
		prefix = SettingsSchemaPath
	}
	schema := &SettingsSchema{Properties: map[string]*SettingsField{}}
	var issues []Issue
	add := func(field, reason string) {
		issues = append(issues, Issue{Field: field, Reason: reason})
	}

	var rootVal any
	if err := json.Unmarshal(raw, &rootVal); err != nil {
		add(prefix, "invalid JSON")
		return schema, issues
	}
	root, ok := rootVal.(map[string]any)
	if !ok {
		add(prefix, "must be a JSON object")
		return schema, issues
	}

	if t, ok := root["type"].(string); !ok || t != "object" {
		add(prefix+".type", `must be "object"`)
	}
	if ap, ok := root["additionalProperties"].(bool); !ok || ap {
		add(prefix+".additionalProperties", "must be false")
	}
	propsRaw, ok := root["properties"].(map[string]any)
	if !ok {
		if _, exists := root["properties"]; exists {
			add(prefix+".properties", "must be an object")
		} else {
			add(prefix+".properties", "required field is missing")
		}
	} else {
		if len(propsRaw) > maxSettingsProperties {
			add(prefix+".properties", fmt.Sprintf("must not have more than %d properties", maxSettingsProperties))
		}
		for _, key := range sortedAnyKeys(propsRaw) {
			fp := prefix + ".properties." + key
			fv, ok := propsRaw[key].(map[string]any)
			if !ok {
				add(fp, "must be an object")
				continue
			}
			if field := parseSettingsField(key, fv, fp, hasAsset, add); field != nil {
				schema.Properties[key] = field
			}
		}
	}

	// 顶层可选 required 扩展。
	if reqRaw, exists := root["required"]; exists {
		arr, ok := reqRaw.([]any)
		if !ok {
			add(prefix+".required", "must be an array of property names")
		} else {
			seen := make(map[string]bool, len(arr))
			for _, item := range arr {
				key, ok := item.(string)
				if !ok || key == "" {
					add(prefix+".required", "must contain non-empty property names")
					continue
				}
				if _, defined := schema.Properties[key]; !defined {
					add(prefix+".required", fmt.Sprintf("required key %q is not defined in properties", key))
					continue
				}
				if !seen[key] {
					seen[key] = true
					schema.Required = append(schema.Required, key)
				}
			}
		}
	}

	// theme-settings.schema.json 顶层 additionalProperties:false；required 为上述兼容扩展。
	for _, key := range sortedAnyKeys(root) {
		switch key {
		case "type", "additionalProperties", "properties", "required":
		default:
			add(prefix+"."+key, "unknown property")
		}
	}
	return schema, issues
}

// parseSettingsField 解析并校验单个字段定义（theme-settings.schema.json $defs.field 的一个分支）。
func parseSettingsField(key string, raw map[string]any, fp string, hasAsset func(rel string) bool, add func(field, reason string)) *SettingsField {
	tv, ok := raw["type"].(string)
	if !ok || tv == "" {
		add(fp+".type", "required field is missing")
		return nil
	}
	if !settingsFieldTypes[tv] {
		add(fp+".type", fmt.Sprintf("unknown field type %q", tv))
		return nil
	}
	allowed := settingsFieldAllowedProps[tv]
	for _, prop := range sortedAnyKeys(raw) {
		if !allowed[prop] {
			add(fp+"."+prop, fmt.Sprintf("property %q is not allowed for type %q", prop, tv))
		}
	}

	field := &SettingsField{Key: key, Type: tv}
	if lv, exists := raw["labelKey"]; exists {
		s, ok := lv.(string)
		if !ok || s == "" || utf8.RuneCountInString(s) > maxSettingsLabelKeyLength {
			add(fp+".labelKey", "must be a non-empty string with at most 120 characters")
		} else {
			field.LabelKey = s
		}
	}
	if iv, exists := raw["info"]; exists {
		s, ok := iv.(string)
		if !ok || utf8.RuneCountInString(s) > maxSettingsInfoLength {
			add(fp+".info", "must be a string with at most 500 characters")
		} else {
			field.Info = s
		}
	}

	if tv == "text" || tv == "textarea" {
		if mv, exists := raw["maxLength"]; exists {
			limit := float64(settingsTextDefaultMaxLength)
			if tv == "textarea" {
				limit = settingsTextareaDefaultMaxLength
			}
			n, ok := jsonNumber(mv)
			if !ok || !isFinite(n) || n != math.Trunc(n) || n < 1 || n > limit {
				add(fp+".maxLength", fmt.Sprintf("must be an integer between 1 and %d", int(limit)))
			} else {
				v := n
				field.MaxLength = &v
			}
		}
	}

	if tv == "number" || tv == "range" {
		parseOptionalNumberProp(raw, "min", fp, add, &field.Min)
		parseOptionalNumberProp(raw, "max", fp, add, &field.Max)
		if field.Min != nil && field.Max != nil && *field.Min > *field.Max {
			add(fp, "min must not be greater than max")
		}
	}
	if tv == "range" {
		if sv, exists := raw["step"]; exists {
			n, ok := jsonNumber(sv)
			if !ok || !isFinite(n) || n <= 0 {
				add(fp+".step", "must be a number greater than 0")
			} else {
				v := n
				field.Step = &v
			}
		}
	}
	if tv == "select" {
		parseSelectOptions(field, raw, fp, add)
	}

	if dv, exists := raw["default"]; exists {
		field.HasDefault = true
		field.Default = dv
		if reason := checkSettingsFieldValue(field, dv, hasAsset, true); reason != "" {
			add(fp+".default", reason)
		}
	}
	return field
}

func parseOptionalNumberProp(raw map[string]any, prop, fp string, add func(field, reason string), dst **float64) {
	v, exists := raw[prop]
	if !exists {
		return
	}
	n, ok := jsonNumber(v)
	if !ok || !isFinite(n) {
		add(fp+"."+prop, "must be a number")
		return
	}
	*dst = &n
}

func parseSelectOptions(field *SettingsField, raw map[string]any, fp string, add func(field, reason string)) {
	ov, exists := raw["options"]
	if !exists {
		add(fp+".options", "select field requires a non-empty options array")
		return
	}
	arr, ok := ov.([]any)
	if !ok || len(arr) == 0 {
		add(fp+".options", "must be a non-empty array")
		return
	}
	if len(arr) > maxSettingsOptions {
		add(fp+".options", fmt.Sprintf("must not have more than %d options", maxSettingsOptions))
	}
	values := make([]string, 0, len(arr))
	for i, item := range arr {
		ip := fmt.Sprintf("%s.options[%d]", fp, i)
		obj, ok := item.(map[string]any)
		if !ok {
			add(ip, "must be an object with string value and label")
			continue
		}
		for _, prop := range sortedAnyKeys(obj) {
			if prop != "value" && prop != "label" {
				add(ip+"."+prop, "unknown property")
			}
		}
		val, okV := obj["value"].(string)
		if !okV || val == "" || utf8.RuneCountInString(val) > maxSettingsOptionStringLength {
			add(ip+".value", "must be a non-empty string with at most 100 characters")
		} else {
			values = append(values, val)
		}
		lab, okL := obj["label"].(string)
		if !okL || lab == "" || utf8.RuneCountInString(lab) > maxSettingsOptionStringLength {
			add(ip+".label", "must be a non-empty string with at most 100 characters")
		}
	}
	field.Options = values
}

// ValidateSettingsData 按已解析的 schema 校验 settings_data 对象（对齐 theme-kit validateSettings 对 settings_data 的检查）：
//   - 未在 schema.properties 声明的 key 一律拒绝（有效 schema 的 additionalProperties 必为 false，与 theme-kit SETTINGS_DATA_UNKNOWN_KEY 一致）；
//   - 已声明 key 的值按字段类型深度校验（checkSettingsFieldValue）；
//   - schema 未声明 default 的可选字段可缺省；顶层 required（兼容扩展）列出的 key 必须出现。
//
// prefix 为 Issue.Field 前缀（缺省 config/settings_data.json；设置更新接口传入 settings_data）。
func ValidateSettingsData(schema *SettingsSchema, data map[string]any, hasAsset func(rel string) bool, prefix string) []Issue {
	if prefix == "" {
		prefix = SettingsDataPath
	}
	var issues []Issue
	if schema == nil {
		return issues
	}
	for _, key := range sortedAnyKeys(data) {
		field, ok := schema.Properties[key]
		if !ok {
			issues = append(issues, Issue{Field: prefix + "." + key, Reason: fmt.Sprintf("unknown settings key %q", key)})
			continue
		}
		if reason := checkSettingsFieldValue(field, data[key], hasAsset, false); reason != "" {
			issues = append(issues, Issue{Field: prefix + "." + key, Reason: reason})
		}
	}
	for _, key := range schema.Required {
		if _, ok := data[key]; !ok {
			issues = append(issues, Issue{Field: prefix + "." + key, Reason: "required settings key is missing"})
		}
	}
	return issues
}

// ValidateSettings 校验原始 settings_schema.json 与 settings_data 对象：
// 先做 schema 形状校验，形状非法时提前返回（不再校验 data，与 theme-kit validateSettings 的提前返回一致）；
// 通过后按 schema 校验 data。schemaPrefix / dataPrefix 为空时分别使用 config/settings_schema.json / config/settings_data.json。
func ValidateSettings(schemaRaw []byte, data map[string]any, hasAsset func(rel string) bool, schemaPrefix, dataPrefix string) []Issue {
	if schemaPrefix == "" {
		schemaPrefix = SettingsSchemaPath
	}
	schema, issues := validateSettingsSchemaAt(schemaRaw, hasAsset, schemaPrefix)
	if len(issues) > 0 {
		return issues
	}
	if dataPrefix == "" {
		dataPrefix = SettingsDataPath
	}
	return ValidateSettingsData(schema, data, hasAsset, dataPrefix)
}

// FlattenLocaleKeys 解析 locales/en.default.json 并返回默认语言扁平 key 集合，对齐 theme-kit
// sdk/util.ts flattenLocale 与 validate.ts validateLocales 对 defaultLocale 的语义：
//   - 嵌套对象以 "." 拼接递归展开；点号 key（如 {"schema":{"brand_name.label":"..."}} 或顶层 "schema.x.label"）原样保留为扁平 key；
//   - 数组视为叶子值（不展开）；仅「非空字符串且不含 HTML」的叶子计入集合（theme-kit 的 defaultLocale 只收录合法文案值）；
//   - JSON 非法或根不是对象时返回空集合。
func FlattenLocaleKeys(raw []byte) map[string]bool {
	keys := map[string]bool{}
	if len(raw) == 0 {
		return keys
	}
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return keys
	}
	flattenLocaleInto("", root, keys)
	return keys
}

func flattenLocaleInto(prefix string, value any, out map[string]bool) {
	obj, ok := value.(map[string]any)
	if !ok {
		return
	}
	for _, k := range sortedAnyKeys(obj) {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		if child, isObj := obj[k].(map[string]any); isObj {
			flattenLocaleInto(key, child, out)
			continue
		}
		if s, isStr := obj[k].(string); isStr && s != "" && !containsHTML(s) {
			out[key] = true
		}
	}
}

// ValidateSettingsLabelKeys 校验已解析 schema 中声明了 labelKey 的字段，其 labelKey 必须存在于默认语言
// locales/en.default.json（对齐 theme-kit validate.ts Rule 8 LABELKEY_MISSING）。
// defaultLocale 为 FlattenLocaleKeys(locales/en.default.json) 的结果（文件缺失/非法时为空集合，此时声明了
// labelKey 的字段一律报缺失，与 theme-kit validateLocales 缺省返回 {} 一致）。
// schema 形状非法时调用方应提前返回、不调用本函数（与 theme-kit validateSettings 一致）。
// Issue 字段为 <schemaPrefix>.properties.<key>.labelKey，原因为 labelKey "<labelKey>" not found in locales/en.default.json。
func ValidateSettingsLabelKeys(schema *SettingsSchema, defaultLocale map[string]bool, schemaPrefix string) []Issue {
	if schemaPrefix == "" {
		schemaPrefix = SettingsSchemaPath
	}
	if schema == nil {
		return nil
	}
	keys := make([]string, 0, len(schema.Properties))
	for key := range schema.Properties {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var issues []Issue
	for _, key := range keys {
		field := schema.Properties[key]
		if field == nil || field.LabelKey == "" {
			continue
		}
		if !defaultLocale[field.LabelKey] {
			issues = append(issues, Issue{
				Field:  schemaPrefix + ".properties." + key + ".labelKey",
				Reason: fmt.Sprintf("labelKey %q not found in %s", field.LabelKey, DefaultLocalePath),
			})
		}
	}
	return issues
}

// checkSettingsFieldValue 校验单个字段值，返回空字符串表示合法，否则返回与 theme-kit checkFieldValue 对齐的错误原因。
// isDefault 为 true 时额外施加 theme-settings.schema.json 对 default 的约束（image ≤300 字符、url ≤500 字符且区分大小写协议前缀）。
func checkSettingsFieldValue(field *SettingsField, value any, hasAsset func(rel string) bool, isDefault bool) string {
	switch field.Type {
	case "text", "textarea", "richtext":
		s, ok := value.(string)
		if !ok {
			return "expected string"
		}
		max := settingsTextDefaultMaxLength
		switch field.Type {
		case "textarea":
			max = settingsTextareaDefaultMaxLength
		case "richtext":
			max = settingsRichtextDefaultMaxLength
		}
		if field.MaxLength != nil {
			max = int(*field.MaxLength)
		}
		if utf16Length(s) > max {
			return fmt.Sprintf("longer than maxLength %d", max)
		}
		if containsHTML(s) {
			return "HTML is not allowed"
		}
		if field.Type == "richtext" {
			if badLink := findDisallowedRichTextLink(s); badLink != "" {
				return fmt.Sprintf("richtext link URL %q is not allowed", badLink)
			}
		}
		return ""
	case "boolean":
		if _, ok := value.(bool); !ok {
			return "expected boolean"
		}
		return ""
	case "number":
		n, ok := jsonNumber(value)
		if !ok || !isFinite(n) {
			return "expected number"
		}
		if field.Min != nil && n < *field.Min {
			return "below min " + FormatJSNumber(*field.Min)
		}
		if field.Max != nil && n > *field.Max {
			return "above max " + FormatJSNumber(*field.Max)
		}
		return ""
	case "range":
		n, ok := jsonNumber(value)
		if !ok || !isFinite(n) || n != math.Trunc(n) {
			return "expected integer"
		}
		if field.Min != nil && n < *field.Min {
			return "below min " + FormatJSNumber(*field.Min)
		}
		if field.Max != nil && n > *field.Max {
			return "above max " + FormatJSNumber(*field.Max)
		}
		if field.Step != nil && *field.Step > 0 {
			base := 0.0
			if field.Min != nil {
				base = *field.Min
			}
			ratio := (n - base) / *field.Step
			if math.Abs(ratio-math.Round(ratio)) > 1e-9 {
				return "not aligned to step " + FormatJSNumber(*field.Step)
			}
		}
		return ""
	case "select":
		s, ok := value.(string)
		if !ok {
			return "expected string"
		}
		for _, opt := range field.Options {
			if opt == s {
				return ""
			}
		}
		return fmt.Sprintf("not in options [%s]", strings.Join(field.Options, ", "))
	case "color":
		s, ok := value.(string)
		if !ok || !hexColorRe.MatchString(s) {
			return "expected #RRGGBB color"
		}
		return ""
	case "image":
		s, ok := value.(string)
		if !ok {
			return "expected string path"
		}
		if s == "" {
			return ""
		}
		if isDefault && utf16Length(s) > maxSettingsImageDefaultLength {
			return fmt.Sprintf("longer than maxLength %d", maxSettingsImageDefaultLength)
		}
		if !matchSettingsImage(s, hasAsset) {
			return fmt.Sprintf("image %q not found in package assets", s)
		}
		return ""
	case "url":
		s, ok := value.(string)
		if !ok || !isAllowedURL(s) {
			return "URL must be empty, root-relative, https://, mailto: or tel:"
		}
		if isDefault {
			if utf16Length(s) > maxSettingsURLDefaultLength {
				return fmt.Sprintf("longer than maxLength %d", maxSettingsURLDefaultLength)
			}
			if !urlDefaultPatternRe.MatchString(s) {
				return "URL must be empty, root-relative, https://, mailto: or tel:"
			}
		}
		return ""
	default:
		return fmt.Sprintf("unknown field type %q", field.Type)
	}
}

// containsHTML 移植 theme-kit util.ts containsHtml。
func containsHTML(s string) bool { return containsHTMLRe.MatchString(s) }

// isAllowedURL 移植 theme-kit util.ts isAllowedUrl：
// 空、站内根相对路径（拒绝 //host 与空白/尖括号）、https://、mailto:、tel:。
func isAllowedURL(s string) bool {
	v := strings.TrimFunc(s, isJSSpaceRune)
	if v == "" {
		return true
	}
	if strings.HasPrefix(v, "/") && !strings.HasPrefix(v, "//") && !urlSpaceOrAngleRe.MatchString(v) {
		return true
	}
	return urlHTTPSRe.MatchString(v) || urlMailtoRe.MatchString(v) || urlTelRe.MatchString(v)
}

// findDisallowedRichTextLink 移植 theme-kit util.ts findDisallowedRichTextLink：
// 返回首个 markdown 链接 [label](url) 中不允许的 URL，全部合法返回空串。
func findDisallowedRichTextLink(s string) string {
	for _, match := range richTextLinkRe.FindAllStringSubmatch(s, -1) {
		if !isAllowedURL(match[1]) {
			return match[1]
		}
	}
	return ""
}

// matchSettingsImage 移植 theme-kit validate.ts resolveImageSetting：
// 空串合法；非空值须匹配 IMAGE_SETTING_RE、通过 isSafeRelPath 且不含 ".."；
// 含 "/" 视为主题相对路径，否则在 assets/ 下查找；hasAsset 为 nil 时仅校验路径格式（schema 形状校验用）。
func matchSettingsImage(value string, hasAsset func(rel string) bool) bool {
	if value == "" {
		return true
	}
	if !settingsImageRe.MatchString(value) || !isSafeRelPath(value) || strings.Contains(value, "..") {
		return false
	}
	if hasAsset == nil {
		return true
	}
	candidate := value
	if !strings.Contains(value, "/") {
		candidate = "assets/" + value
	}
	return hasAsset(candidate)
}

// isSafeRelPath 移植 theme-kit util.ts isSafeRelPath：拒绝空串、NUL、反斜杠、绝对路径、盘符前缀、空段、"." 与 ".."。
func isSafeRelPath(p string) bool {
	if p == "" || strings.ContainsRune(p, '\x00') || strings.Contains(p, "\\") {
		return false
	}
	if strings.HasPrefix(p, "/") {
		return false
	}
	if len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// utf16Length 返回字符串的 UTF-16 code unit 长度（与 JavaScript String.prototype.length 一致，用于 maxLength 判定）。
func utf16Length(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func isJSSpaceRune(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' }

func isFinite(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) }

// jsonNumber 把 JSON 解码值/测试构造的数值统一为 float64。
func jsonNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

func sortedAnyKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
