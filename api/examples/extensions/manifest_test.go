// spec: UC-EXT-048

package extensions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"niceshoply/api/internal/extension/domain"
)

func readManifestFile(t *testing.T, rel string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return raw
}

// UC：两个示例的 plugin.json 均通过 domain.ValidateManifest（内嵌 plugin.schema.json + 语义规则），
// 且关键字段与示例代码/契约一致。
func TestExampleManifestsValid(t *testing.T) {
	t.Run("remote-notify", func(t *testing.T) {
		raw := readManifestFile(t, "remote-notify/plugin.json")
		m, errs := domain.ValidateManifest(raw)
		if len(errs) != 0 {
			t.Fatalf("remote-notify manifest invalid: %+v", errs)
		}
		if m.ID != "com.example.remote-notify" || m.Version != "1.0.0" {
			t.Fatalf("unexpected id/version: %s %s", m.ID, m.Version)
		}
		if m.Compatibility.Niceshoply != ">=1.0.0 <2.0.0" || m.Compatibility.PluginAPI != "1" {
			t.Fatalf("unexpected compatibility: %+v", m.Compatibility)
		}
		if m.Runtime.Type != "remote" || m.Runtime.Entry != "https://remote-notify.example.com/" {
			t.Fatalf("unexpected runtime: %+v", m.Runtime)
		}
		if m.OAuth == nil {
			t.Fatal("remote manifest must declare oauth")
		}
		if m.OAuth.AuthorizeURL == "" || m.OAuth.TokenURL == "" || len(m.OAuth.Scopes) != 3 {
			t.Fatalf("unexpected oauth: %+v", m.OAuth)
		}
		wantCaps := map[string]bool{"storage:kv": true, "storage:records": true, "webhooks:subscribe": true}
		if len(m.Capabilities) != len(wantCaps) {
			t.Fatalf("capabilities = %v, want %v", m.Capabilities, wantCaps)
		}
		for _, c := range m.Capabilities {
			if !wantCaps[c] {
				t.Fatalf("unexpected capability %q", c)
			}
		}
		if len(m.Webhooks) != 1 || m.Webhooks[0].Topic != "order.paid" || m.Webhooks[0].EventVersion != "1" || m.Webhooks[0].Path != "/webhooks/order-paid" {
			t.Fatalf("unexpected webhooks: %+v", m.Webhooks)
		}
		if m.Data == nil || !m.Data.KV || m.Data.Disposition != "delete" {
			t.Fatalf("unexpected data spec: %+v", m.Data)
		}
		sch, ok := m.RecordSchema("notification_log")
		if !ok {
			t.Fatal("data.records missing collection notification_log")
		}
		req, _ := sch["required"].([]any)
		wantReq := map[string]bool{"event_id": true, "event_type": true, "order_id": true, "sent_at": true}
		if len(req) != len(wantReq) {
			t.Fatalf("notification_log required = %v, want %v", req, wantReq)
		}
		for _, r := range req {
			if !wantReq[r.(string)] {
				t.Fatalf("unexpected required field %v", r)
			}
		}
		// 与示例 handler 常量保持一致。
		if m.Webhooks[0].Path != "/webhooks/order-paid" {
			t.Fatalf("webhook path drifted from handler.WebhookPath")
		}
	})

	t.Run("sidecar-fee", func(t *testing.T) {
		raw := readManifestFile(t, "sidecar-fee/plugin.json")
		m, errs := domain.ValidateManifest(raw)
		if len(errs) != 0 {
			t.Fatalf("sidecar-fee manifest invalid: %+v", errs)
		}
		if m.ID != "com.example.sidecar-fee" || m.Version != "1.0.0" {
			t.Fatalf("unexpected id/version: %s %s", m.ID, m.Version)
		}
		if m.Runtime.Type != "sidecar" || m.Runtime.Entry != "registry.example.com/example-sidecar-fee:1.0.0" || m.Runtime.Healthcheck != "/healthz" {
			t.Fatalf("unexpected runtime: %+v", m.Runtime)
		}
		if len(m.Capabilities) != 1 || m.Capabilities[0] != "checkout:fee" {
			t.Fatalf("unexpected capabilities: %v", m.Capabilities)
		}
		if len(m.Hooks) != 1 {
			t.Fatalf("hooks = %+v, want exactly 1", m.Hooks)
		}
		h := m.Hooks[0]
		if h.Name != "checkout.fee" || h.Mode != "sync" || h.OnFailure != "use_default" || h.TimeoutMs == nil || *h.TimeoutMs != 200 {
			t.Fatalf("unexpected hook declaration: %+v", h)
		}
		if m.OAuth != nil || len(m.Webhooks) != 0 {
			t.Fatalf("sidecar manifest must not declare oauth/webhooks: oauth=%v webhooks=%v", m.OAuth, m.Webhooks)
		}
	})
}

// UC：示例 Manifest 的负例变异必须被 ValidateManifest 拒绝（证明校验规则确实生效）。
func TestExampleManifestsRejectInvalidMutations(t *testing.T) {
	loadMap := func(t *testing.T, rel string) map[string]any {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal(readManifestFile(t, rel), &m); err != nil {
			t.Fatalf("unmarshal %s: %v", rel, err)
		}
		return m
	}
	marshal := func(t *testing.T, m map[string]any) []byte {
		t.Helper()
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("marshal mutated manifest: %v", err)
		}
		return raw
	}
	if _, errs := domain.ValidateManifest(marshal(t, loadMap(t, "remote-notify/plugin.json"))); len(errs) != 0 {
		t.Fatalf("baseline remote-notify manifest should be valid, got %+v", errs)
	}

	t.Run("remote_missing_oauth", func(t *testing.T) {
		m := loadMap(t, "remote-notify/plugin.json")
		delete(m, "oauth")
		if _, errs := domain.ValidateManifest(marshal(t, m)); len(errs) == 0 {
			t.Fatal("remote manifest without oauth must be rejected")
		}
	})
	t.Run("remote_unsafe_webhook_path", func(t *testing.T) {
		m := loadMap(t, "remote-notify/plugin.json")
		wh := m["webhooks"].([]any)
		wh[0].(map[string]any)["path"] = "/webhooks/../admin"
		if _, errs := domain.ValidateManifest(marshal(t, m)); len(errs) == 0 {
			t.Fatal("webhook path with '..' must be rejected")
		}
	})
	t.Run("remote_webhook_without_capability", func(t *testing.T) {
		m := loadMap(t, "remote-notify/plugin.json")
		m["capabilities"] = []any{"storage:kv", "storage:records"}
		if _, errs := domain.ValidateManifest(marshal(t, m)); len(errs) == 0 {
			t.Fatal("webhooks without webhooks:subscribe capability must be rejected")
		}
	})
	t.Run("sidecar_relative_healthcheck", func(t *testing.T) {
		m := loadMap(t, "sidecar-fee/plugin.json")
		rt := m["runtime"].(map[string]any)
		rt["healthcheck"] = "healthz"
		if _, errs := domain.ValidateManifest(marshal(t, m)); len(errs) == 0 {
			t.Fatal("sidecar healthcheck without leading slash must be rejected")
		}
	})
	t.Run("sidecar_unknown_hook", func(t *testing.T) {
		m := loadMap(t, "sidecar-fee/plugin.json")
		hooks := m["hooks"].([]any)
		hooks[0].(map[string]any)["name"] = "checkout.unknown"
		if _, errs := domain.ValidateManifest(marshal(t, m)); len(errs) == 0 {
			t.Fatal("unknown hook name must be rejected")
		}
	})
	t.Run("sidecar_hook_timeout_out_of_range", func(t *testing.T) {
		m := loadMap(t, "sidecar-fee/plugin.json")
		hooks := m["hooks"].([]any)
		hooks[0].(map[string]any)["timeoutMs"] = 5000
		if _, errs := domain.ValidateManifest(marshal(t, m)); len(errs) == 0 {
			t.Fatal("hook timeoutMs > 2000 must be rejected")
		}
	})
}
