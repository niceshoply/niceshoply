// spec: UC-EXT-001, UC-EXT-006
package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func mustManifestMap(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("unmarshal manifest fixture: %v", err)
	}
	return m
}

func remoteManifestJSON() string {
	return `{
		"schemaVersion": "1",
		"id": "com.example.epay",
		"name": "Example Pay",
		"description": "Example remote payment app",
		"vendor": "Example Inc",
		"version": "1.2.3",
		"license": "MIT",
		"compatibility": {"niceshoply": ">=1.0.0 <2.0.0", "pluginApi": "1"},
		"runtime": {"type": "remote", "entry": "https://app.example.com/", "timeoutMs": 5000},
		"capabilities": ["storage:kv", "storage:records"],
		"oauth": {
			"authorizeUrl": "https://app.example.com/oauth/authorize",
			"tokenUrl": "https://app.example.com/oauth/token",
			"scopes": ["storage:kv", "storage:records"]
		},
		"data": {
			"kv": true,
			"disposition": "delete",
			"records": [
				{
					"collection": "notes",
					"schema": {
						"type": "object",
						"required": ["title"],
						"additionalProperties": false,
						"properties": {
							"title": {"type": "string", "minLength": 1, "maxLength": 80},
							"qty": {"type": "integer", "minimum": 1}
						}
					}
				}
			]
		}
	}`
}

func sidecarManifestJSON() string {
	return `{
		"schemaVersion": "1",
		"id": "com.example.sidecar",
		"name": "Example Sidecar",
		"description": "Sidecar runtime plugin",
		"vendor": "Example Inc",
		"version": "0.1.0",
		"license": "MIT",
		"compatibility": {"niceshoply": "^1.0.0", "pluginApi": "1"},
		"runtime": {
			"type": "sidecar",
			"entry": "registry.example.com/sidecar:0.1.0",
			"healthcheck": "/healthz",
			"timeoutMs": 1500
		},
		"capabilities": ["orders:read", "network:connector"],
		"hooks": [{"name": "checkout.fee", "mode": "sync", "timeoutMs": 300, "onFailure": "use_default"}]
	}`
}

func wasmManifestJSON() string {
	return `{
		"schemaVersion": "1",
		"id": "com.example.wasmfee",
		"name": "Wasm Fee",
		"description": "WASM checkout fee rule",
		"vendor": "Example Inc",
		"version": "1.0.0",
		"license": "Apache-2.0",
		"compatibility": {"niceshoply": "~1.0.0", "pluginApi": "1"},
		"runtime": {"type": "wasm", "entry": "rules/fee.wasm", "timeoutMs": 50},
		"capabilities": ["checkout:fee", "catalog:read"],
		"hooks": [{"name": "checkout.fee", "mode": "sync"}]
	}`
}

func TestValidateManifestAcceptsValidRuntimes(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"remote", remoteManifestJSON(), "remote"},
		{"sidecar", sidecarManifestJSON(), "sidecar"},
		{"wasm", wasmManifestJSON(), "wasm"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, errs := ValidateManifest([]byte(tc.raw))
			if len(errs) != 0 {
				t.Fatalf("expected valid manifest, got errors: %+v", errs)
			}
			if m == nil || m.Runtime.Type != tc.want {
				t.Fatalf("expected runtime type %q, got %+v", tc.want, m)
			}
		})
	}
}

func TestValidateManifestRemoteEffectiveDispositionAndRecords(t *testing.T) {
	m, errs := ValidateManifest([]byte(remoteManifestJSON()))
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %+v", errs)
	}
	if m.EffectiveDisposition() != "delete" {
		t.Fatalf("expected delete disposition, got %q", m.EffectiveDisposition())
	}
	if _, ok := m.RecordSchema("notes"); !ok {
		t.Fatalf("expected notes record schema to be declared")
	}
	if _, ok := m.RecordSchema("missing"); ok {
		t.Fatalf("unexpected undeclared collection")
	}

	// 未声明 data 时默认 retain。
	m2, errs := ValidateManifest([]byte(sidecarManifestJSON()))
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %+v", errs)
	}
	if m2.EffectiveDisposition() != "retain" {
		t.Fatalf("expected default retain disposition, got %q", m2.EffectiveDisposition())
	}
}

func TestValidateManifestRejectsInvalid(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(m map[string]any)
		want   string // 期望错误字段路径（空表示只要求有错误）
	}{
		{"missing name", func(m map[string]any) { delete(m, "name") }, "name"},
		{"unknown top-level field", func(m map[string]any) { m["unknownField"] = true }, "unknownField"},
		{"schemaVersion wrong", func(m map[string]any) { m["schemaVersion"] = "2" }, ""},
		{"invalid id", func(m map[string]any) { m["id"] = "NotAReverseDomain" }, "id"},
		{"id without dot", func(m map[string]any) { m["id"] = "nodot" }, "id"},
		{"invalid version", func(m map[string]any) { m["version"] = "1.0" }, "version"},
		{"unknown capability", func(m map[string]any) { m["capabilities"] = []any{"storage:sql"} }, ""},
		{"duplicate capability", func(m map[string]any) { m["capabilities"] = []any{"storage:kv", "storage:kv"} }, ""},
		{"invalid runtime type", func(m map[string]any) { m["runtime"] = map[string]any{"type": "zip", "entry": "x"} }, ""},
		{"remote entry not https", func(m map[string]any) {
			m["runtime"] = map[string]any{"type": "remote", "entry": "http://app.example.com/"}
		}, ""},
		{"remote without oauth", func(m map[string]any) { delete(m, "oauth") }, "oauth"},
		{"remote with hooks", func(m map[string]any) {
			m["hooks"] = []any{map[string]any{"name": "checkout.fee", "mode": "sync"}}
		}, ""},
		{"pluginApi not 1", func(m map[string]any) {
			m["compatibility"] = map[string]any{"niceshoply": ">=1.0.0 <2.0.0", "pluginApi": "2"}
		}, ""},
		{"compat range excludes current", func(m map[string]any) {
			m["compatibility"] = map[string]any{"niceshoply": ">=2.0.0", "pluginApi": "1"}
		}, "compatibility.niceshoply"},
		{"compat range includes next major", func(m map[string]any) {
			m["compatibility"] = map[string]any{"niceshoply": ">=1.0.0", "pluginApi": "1"}
		}, "compatibility.niceshoply"},
		{"compat range invalid syntax", func(m map[string]any) {
			m["compatibility"] = map[string]any{"niceshoply": "not-a-range", "pluginApi": "1"}
		}, "compatibility.niceshoply"},
		{"unknown hook name", func(m map[string]any) {
			m["runtime"] = map[string]any{"type": "sidecar", "entry": "svc:1"}
			m["hooks"] = []any{map[string]any{"name": "checkout.hack", "mode": "sync"}}
		}, ""},
		{"wasm forbidden capability", func(m map[string]any) {
			m["runtime"] = map[string]any{"type": "wasm", "entry": "rules/fee.wasm"}
			m["capabilities"] = []any{"storage:kv"}
		}, ""},
		{"wasm path traversal entry", func(m map[string]any) {
			m["runtime"] = map[string]any{"type": "wasm", "entry": "../evil.wasm"}
		}, ""},
		{"sidecar with oauth", func(m map[string]any) {
			m["runtime"] = map[string]any{"type": "sidecar", "entry": "svc:1"}
			m["oauth"] = map[string]any{
				"authorizeUrl": "https://app.example.com/a",
				"tokenUrl":     "https://app.example.com/t",
				"scopes":       []any{"storage:kv"},
			}
		}, ""},
		{"sidecar with webhooks", func(m map[string]any) {
			m["runtime"] = map[string]any{"type": "sidecar", "entry": "svc:1"}
			m["webhooks"] = []any{map[string]any{"topic": "order.created", "eventVersion": "1", "path": "/hook"}}
		}, ""},
		{"invalid records schema", func(m map[string]any) {
			m["data"] = map[string]any{
				"disposition": "retain",
				"records": []any{map[string]any{
					"collection": "notes",
					"schema":     map[string]any{"type": "not-a-json-type"},
				}},
			}
		}, ""},
		{"invalid settings schema", func(m map[string]any) {
			m["settingsSchema"] = map[string]any{"type": map[string]any{"bad": true}}
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := mustManifestMap(t, remoteManifestJSON())
			if strings.HasPrefix(tc.name, "sidecar") {
				m = mustManifestMap(t, sidecarManifestJSON())
			}
			tc.mutate(m)
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatalf("marshal mutated manifest: %v", err)
			}
			_, errs := ValidateManifest(raw)
			if len(errs) == 0 {
				t.Fatalf("expected validation errors for case %q", tc.name)
			}
			if tc.want != "" {
				found := false
				for _, e := range errs {
					if e.Field == tc.want || strings.HasPrefix(e.Field, tc.want+".") || strings.HasPrefix(e.Field, tc.want+"[") {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected error field %q, got %+v", tc.want, errs)
				}
			}
			for _, e := range errs {
				if strings.TrimSpace(e.Reason) == "" {
					t.Fatalf("error reason must not be empty: %+v", e)
				}
			}
		})
	}
}

func TestValidateManifestRejectsMalformedInput(t *testing.T) {
	if _, errs := ValidateManifest([]byte("{not json")); len(errs) == 0 {
		t.Fatalf("expected error for malformed JSON")
	}
	if _, errs := ValidateManifest([]byte(`[]`)); len(errs) == 0 {
		t.Fatalf("expected error for non-object manifest")
	}
	if _, errs := ValidateManifest(nil); len(errs) == 0 {
		t.Fatalf("expected error for empty manifest")
	}
}

func TestEmbeddedPluginSchemaChecksum(t *testing.T) {
	sum := sha256.Sum256([]byte(pluginSchemaV1))
	got := hex.EncodeToString(sum[:])
	if got != pluginSchemaV1SHA256 {
		t.Fatalf("embedded plugin schema sha256 mismatch: got %s want %s (同步更新 plugin_schema.go 与 pluginSchemaV1SHA256)", got, pluginSchemaV1SHA256)
	}
	if !strings.Contains(pluginSchemaV1, `"$id": "https://contracts.niceshoply.dev/manifests/plugin.schema.json"`) {
		t.Fatalf("embedded plugin schema missing expected $id")
	}
}

func TestSemVerAndCompatibilityRange(t *testing.T) {
	valid := []string{"0.0.0", "1.0.0", "1.2.3", "1.0.0-alpha.1", "1.0.0+build.5"}
	for _, v := range valid {
		if !ValidSemVer(v) {
			t.Errorf("expected valid semver: %q", v)
		}
	}
	invalid := []string{"", "1", "1.0", "01.0.0", "1.0.0.0", "v1.0.0", "1.0.x"}
	for _, v := range invalid {
		if ValidSemVer(v) {
			t.Errorf("expected invalid semver: %q", v)
		}
	}

	accepted := []string{">=1.0.0 <2.0.0", "^1.0.0", "~1.0.0", ">=1.0.0, <2.0.0", "<2.0.0", "1.0.0"}
	for _, rng := range accepted {
		if err := CheckCompatibilityRange(rng); err != nil {
			t.Errorf("expected range %q accepted: %v", rng, err)
		}
	}
	rejected := []string{"", ">=2.0.0", "^2.0.0", "^1.1.0", ">=1.0.0", "<1.0.0", "bogus"}
	for _, rng := range rejected {
		if err := CheckCompatibilityRange(rng); err == nil {
			t.Errorf("expected range %q rejected", rng)
		}
	}
}

func TestRecordJSONSchemaValidation(t *testing.T) {
	m, errs := ValidateManifest([]byte(remoteManifestJSON()))
	if len(errs) != 0 {
		t.Fatalf("unexpected manifest errors: %+v", errs)
	}
	schemaMap, ok := m.RecordSchema("notes")
	if !ok {
		t.Fatalf("notes collection not declared")
	}
	sch, err := CompileJSONSchema(schemaMap)
	if err != nil {
		t.Fatalf("compile record schema: %v", err)
	}

	valid := map[string]any{"title": "hello", "qty": float64(2)}
	if verrs := ValidateAgainstSchema(sch, valid); len(verrs) != 0 {
		t.Fatalf("expected valid record, got %+v", verrs)
	}
	missingTitle := map[string]any{"qty": float64(1)}
	if verrs := ValidateAgainstSchema(sch, missingTitle); len(verrs) == 0 {
		t.Fatalf("expected missing required title to fail")
	}
	unknownProp := map[string]any{"title": "hello", "extra": true}
	if verrs := ValidateAgainstSchema(sch, unknownProp); len(verrs) == 0 {
		t.Fatalf("expected additional property to fail")
	}
	wrongType := map[string]any{"title": "hello", "qty": "two"}
	if verrs := ValidateAgainstSchema(sch, wrongType); len(verrs) == 0 {
		t.Fatalf("expected wrong type to fail")
	}
	nonInteger := map[string]any{"title": "hello", "qty": float64(1.5)}
	if verrs := ValidateAgainstSchema(sch, nonInteger); len(verrs) == 0 {
		t.Fatalf("expected non-integer qty to fail")
	}
	tooSmall := map[string]any{"title": "hello", "qty": float64(0)}
	if verrs := ValidateAgainstSchema(sch, tooSmall); len(verrs) == 0 {
		t.Fatalf("expected qty < minimum to fail")
	}
	emptyTitle := map[string]any{"title": "", "qty": float64(1)}
	if verrs := ValidateAgainstSchema(sch, emptyTitle); len(verrs) == 0 {
		t.Fatalf("expected empty title to fail minLength")
	}
}
