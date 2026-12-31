package domain

import (
	"bytes"
	"encoding/json"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const dynamicSchemaURL = "https://schemas.niceshoply.local/dynamic.json"

// CompileJSONSchema 编译任意 JSON Schema（用于 Manifest data.records[].schema、settingsSchema 与写入校验）。
// 外部 $ref 不受支持（无网络加载）；自包含 schema 可用。
func CompileJSONSchema(schema map[string]any) (*jsonschema.Schema, error) {
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(dynamicSchemaURL, doc); err != nil {
		return nil, err
	}
	return c.Compile(dynamicSchemaURL)
}

// ValidateAgainstSchema 用已编译 JSON Schema 校验任意 JSON 值，返回结构化字段错误。
func ValidateAgainstSchema(sch *jsonschema.Schema, v any) []FieldError {
	if err := sch.Validate(v); err != nil {
		return ValidationErrors(err)
	}
	return nil
}
