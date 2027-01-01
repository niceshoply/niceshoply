// Package domain 包含扩展宿主的纯领域逻辑：Manifest 校验、生命周期状态机、scope 判定、
// PKCE S256、令牌生成/哈希、KV key / collection 校验与配额常量。
package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// FieldError 结构化校验错误（字段路径 + 原因），HTTP 层映射为 VALIDATION_FAILED details。
type FieldError struct {
	Field  string `json:"field,omitempty"`
	Reason string `json:"reason"`
}

// Manifest 是 Plugin Manifest v1 的 Go 表示（仅包含宿主使用的字段；未知字段由 JSON Schema 拒绝）。
type Manifest struct {
	SchemaVersion   string               `json:"schemaVersion"`
	ID              string               `json:"id"`
	Name            string               `json:"name"`
	Description     string               `json:"description"`
	Vendor          string               `json:"vendor"`
	Version         string               `json:"version"`
	License         string               `json:"license"`
	Compatibility   Compatibility        `json:"compatibility"`
	Runtime         Runtime              `json:"runtime"`
	Capabilities    []string             `json:"capabilities"`
	Hooks           []Hook               `json:"hooks,omitempty"`
	Webhooks        []WebhookSpec        `json:"webhooks,omitempty"`
	SettingsSchema  map[string]any       `json:"settingsSchema,omitempty"`
	AdminUI         []AdminUISpec        `json:"adminUi,omitempty"`
	ThemeExtensions []ThemeExtensionSpec `json:"themeExtensions,omitempty"`
	Data            *DataSpec            `json:"data,omitempty"`
	OAuth           *OAuthSpec           `json:"oauth,omitempty"`
	Signature       string               `json:"signature,omitempty"`
	Checksum        string               `json:"checksum,omitempty"`
	Changelog       string               `json:"changelog,omitempty"`
}

// Compatibility 兼容性声明。
type Compatibility struct {
	Niceshoply string `json:"niceshoply"`
	PluginAPI  string `json:"pluginApi"`
}

// Runtime 运行时声明。
type Runtime struct {
	Type        string         `json:"type"`
	Entry       string         `json:"entry"`
	TimeoutMs   *int           `json:"timeoutMs,omitempty"`
	Healthcheck string         `json:"healthcheck,omitempty"`
	Resources   map[string]any `json:"resources,omitempty"`
	Network     []string       `json:"network,omitempty"`
	Limits      map[string]any `json:"limits,omitempty"`
}

// Hook 同步 Hook 声明。
type Hook struct {
	Name      string `json:"name"`
	Mode      string `json:"mode"`
	TimeoutMs *int   `json:"timeoutMs,omitempty"`
	OnFailure string `json:"onFailure,omitempty"`
}

// DataSpec 平台扩展数据 API 声明。
type DataSpec struct {
	KV          bool         `json:"kv"`
	Objects     bool         `json:"objects"`
	Disposition string       `json:"disposition"`
	Records     []RecordSpec `json:"records,omitempty"`
}

// RecordSpec Records collection 声明（含 JSON Schema）。
type RecordSpec struct {
	Collection string         `json:"collection"`
	Schema     map[string]any `json:"schema"`
}

// OAuthSpec Remote App 安装授权声明。
type OAuthSpec struct {
	AuthorizeURL string   `json:"authorizeUrl"`
	TokenURL     string   `json:"tokenUrl"`
	Scopes       []string `json:"scopes"`
}

// EffectiveDisposition 返回卸载时的数据处置策略；未声明 data 时默认 retain。
func (m *Manifest) EffectiveDisposition() string {
	if m == nil || m.Data == nil || m.Data.Disposition == "" {
		return "retain"
	}
	return m.Data.Disposition
}

// RecordSchema 返回 collection 声明的 JSON Schema；未声明返回 false。
func (m *Manifest) RecordSchema(collection string) (map[string]any, bool) {
	if m == nil || m.Data == nil {
		return nil, false
	}
	for _, r := range m.Data.Records {
		if r.Collection == collection {
			return r.Schema, true
		}
	}
	return nil, false
}

var (
	manifestOnce sync.Once
	manifestSch  *jsonschema.Schema
	manifestErr  error
	msgPrinter   = message.NewPrinter(language.English)
)

func compiledManifestSchema() (*jsonschema.Schema, error) {
	manifestOnce.Do(func() {
		doc, err := jsonschema.UnmarshalJSON(strings.NewReader(pluginSchemaV1))
		if err != nil {
			manifestErr = fmt.Errorf("parse embedded plugin schema: %w", err)
			return
		}
		c := jsonschema.NewCompiler()
		if err := c.AddResource(pluginSchemaV1URL, doc); err != nil {
			manifestErr = fmt.Errorf("add embedded plugin schema: %w", err)
			return
		}
		manifestSch, manifestErr = c.Compile(pluginSchemaV1URL)
	})
	return manifestSch, manifestErr
}

// ValidateManifest 按内嵌 plugin.schema.json 与语义规则校验 Manifest。
func ValidateManifest(raw []byte) (*Manifest, []FieldError) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, []FieldError{{Field: "manifest", Reason: "malformed JSON"}}
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return nil, []FieldError{{Field: "manifest", Reason: "must be a JSON object"}}
	}
	sch, err := compiledManifestSchema()
	if err != nil {
		return nil, []FieldError{{Field: "manifest", Reason: "manifest schema unavailable"}}
	}
	if err := sch.Validate(obj); err != nil {
		return nil, ValidationErrors(err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, []FieldError{{Field: "manifest", Reason: "malformed JSON"}}
	}
	if errs := validateManifestSemantics(&m); len(errs) > 0 {
		return nil, errs
	}
	return &m, nil
}

// ValidationErrors 将 jsonschema 校验错误展开为结构化字段错误。
func ValidationErrors(err error) []FieldError {
	ve, ok := err.(*jsonschema.ValidationError)
	if !ok {
		return []FieldError{{Reason: err.Error()}}
	}
	var out []FieldError
	collectValidationErrors(ve, &out)
	if len(out) == 0 {
		out = append(out, FieldError{Reason: ve.Error()})
	}
	return out
}

func collectValidationErrors(ve *jsonschema.ValidationError, out *[]FieldError) {
	if len(ve.Causes) == 0 {
		*out = append(*out, leafError(ve))
		return
	}
	for _, c := range ve.Causes {
		collectValidationErrors(c, out)
	}
}

func leafError(ve *jsonschema.ValidationError) FieldError {
	base := joinInstancePath(ve.InstanceLocation)
	field := base
	switch k := ve.ErrorKind.(type) {
	case *kind.Required:
		if len(k.Missing) > 0 {
			field = joinField(base, k.Missing[0])
		}
	case *kind.AdditionalProperties:
		if len(k.Properties) > 0 {
			field = joinField(base, k.Properties[0])
		}
	}
	return FieldError{Field: field, Reason: ve.ErrorKind.LocalizedString(msgPrinter)}
}

func joinInstancePath(loc []string) string {
	var b strings.Builder
	for _, seg := range loc {
		if isIndexSegment(seg) {
			b.WriteString("[")
			b.WriteString(seg)
			b.WriteString("]")
			continue
		}
		if b.Len() > 0 {
			b.WriteString(".")
		}
		b.WriteString(seg)
	}
	return b.String()
}

func joinField(base, sub string) string {
	if base == "" {
		return sub
	}
	return base + "." + sub
}

func isIndexSegment(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func validateManifestSemantics(m *Manifest) []FieldError {
	var errs []FieldError
	add := func(field, reason string) {
		errs = append(errs, FieldError{Field: field, Reason: reason})
	}
	if !PluginIDPattern.MatchString(m.ID) {
		add("id", "must be a reverse-domain lowercase identifier")
	}
	if !ValidSemVer(m.Version) {
		add("version", "must be a valid SemVer (major.minor.patch)")
	}
	if m.Compatibility.PluginAPI != "1" {
		add("compatibility.pluginApi", "must be \"1\"")
	}
	if err := CheckCompatibilityRange(m.Compatibility.Niceshoply); err != nil {
		add("compatibility.niceshoply", err.Error())
	}
	if err := validateRuntimeEntry(m.Runtime); err != nil {
		add("runtime.entry", err.Error())
	}
	seenCaps := map[string]bool{}
	for i, c := range m.Capabilities {
		if !AllowedCapabilities[c] {
			add(fmt.Sprintf("capabilities[%d]", i), "unknown capability: "+c)
		}
		if seenCaps[c] {
			add(fmt.Sprintf("capabilities[%d]", i), "duplicate capability: "+c)
		}
		seenCaps[c] = true
		if m.Runtime.Type == "wasm" && !WasmCapabilities[c] {
			add(fmt.Sprintf("capabilities[%d]", i), "capability not allowed for wasm runtime: "+c)
		}
	}
	if m.Runtime.Type == "remote" && m.OAuth == nil {
		add("oauth", "required for remote runtime")
	}
	if m.OAuth != nil {
		for i, sc := range m.OAuth.Scopes {
			if strings.TrimSpace(sc) == "" {
				add(fmt.Sprintf("oauth.scopes[%d]", i), "must not be empty")
			}
		}
	}
	if m.Runtime.Type == "remote" && len(m.Hooks) > 0 {
		add("hooks", "remote runtime does not support synchronous hooks")
	}
	seenHooks := map[string]bool{}
	for i, h := range m.Hooks {
		if !HookNames[h.Name] {
			add(fmt.Sprintf("hooks[%d].name", i), "unknown hook name: "+h.Name)
		}
		if seenHooks[h.Name] {
			add(fmt.Sprintf("hooks[%d].name", i), "duplicate hook: "+h.Name)
		}
		seenHooks[h.Name] = true
		if h.Mode != "sync" {
			add(fmt.Sprintf("hooks[%d].mode", i), "must be sync")
		}
	}
	if m.Data != nil {
		seenCollections := map[string]bool{}
		for i, rec := range m.Data.Records {
			if !CollectionPattern.MatchString(rec.Collection) {
				add(fmt.Sprintf("data.records[%d].collection", i), "invalid collection name")
			}
			if seenCollections[rec.Collection] {
				add(fmt.Sprintf("data.records[%d].collection", i), "duplicate collection: "+rec.Collection)
			}
			seenCollections[rec.Collection] = true
			if _, err := CompileJSONSchema(rec.Schema); err != nil {
				add(fmt.Sprintf("data.records[%d].schema", i), "invalid JSON Schema: "+err.Error())
			}
		}
	}
	if m.SettingsSchema != nil {
		if _, err := CompileJSONSchema(m.SettingsSchema); err != nil {
			add("settingsSchema", "invalid JSON Schema: "+err.Error())
		}
	}
	errs = append(errs, validateWebhooksAndAdminUI(m)...)
	errs = append(errs, validateThemeExtensions(m)...)
	return errs
}

func validateRuntimeEntry(rt Runtime) error {
	switch rt.Type {
	case "remote":
		u, err := url.Parse(rt.Entry)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("remote entry must be an absolute https URL")
		}
		return nil
	case "sidecar":
		if strings.TrimSpace(rt.Entry) == "" {
			return fmt.Errorf("sidecar entry must not be empty")
		}
		return nil
	case "wasm":
		if !strings.HasSuffix(rt.Entry, ".wasm") || strings.HasPrefix(rt.Entry, "/") || strings.Contains(rt.Entry, "..") {
			return fmt.Errorf("wasm entry must be a relative .wasm path without '..'")
		}
		return nil
	default:
		return fmt.Errorf("unsupported runtime type: %s", rt.Type)
	}
}
