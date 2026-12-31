// spec: UC-EXT-012, UC-EXT-014, UC-EXT-016
package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func webhookTestManifest(t *testing.T) map[string]any {
	t.Helper()
	m := mustManifestMap(t, remoteManifestJSON())
	m["capabilities"] = []any{"storage:kv", "storage:records", "webhooks:subscribe", "admin:slot"}
	m["oauth"] = map[string]any{
		"authorizeUrl": "https://app.example.com/oauth/authorize",
		"tokenUrl":     "https://app.example.com/oauth/token",
		"scopes":       []any{"storage:kv", "storage:records", "webhooks:subscribe", "admin:slot"},
	}
	m["webhooks"] = []any{
		map[string]any{"topic": "order.paid", "eventVersion": "1", "path": "/webhooks/order-paid"},
	}
	m["adminUi"] = []any{
		map[string]any{"slot": "order.details.card", "entry": "https://app.example.com/admin/order-card"},
	}
	return m
}

func validateMap(t *testing.T, m map[string]any) (*Manifest, []FieldError) {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	return ValidateManifest(raw)
}

func hasFieldError(errs []FieldError, field string) bool {
	for _, e := range errs {
		if e.Field == field {
			return true
		}
	}
	return false
}

func TestWebhookManifestValidationRules(t *testing.T) {
	t.Run("valid webhooks manifest", func(t *testing.T) {
		m, errs := validateMap(t, webhookTestManifest(t))
		if len(errs) != 0 {
			t.Fatalf("expected valid manifest, got %+v", errs)
		}
		if len(m.Webhooks) != 1 || m.Webhooks[0].Topic != "order.paid" || m.Webhooks[0].Path != "/webhooks/order-paid" {
			t.Fatalf("unexpected webhooks parsed: %+v", m.Webhooks)
		}
	})
	t.Run("unknown topic rejected", func(t *testing.T) {
		m := webhookTestManifest(t)
		m["webhooks"] = []any{map[string]any{"topic": "order.refunded", "eventVersion": "1", "path": "/hook"}}
		_, errs := validateMap(t, m)
		if !hasFieldError(errs, "webhooks[0].topic") {
			t.Fatalf("expected webhooks[0].topic error, got %+v", errs)
		}
	})
	t.Run("unsupported event version rejected", func(t *testing.T) {
		m := webhookTestManifest(t)
		m["webhooks"] = []any{map[string]any{"topic": "order.paid", "eventVersion": "2", "path": "/hook"}}
		_, errs := validateMap(t, m)
		if !hasFieldError(errs, "webhooks[0].eventVersion") {
			t.Fatalf("expected webhooks[0].eventVersion error, got %+v", errs)
		}
	})
	t.Run("unsafe paths rejected", func(t *testing.T) {
		for _, p := range []string{"/../etc/passwd", "/webhooks/../x", "/a//b", "/hook?x=1", "/hook#frag", "/"} {
			m := webhookTestManifest(t)
			m["webhooks"] = []any{map[string]any{"topic": "order.paid", "eventVersion": "1", "path": p}}
			_, errs := validateMap(t, m)
			if !hasFieldError(errs, "webhooks[0].path") {
				t.Fatalf("expected webhooks[0].path error for %q, got %+v", p, errs)
			}
		}
	})
	t.Run("missing webhooks:subscribe capability rejected", func(t *testing.T) {
		m := webhookTestManifest(t)
		m["capabilities"] = []any{"storage:kv", "storage:records"}
		_, errs := validateMap(t, m)
		if !hasFieldError(errs, "webhooks") {
			t.Fatalf("expected webhooks capability error, got %+v", errs)
		}
	})
	t.Run("duplicate topic rejected", func(t *testing.T) {
		m := webhookTestManifest(t)
		m["webhooks"] = []any{
			map[string]any{"topic": "order.paid", "eventVersion": "1", "path": "/a"},
			map[string]any{"topic": "order.paid", "eventVersion": "1", "path": "/b"},
		}
		_, errs := validateMap(t, m)
		if !hasFieldError(errs, "webhooks[1].topic") {
			t.Fatalf("expected webhooks[1].topic duplicate error, got %+v", errs)
		}
	})
	t.Run("sidecar cannot declare webhooks", func(t *testing.T) {
		m := mustManifestMap(t, sidecarManifestJSON())
		m["webhooks"] = []any{map[string]any{"topic": "order.paid", "eventVersion": "1", "path": "/hook"}}
		_, errs := validateMap(t, m)
		if len(errs) == 0 {
			t.Fatalf("expected sidecar webhooks to be rejected")
		}
	})
}

func TestAdminUIManifestValidationRules(t *testing.T) {
	t.Run("valid adminUi manifest", func(t *testing.T) {
		m, errs := validateMap(t, webhookTestManifest(t))
		if len(errs) != 0 {
			t.Fatalf("expected valid manifest, got %+v", errs)
		}
		spec, ok := m.AdminSlotEntry("order.details.card")
		if !ok || spec.Entry != "https://app.example.com/admin/order-card" {
			t.Fatalf("unexpected adminUi parsed: %+v", m.AdminUI)
		}
		if _, ok := m.AdminSlotEntry("settings.page"); ok {
			t.Fatalf("unexpected slot match for settings.page")
		}
	})
	t.Run("missing admin:slot capability rejected", func(t *testing.T) {
		m := webhookTestManifest(t)
		m["capabilities"] = []any{"storage:kv", "storage:records", "webhooks:subscribe"}
		_, errs := validateMap(t, m)
		if !hasFieldError(errs, "adminUi") {
			t.Fatalf("expected adminUi capability error, got %+v", errs)
		}
	})
	t.Run("duplicate slot rejected", func(t *testing.T) {
		m := webhookTestManifest(t)
		m["adminUi"] = []any{
			map[string]any{"slot": "order.details.card", "entry": "https://app.example.com/a"},
			map[string]any{"slot": "order.details.card", "entry": "https://app.example.com/b"},
		}
		_, errs := validateMap(t, m)
		if !hasFieldError(errs, "adminUi[1].slot") {
			t.Fatalf("expected adminUi[1].slot duplicate error, got %+v", errs)
		}
	})
	t.Run("non https entry rejected", func(t *testing.T) {
		m := webhookTestManifest(t)
		m["adminUi"] = []any{
			map[string]any{"slot": "order.details.card", "entry": "http://app.example.com/a"},
		}
		_, errs := validateMap(t, m)
		if !hasFieldError(errs, "adminUi[0].entry") {
			t.Fatalf("expected adminUi[0].entry error, got %+v", errs)
		}
	})
	t.Run("unknown slot rejected", func(t *testing.T) {
		m := webhookTestManifest(t)
		m["adminUi"] = []any{
			map[string]any{"slot": "cart.footer", "entry": "https://app.example.com/a"},
		}
		_, errs := validateMap(t, m)
		if !hasFieldError(errs, "adminUi[0].slot") {
			t.Fatalf("expected adminUi[0].slot error, got %+v", errs)
		}
	})
	t.Run("capability without adminUi is allowed", func(t *testing.T) {
		m := webhookTestManifest(t)
		delete(m, "adminUi")
		if _, errs := validateMap(t, m); len(errs) != 0 {
			t.Fatalf("expected manifest without adminUi to be valid, got %+v", errs)
		}
	})
}

func TestWebhookURLJoinAndSecret(t *testing.T) {
	cases := []struct {
		entry, path, want string
	}{
		{"https://app.example.com/", "/webhooks/order-paid", "https://app.example.com/webhooks/order-paid"},
		{"https://app.example.com", "/webhooks/order-paid", "https://app.example.com/webhooks/order-paid"},
		{"https://app.example.com/base/", "/hook", "https://app.example.com/base/hook"},
		{"https://app.example.com:8443/", "/hook/v1", "https://app.example.com:8443/hook/v1"},
	}
	for _, tc := range cases {
		got, err := JoinWebhookURL(tc.entry, tc.path)
		if err != nil {
			t.Fatalf("JoinWebhookURL(%q, %q) unexpected error: %v", tc.entry, tc.path, err)
		}
		if got != tc.want {
			t.Fatalf("JoinWebhookURL(%q, %q) = %q, want %q", tc.entry, tc.path, got, tc.want)
		}
	}
	if _, err := JoinWebhookURL("http://app.example.com", "/hook"); err == nil {
		t.Fatalf("expected http entry to be rejected")
	}
	if _, err := JoinWebhookURL("https://app.example.com?x=1", "/hook"); err == nil {
		t.Fatalf("expected entry with query to be rejected")
	}
	if _, err := JoinWebhookURL("https://app.example.com", "hook"); err == nil {
		t.Fatalf("expected path without leading slash to be rejected")
	}
	if _, err := JoinWebhookURL("https://app.example.com", "/a/../b"); err == nil {
		t.Fatalf("expected path with .. to be rejected")
	}
	if err := ValidateWebhookPath("/webhooks/order-paid"); err != nil {
		t.Fatalf("expected safe path to be valid: %v", err)
	}
	if err := ValidateWebhookPath("/" + strings.Repeat("a", WebhookPathMaxLen)); err == nil {
		t.Fatalf("expected overlong path to be rejected")
	}

	sec1, sec2 := GenerateWebhookSecret(), GenerateWebhookSecret()
	if !strings.HasPrefix(sec1, WebhookSecretPrefix) {
		t.Fatalf("secret missing prefix: %q", sec1)
	}
	if len(sec1) != len(WebhookSecretPrefix)+64 {
		t.Fatalf("secret should be prefix + 32 bytes hex, got len=%d", len(sec1))
	}
	if _, err := hex.DecodeString(strings.TrimPrefix(sec1, WebhookSecretPrefix)); err != nil {
		t.Fatalf("secret body is not hex: %v", err)
	}
	if sec1 == sec2 {
		t.Fatalf("expected random secrets to differ")
	}
}

func TestSlotSessionTokenAndValidation(t *testing.T) {
	for _, slot := range []string{SlotOrderDetailsCard, SlotProductDetailsCard, SlotOrdersIndexBulk, SlotSettingsPage} {
		if !ValidAdminSlot(slot) {
			t.Fatalf("expected slot %q to be valid", slot)
		}
	}
	if ValidAdminSlot("cart.footer") || ValidAdminSlot("") {
		t.Fatalf("expected unknown slot to be invalid")
	}
	if err := ValidateSlotResourceID("0f8fad5b-d9cb-469f-a165-70867728950e"); err != nil {
		t.Fatalf("expected uuid resource_id to be valid: %v", err)
	}
	for _, bad := range []string{"", strings.Repeat("x", SlotResourceIDMaxLen+1), " abc", "abc ", "a b", "a\tb", "a\nb"} {
		if err := ValidateSlotResourceID(bad); err == nil {
			t.Fatalf("expected resource_id %q to be rejected", bad)
		}
	}
	if errs := ValidateSlotSessionInput("com.example.slot", SlotOrderDetailsCard, "order-1"); len(errs) != 0 {
		t.Fatalf("expected valid input, got %+v", errs)
	}
	errs := ValidateSlotSessionInput("", "orders.index.bulk", "")
	if !hasFieldError(errs, "plugin_id") || !hasFieldError(errs, "resource_id") {
		t.Fatalf("expected plugin_id and resource_id errors, got %+v", errs)
	}
	errs = ValidateSlotSessionInput("Not-A-Plugin", "cart.footer", "order-1")
	if !hasFieldError(errs, "plugin_id") || !hasFieldError(errs, "slot") {
		t.Fatalf("expected plugin_id and slot errors, got %+v", errs)
	}

	tok1, tok2 := GenerateSlotSessionToken(), GenerateSlotSessionToken()
	if !strings.HasPrefix(tok1, PrefixSlotSession) {
		t.Fatalf("slot session token missing prefix: %q", tok1)
	}
	if len(tok1) != len(PrefixSlotSession)+64 {
		t.Fatalf("slot session token should be prefix + 32 bytes hex, got len=%d", len(tok1))
	}
	if tok1 == tok2 {
		t.Fatalf("expected random session tokens to differ")
	}
	sum := sha256.Sum256([]byte(tok1))
	if HashToken(tok1) != hex.EncodeToString(sum[:]) {
		t.Fatalf("HashToken must be sha256 hex of the token")
	}
	if strings.Contains(HashToken(tok1), tok1) || HashToken(tok1) == tok1 {
		t.Fatalf("hash must not contain plaintext token")
	}
	if SlotSessionTTLSeconds != 300 || SlotSessionTTL != 5*time.Minute || SlotSessionScope != "admin:slot" {
		t.Fatalf("unexpected slot session constants: ttl=%v seconds=%d scope=%q", SlotSessionTTL, SlotSessionTTLSeconds, SlotSessionScope)
	}
}
