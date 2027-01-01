package mcp

// 本文件集中定义与契约 YAML inputSchema 逐字段一致的属性构造器与工具注解构造器，
// 避免 12 个工具定义中的 schema 字面量漂移。

// objectSchema 构造 inputSchema：type=object、additionalProperties=false、properties，可选 required。
func objectSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties":           props,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// readOnlyAnnotations 构造只读工具注解：readOnlyHint=true、destructiveHint=false、idempotentHint=true、openWorldHint=false。
func readOnlyAnnotations(title string) ToolAnnotations {
	return ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    true,
		DestructiveHint: false,
		IdempotentHint:  true,
		OpenWorldHint:   false,
	}
}

// writeAnnotations 构造写工具注解：readOnlyHint=false、idempotentHint=false、openWorldHint=false。
func writeAnnotations(title string, destructive bool) ToolAnnotations {
	return ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: destructive,
		IdempotentHint:  false,
		OpenWorldHint:   false,
	}
}

// propCursor 构造 cursor 属性：{type: string, maxLength: 512}。
func propCursor() map[string]any {
	return map[string]any{"type": "string", "maxLength": 512}
}

// propLimit 构造 limit 属性：{type: integer, minimum: 1, maximum: 50, default: 20}。
func propLimit() map[string]any {
	return map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "default": 20}
}

// propUUID 构造 UUID 字符串属性：{type: string, format: uuid}。
func propUUID() map[string]any {
	return map[string]any{"type": "string", "format": "uuid"}
}

// propConfirm 构造写工具确认属性：{type: boolean, const: true}。
func propConfirm() map[string]any {
	return map[string]any{"type": "boolean", "const": true}
}

// propIdempotencyKey 构造幂等键属性：{type: string, minLength: 16, maxLength: 255}。
func propIdempotencyKey() map[string]any {
	return map[string]any{"type": "string", "minLength": 16, "maxLength": 255}
}

// propString 构造有界字符串属性：{type: string, maxLength: max}（max<=0 时不带 maxLength）。
func propString(max int) map[string]any {
	p := map[string]any{"type": "string"}
	if max > 0 {
		p["maxLength"] = max
	}
	return p
}

// propReason 构造原因字符串属性：{type: string, minLength: 1, maxLength: 500}。
func propReason() map[string]any {
	return map[string]any{"type": "string", "minLength": 1, "maxLength": 500}
}
