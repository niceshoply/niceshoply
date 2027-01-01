package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"niceshoply/api/internal/platform/ids"
)

// paramError 表示 JSON-RPC 参数错误（tools/call 参数非法 → -32602），与业务错误（isError 工具结果）区分。
type paramError struct{ msg string }

func (e *paramError) Error() string { return e.msg }

func paramErrorf(format string, args ...any) error {
	return &paramError{msg: fmt.Sprintf(format, args...)}
}

// argObject 为严格解析后的工具 arguments 对象（字段集合已按 inputSchema.properties 白名单过滤）。
type argObject struct {
	fields map[string]json.RawMessage
}

// schemaKeys 提取 inputSchema.properties 的全部字段名（工具参数白名单，与契约定义同源）。
func schemaKeys(schema map[string]any) []string {
	props, _ := schema["properties"].(map[string]any)
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	return keys
}

// parseArgs 将 tools/call 的 arguments 解析为 JSON 对象：
//   - 缺省或 null 视为空对象；
//   - 非对象 → 参数错误；
//   - 未知字段（不在 allowed 内）→ 参数错误（对应契约 additionalProperties: false）。
func parseArgs(raw json.RawMessage, allowed ...string) (*argObject, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return &argObject{fields: map[string]json.RawMessage{}}, nil
	}
	if trimmed[0] != '{' {
		return nil, paramErrorf("arguments 必须是 JSON 对象")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil, paramErrorf("arguments 不是合法的 JSON 对象")
	}
	allow := make(map[string]struct{}, len(allowed))
	for _, k := range allowed {
		allow[k] = struct{}{}
	}
	for k := range fields {
		if _, ok := allow[k]; !ok {
			return nil, paramErrorf("未知参数: %s", k)
		}
	}
	return &argObject{fields: fields}, nil
}

// present 返回字段原始 JSON；required 且缺失 → 参数错误；显式 null 一律视为类型错误（JSON Schema 类型不允许 null）。
func (o *argObject) present(key string, required bool) (json.RawMessage, bool, error) {
	v, ok := o.fields[key]
	if !ok {
		if required {
			return nil, false, paramErrorf("缺少必填参数: %s", key)
		}
		return nil, false, nil
	}
	if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		return nil, false, paramErrorf("参数 %s 不能为 null", key)
	}
	return v, true, nil
}

// str 读取可选/必填字符串，并按 JSON Schema 语义以 Unicode 码点数校验长度区间（minLen<0 / maxLen<0 表示不限）。
func (o *argObject) str(key string, required bool, minLen, maxLen int) (*string, error) {
	v, ok, err := o.present(key, required)
	if err != nil || !ok {
		return nil, err
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return nil, paramErrorf("参数 %s 必须是字符串", key)
	}
	n := utf8.RuneCountInString(s)
	if minLen >= 0 && n < minLen {
		return nil, paramErrorf("参数 %s 长度不能少于 %d 个字符", key, minLen)
	}
	if maxLen >= 0 && n > maxLen {
		return nil, paramErrorf("参数 %s 长度不能超过 %d 个字符", key, maxLen)
	}
	return &s, nil
}

// enum 读取枚举字符串（同时校验类型、必填与取值）。
func (o *argObject) enum(key string, required bool, values ...string) (*string, error) {
	s, err := o.str(key, required, -1, -1)
	if err != nil || s == nil {
		return nil, err
	}
	for _, v := range values {
		if *s == v {
			return s, nil
		}
	}
	return nil, paramErrorf("参数 %s 必须是以下之一: %s", key, strings.Join(values, ", "))
}

// integer 读取整数并校验闭区间 [min, max]（JSON 浮点/字符串/布尔均视为类型错误）。
func (o *argObject) integer(key string, required bool, min, max int) (*int, error) {
	v, ok, err := o.present(key, required)
	if err != nil || !ok {
		return nil, err
	}
	var n int
	if err := json.Unmarshal(v, &n); err != nil {
		return nil, paramErrorf("参数 %s 必须是整数", key)
	}
	if n < min || n > max {
		return nil, paramErrorf("参数 %s 必须在 %d..%d 之间", key, min, max)
	}
	return &n, nil
}

// integer64 读取 int64 整数并校验闭区间 [min, max]（JSON 浮点/字符串/布尔均视为类型错误）。
func (o *argObject) integer64(key string, required bool, min, max int64) (*int64, error) {
	v, ok, err := o.present(key, required)
	if err != nil || !ok {
		return nil, err
	}
	var n int64
	if err := json.Unmarshal(v, &n); err != nil {
		return nil, paramErrorf("参数 %s 必须是整数", key)
	}
	if n < min || n > max {
		return nil, paramErrorf("参数 %s 必须在 %d..%d 之间", key, min, max)
	}
	return &n, nil
}

// boolean 读取可选/必填布尔值；缺省返回 def。
func (o *argObject) boolean(key string, required, def bool) (bool, error) {
	v, ok, err := o.present(key, required)
	if err != nil || !ok {
		return def, err
	}
	var b bool
	if err := json.Unmarshal(v, &b); err != nil {
		return false, paramErrorf("参数 %s 必须是布尔值", key)
	}
	return b, nil
}

// confirmFlag 读取写工具的 confirm 参数：
//   - 缺失 → (false, nil)，由调用方返回 CONFIRMATION_REQUIRED；
//   - false → (false, nil)；
//   - 非布尔值（含 null）→ 参数错误（-32602）。
func (o *argObject) confirmFlag() (bool, error) {
	v, ok := o.fields["confirm"]
	if !ok {
		return false, nil
	}
	if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		return false, paramErrorf("参数 confirm 必须是布尔值")
	}
	var b bool
	if err := json.Unmarshal(v, &b); err != nil {
		return false, paramErrorf("参数 confirm 必须是布尔值")
	}
	return b, nil
}

// uuid 读取必填/可选 UUID 字符串并返回小写规范形式（与既有 HTTP 路径参数校验一致）。
func (o *argObject) uuid(key string, required bool) (string, error) {
	s, err := o.str(key, required, -1, -1)
	if err != nil || s == nil {
		return "", err
	}
	id := ids.Normalize(*s)
	if id == "" {
		return "", paramErrorf("参数 %s 必须是合法的 UUID", key)
	}
	return id, nil
}

// uuidArray 读取可选的 UUID 字符串数组并返回小写规范形式（对应 inputSchema items.format=uuid）。
func (o *argObject) uuidArray(key string, required bool, maxItems int) ([]string, error) {
	v, ok, err := o.present(key, required)
	if err != nil || !ok {
		return nil, err
	}
	trimmed := bytes.TrimSpace(v)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, paramErrorf("参数 %s 必须是字符串数组", key)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, paramErrorf("参数 %s 必须是字符串数组", key)
	}
	if maxItems >= 0 && len(items) > maxItems {
		return nil, paramErrorf("参数 %s 最多允许 %d 项", key, maxItems)
	}
	out := make([]string, 0, len(items))
	for i, raw := range items {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nil, paramErrorf("参数 %s[%d] 必须是字符串", key, i)
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, paramErrorf("参数 %s[%d] 必须是字符串", key, i)
		}
		id := ids.Normalize(s)
		if id == "" {
			return nil, paramErrorf("参数 %s[%d] 必须是合法的 UUID", key, i)
		}
		out = append(out, id)
	}
	return out, nil
}

// readCursor 读取可选 cursor（≤512 字符，去首尾空白；与既有 HTTP QueryTrim 语义一致）。
func readCursor(obj *argObject) (string, error) {
	s, err := obj.str("cursor", false, -1, 512)
	if err != nil || s == nil {
		return "", err
	}
	return strings.TrimSpace(*s), nil
}

// readLimit 读取可选 limit（1..50，缺省 20；与契约 inputSchema 一致）。
func readLimit(obj *argObject) (int, error) {
	n, err := obj.integer("limit", false, 1, 50)
	if err != nil {
		return 0, err
	}
	if n == nil {
		return 20, nil
	}
	return *n, nil
}

// readIdempotencyKey 读取可选 idempotency_key（16..255 字符）：
//   - 提供时去除首尾空白后作为幂等键复用 platform.idempotency_keys；
//   - 未提供时每次调用生成新的 UUIDv7 幂等键（不跨调用去重）。
func readIdempotencyKey(obj *argObject) (string, error) {
	s, err := obj.str("idempotency_key", false, 16, 255)
	if err != nil || s == nil {
		if err != nil {
			return "", err
		}
		return ids.New(), nil
	}
	key := strings.TrimSpace(*s)
	if n := utf8.RuneCountInString(key); n < 16 || n > 255 {
		return "", paramErrorf("参数 idempotency_key 长度必须在 16..255 个字符之间")
	}
	return key, nil
}
