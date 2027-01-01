// spec: UC-EXT-049, UC-EXT-050
package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

// themeExtensionManifest 构造声明单个 Theme App Extension 区块的合法 remote manifest。
func themeExtensionManifest(t *testing.T) map[string]any {
	t.Helper()
	m := mustManifestMap(t, remoteManifestJSON())
	m["capabilities"] = []any{"storage:kv", "storage:records", "theme:extension"}
	m["oauth"] = map[string]any{
		"authorizeUrl": "https://app.example.com/oauth/authorize",
		"tokenUrl":     "https://app.example.com/oauth/token",
		"scopes":       []any{"storage:kv", "storage:records", "theme:extension"},
	}
	m["themeExtensions"] = []any{
		map[string]any{
			"blockId": "reviews-widget",
			"name":    "Product Reviews",
			"slots":   []any{"product.detail.bottom"},
			"entry":   "https://app.example.com/theme-blocks/reviews",
			"settingsSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"maxReviews": map[string]any{"type": "range", "default": 5, "min": 1, "max": 20, "step": 1},
				},
				"additionalProperties": false,
			},
		},
	}
	return m
}

func validThemeExtensionManifest(t *testing.T) *Manifest {
	t.Helper()
	m, errs := validateMap(t, themeExtensionManifest(t))
	if len(errs) != 0 {
		t.Fatalf("expected valid theme extension manifest, got %+v", errs)
	}
	return m
}

// UC-EXT-049：theme-block-session 的 template 枚举、输入校验、token 格式与常量。
func TestThemeBlockSessionTokenAndValidation(t *testing.T) {
	wantTemplates := []string{
		"index", "product", "collection", "search", "cart",
		"page", "blog", "article", "404", "order-lookup", "order-status",
	}
	if len(ThemeBlockTemplates) != len(wantTemplates) {
		t.Fatalf("expected %d templates, got %d", len(wantTemplates), len(ThemeBlockTemplates))
	}
	for _, tpl := range wantTemplates {
		if !ValidThemeBlockTemplate(tpl) {
			t.Fatalf("expected template %q to be valid", tpl)
		}
	}
	for _, bad := range []string{"", "home", "order_lookup", "INDEX", "checkout"} {
		if ValidThemeBlockTemplate(bad) {
			t.Fatalf("expected template %q to be invalid", bad)
		}
	}
	for _, slot := range []string{
		ThemeBlockSlotProductDetailBottom, ThemeBlockSlotProductDetailAfterPrice,
		ThemeBlockSlotCartDrawerFooter, ThemeBlockSlotHeaderAfter, ThemeBlockSlotFooterBefore,
	} {
		if !ValidThemeBlockSlot(slot) {
			t.Fatalf("expected slot %q to be valid", slot)
		}
	}
	if ValidThemeBlockSlot("product.detail.top") || ValidThemeBlockSlot("") {
		t.Fatalf("expected unknown slot to be invalid")
	}

	if errs := ValidateThemeBlockSessionInput("com.example.theme", "reviews-widget", ThemeBlockTemplateProduct, "product-1"); len(errs) != 0 {
		t.Fatalf("expected valid input, got %+v", errs)
	}
	errs := ValidateThemeBlockSessionInput("", "", "", "")
	if !hasFieldError(errs, "plugin_id") || !hasFieldError(errs, "block_id") ||
		!hasFieldError(errs, "template") || !hasFieldError(errs, "resource_id") {
		t.Fatalf("expected all required field errors, got %+v", errs)
	}
	errs = ValidateThemeBlockSessionInput("Not-A-Plugin", "Bad_Block", "checkout", "bad resource")
	if !hasFieldError(errs, "plugin_id") || !hasFieldError(errs, "block_id") ||
		!hasFieldError(errs, "template") || !hasFieldError(errs, "resource_id") {
		t.Fatalf("expected plugin_id/block_id/template/resource_id errors, got %+v", errs)
	}
	for _, badBlock := range []string{"Bad", "has_underscore", "has space", strings.Repeat("a", ThemeBlockIDMaxLen+1)} {
		if errs := ValidateThemeBlockSessionInput("com.example.theme", badBlock, ThemeBlockTemplateIndex, "r-1"); !hasFieldError(errs, "block_id") {
			t.Fatalf("expected block_id %q to be rejected, got %+v", badBlock, errs)
		}
	}
	if errs := ValidateThemeBlockSessionInput("com.example.theme", strings.Repeat("a", ThemeBlockIDMaxLen), ThemeBlockTemplateIndex, "r-1"); len(errs) != 0 {
		t.Fatalf("expected 64-char block_id to be valid, got %+v", errs)
	}

	tok1, tok2 := GenerateThemeBlockSessionToken(), GenerateThemeBlockSessionToken()
	if !strings.HasPrefix(tok1, PrefixThemeBlockSession) || PrefixThemeBlockSession != "nstb_" {
		t.Fatalf("theme block session token missing/incorrect prefix: %q", tok1)
	}
	if len(tok1) != len(PrefixThemeBlockSession)+64 {
		t.Fatalf("theme block session token should be prefix + 32 bytes hex, got len=%d", len(tok1))
	}
	if _, err := hex.DecodeString(strings.TrimPrefix(tok1, PrefixThemeBlockSession)); err != nil {
		t.Fatalf("theme block session token body is not hex: %v", err)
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
	if ThemeBlockSessionTTLSeconds != 300 || ThemeBlockSessionTTL != 5*time.Minute || ThemeBlockSessionScope != "theme_ext" {
		t.Fatalf("unexpected theme block session constants: ttl=%v seconds=%d scope=%q", ThemeBlockSessionTTL, ThemeBlockSessionTTLSeconds, ThemeBlockSessionScope)
	}
}

// UC-EXT-050：Manifest themeExtensions 解析与语义校验（解析字段、ThemeBlock 查找、非法 blockId、
// 非 https/userinfo/fragment entry、空/未知/重复 slot、重复 blockId、仅 remote 可声明）。
func TestThemeExtensionManifestValidationRules(t *testing.T) {
	t.Run("valid themeExtensions manifest parsed", func(t *testing.T) {
		m := validThemeExtensionManifest(t)
		if len(m.ThemeExtensions) != 1 {
			t.Fatalf("expected 1 theme extension, got %d", len(m.ThemeExtensions))
		}
		spec, ok := m.ThemeBlock("reviews-widget")
		if !ok {
			t.Fatalf("expected ThemeBlock to find reviews-widget")
		}
		if spec.Name != "Product Reviews" || spec.Entry != "https://app.example.com/theme-blocks/reviews" ||
			len(spec.Slots) != 1 || spec.Slots[0] != "product.detail.bottom" || spec.SettingsSchema == nil {
			t.Fatalf("unexpected theme extension parsed: %+v", spec)
		}
		if _, ok := m.ThemeBlock("missing-block"); ok {
			t.Fatalf("expected ThemeBlock to miss unknown blockId")
		}
	})
	t.Run("manifest without themeExtensions remains valid", func(t *testing.T) {
		m, errs := validateMap(t, mustManifestMap(t, remoteManifestJSON()))
		if len(errs) != 0 {
			t.Fatalf("expected manifest without themeExtensions to be valid, got %+v", errs)
		}
		if _, ok := m.ThemeBlock("reviews-widget"); ok {
			t.Fatalf("expected no block for manifest without themeExtensions")
		}
	})
	t.Run("capability theme:extension not required at manifest validation", func(t *testing.T) {
		// 与共享契约 valid 夹具 remote.json 一致：声明 themeExtensions 但 capabilities 不含 theme:extension 仍合法；
		// 是否已授予 theme:extension 在签发 theme-block-session 时校验（403 AUTH_FORBIDDEN）。
		m := themeExtensionManifest(t)
		m["capabilities"] = []any{"storage:kv", "storage:records"}
		if _, errs := validateMap(t, m); len(errs) != 0 {
			t.Fatalf("expected themeExtensions without theme:extension capability to be valid manifest, got %+v", errs)
		}
	})
	t.Run("duplicate blockId rejected", func(t *testing.T) {
		m := themeExtensionManifest(t)
		m["themeExtensions"] = []any{
			map[string]any{"blockId": "reviews-widget", "name": "A", "slots": []any{"product.detail.bottom"}, "entry": "https://app.example.com/a"},
			map[string]any{"blockId": "reviews-widget", "name": "B", "slots": []any{"cart.drawer.footer"}, "entry": "https://app.example.com/b"},
		}
		_, errs := validateMap(t, m)
		if !hasFieldError(errs, "themeExtensions[1].blockId") {
			t.Fatalf("expected themeExtensions[1].blockId duplicate error, got %+v", errs)
		}
	})
	t.Run("invalid blockId rejected", func(t *testing.T) {
		for _, bad := range []string{"Bad-Block", "bad_block", "has space", strings.Repeat("a", ThemeBlockIDMaxLen+1)} {
			m := themeExtensionManifest(t)
			m["themeExtensions"] = []any{
				map[string]any{"blockId": bad, "name": "A", "slots": []any{"product.detail.bottom"}, "entry": "https://app.example.com/a"},
			}
			if _, errs := validateMap(t, m); len(errs) == 0 {
				t.Fatalf("expected invalid blockId %q to be rejected by ValidateManifest", bad)
			}
			// 领域语义校验同样拒绝（防御 schema 未覆盖的路径）。
			base := validThemeExtensionManifest(t)
			base.ThemeExtensions[0].BlockID = bad
			if errs := validateThemeExtensions(base); !hasFieldError(errs, "themeExtensions[0].blockId") {
				t.Fatalf("expected semantic blockId error for %q, got %+v", bad, errs)
			}
		}
	})
	t.Run("non https or unsafe entry rejected", func(t *testing.T) {
		badEntries := []string{
			"http://app.example.com/theme-blocks/reviews",
			"https://user:pass@app.example.com/theme-blocks/reviews",
			"https://app.example.com/theme-blocks/reviews#frag",
			"/relative/entry",
			"",
		}
		for _, entry := range badEntries {
			base := validThemeExtensionManifest(t)
			base.ThemeExtensions[0].Entry = entry
			if errs := validateThemeExtensions(base); !hasFieldError(errs, "themeExtensions[0].entry") {
				t.Fatalf("expected semantic entry error for %q, got %+v", entry, errs)
			}
			m := themeExtensionManifest(t)
			m["themeExtensions"] = []any{
				map[string]any{"blockId": "reviews-widget", "name": "A", "slots": []any{"product.detail.bottom"}, "entry": entry},
			}
			if _, errs := validateMap(t, m); len(errs) == 0 {
				t.Fatalf("expected unsafe entry %q to be rejected by ValidateManifest", entry)
			}
		}
	})
	t.Run("only remote runtime can declare themeExtensions", func(t *testing.T) {
		// schema allOf：非 remote 的 themeExtensions: false 直接拒绝。
		m := mustManifestMap(t, sidecarManifestJSON())
		m["themeExtensions"] = []any{
			map[string]any{"blockId": "reviews-widget", "name": "A", "slots": []any{"product.detail.bottom"}, "entry": "https://app.example.com/a"},
		}
		if _, errs := validateMap(t, m); len(errs) == 0 {
			t.Fatalf("expected sidecar themeExtensions to be rejected by ValidateManifest")
		}
		// 领域语义校验防御：即使 schema 被绕过，非 remote 仍返回 themeExtensions 字段错误。
		base := validThemeExtensionManifest(t)
		base.Runtime.Type = "sidecar"
		if errs := validateThemeExtensions(base); !hasFieldError(errs, "themeExtensions") {
			t.Fatalf("expected semantic non-remote themeExtensions error, got %+v", errs)
		}
	})
	t.Run("slots must be non-empty and valid", func(t *testing.T) {
		base := validThemeExtensionManifest(t)
		base.ThemeExtensions[0].Slots = nil
		if errs := validateThemeExtensions(base); !hasFieldError(errs, "themeExtensions[0].slots") {
			t.Fatalf("expected empty slots error, got %+v", errs)
		}
		base = validThemeExtensionManifest(t)
		base.ThemeExtensions[0].Slots = []string{"product.detail.top"}
		if errs := validateThemeExtensions(base); !hasFieldError(errs, "themeExtensions[0].slots[0]") {
			t.Fatalf("expected unknown slot error, got %+v", errs)
		}
		base = validThemeExtensionManifest(t)
		base.ThemeExtensions[0].Slots = []string{"header.after", "header.after"}
		if errs := validateThemeExtensions(base); !hasFieldError(errs, "themeExtensions[0].slots[1]") {
			t.Fatalf("expected duplicate slot error, got %+v", errs)
		}
	})
}
