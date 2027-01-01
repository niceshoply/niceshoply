//go:build integration

// spec: UC-EXT-049
package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"niceshoply/api/internal/platform/ids"
)

// remoteThemeBlockManifest 构造声明两个 Theme App Extension 区块的 remote manifest。
func remoteThemeBlockManifest(pluginID, base string, capabilities []string) map[string]any {
	caps := make([]any, 0, len(capabilities))
	scopes := make([]any, 0, len(capabilities))
	for _, c := range capabilities {
		caps = append(caps, c)
		scopes = append(scopes, c)
	}
	return map[string]any{
		"schemaVersion": "1",
		"id":            pluginID,
		"name":          "W40 Theme Block Extension",
		"description":   "W40 theme app extension test extension",
		"vendor":        "W40",
		"version":       "1.0.0",
		"license":       "MIT",
		"compatibility": map[string]any{"niceshoply": ">=1.0.0 <2.0.0", "pluginApi": "1"},
		"runtime":       map[string]any{"type": "remote", "entry": base + "/"},
		"capabilities":  caps,
		"oauth": map[string]any{
			"authorizeUrl": base + "/oauth/authorize",
			"tokenUrl":     base + "/oauth/token",
			"scopes":       scopes,
		},
		"themeExtensions": []any{
			map[string]any{
				"blockId": "reviews-widget",
				"name":    "Product Reviews",
				"slots":   []any{"product.detail.bottom"},
				"entry":   base + "/theme-blocks/reviews",
				"settingsSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"maxReviews": map[string]any{"type": "range", "default": 5, "min": 1, "max": 20, "step": 1},
					},
				},
			},
			map[string]any{
				"blockId": "cart-upsell",
				"name":    "Cart Upsell",
				"slots":   []any{"cart.drawer.footer"},
				"entry":   base + "/theme-blocks/cart-upsell",
			},
		},
	}
}

func themeBlockSessionPayload(pluginID, blockID, template, resourceID string) map[string]any {
	return map[string]any{
		"plugin_id":   pluginID,
		"block_id":    blockID,
		"template":    template,
		"resource_id": resourceID,
	}
}

// UC-EXT-049：公开端点 POST /api/ext/v1/theme-block-session 为已启用、声明该区块并获授 theme:extension 的
// remote 扩展签发短期 theme_ext session（DB 只存 SHA-256 hash）；禁用/卸载撤销 session；重新启用后可再签发。
func TestExtensionThemeBlockSession(t *testing.T) {
	hdr := adminAuth(t)
	base := "https://w40-theme.example.test"
	sfx := extShortID()
	pluginA := "com.w40test.themea" + sfx // 声明 themeExtensions，capabilities 与 granted 均含 theme:extension
	pluginB := "com.w40test.themeb" + sfx // 声明 themeExtensions，manifest 含主题能力但安装时未授予
	pluginC := "com.w40test.themec" + sfx // 声明 themeExtensions，但 capabilities 本身不含 theme:extension

	st, instA := extInstallAPI(t, hdr, remoteThemeBlockManifest(pluginA, base, []string{"storage:kv", "theme:extension"}), nil)
	wantStatus(t, st, 201, instA, "install theme block extension A")
	idA := s(instA["id"])
	st, instB := extInstallAPI(t, hdr, remoteThemeBlockManifest(pluginB, base, []string{"storage:kv", "theme:extension"}),
		map[string]any{"granted_capabilities": []any{"storage:kv"}})
	wantStatus(t, st, 201, instB, "install theme block extension B")
	idB := s(instB["id"])
	st, instC := extInstallAPI(t, hdr, remoteThemeBlockManifest(pluginC, base, []string{"storage:kv"}), nil)
	wantStatus(t, st, 201, instC, "install theme block extension C")
	idC := s(instC["id"])
	t.Cleanup(func() {
		for _, id := range []string{idA, idB, idC} {
			if id != "" {
				api(t, http.MethodDelete, "/api/admin/v1/extensions/"+id, nil, with(adminAuth(t), "Idempotency-Key", idemKey()))
			}
		}
	})
	for _, id := range []string{idA, idB, idC} {
		st, en := extEnableAPI(t, hdr, id)
		wantStatus(t, st, 200, en, "enable theme block extension "+id)
	}

	// Manifest 校验：themeExtensions blockId 重复在安装时被拒 400 VALIDATION_FAILED；非 remote 声明被拒。
	dupManifest := remoteThemeBlockManifest(pluginA, base, []string{"storage:kv", "theme:extension"})
	dupManifest["themeExtensions"] = []any{
		map[string]any{"blockId": "dup-block", "name": "A", "slots": []any{"product.detail.bottom"}, "entry": base + "/a"},
		map[string]any{"blockId": "dup-block", "name": "B", "slots": []any{"cart.drawer.footer"}, "entry": base + "/b"},
	}
	st, dupInst := extInstallAPI(t, hdr, dupManifest, nil)
	wantStatus(t, st, 400, dupInst, "install manifest with duplicate blockId")
	wantErrCode(t, dupInst, "VALIDATION_FAILED")
	sidecar := extSidecarManifest("com.w40test.themeside" + sfx)
	sidecar["themeExtensions"] = []any{
		map[string]any{"blockId": "reviews-widget", "name": "A", "slots": []any{"product.detail.bottom"}, "entry": base + "/a"},
	}
	st, sideInst := extInstallAPI(t, hdr, sidecar, nil)
	wantStatus(t, st, 400, sideInst, "install sidecar manifest with themeExtensions")
	wantErrCode(t, sideInst, "VALIDATION_FAILED")

	resourceID := ids.New()

	// 1) 公开端点（不带 Authorization 头）：200 返回契约 ThemeBlockSession
	st, sess := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		themeBlockSessionPayload(pluginA, "reviews-widget", "product", resourceID), nil)
	wantStatus(t, st, 200, sess, "create theme block session")
	token := s(sess["session_token"])
	if !strings.HasPrefix(token, "nstb_") || len(token) != len("nstb_")+64 {
		t.Fatalf("unexpected theme block session token format: %q", token)
	}
	if s(sess["scope"]) != "theme_ext" || n(sess["expires_in"]) != 300 ||
		s(sess["plugin_id"]) != pluginA || s(sess["block_id"]) != "reviews-widget" {
		t.Fatalf("unexpected theme block session response: %v", sess)
	}
	if len(sess) != 5 {
		t.Fatalf("ThemeBlockSession must contain exactly the 5 contract fields: %v", sess)
	}
	for _, forbidden := range []string{"expires_at", "resource_id", "template"} {
		if _, has := sess[forbidden]; has {
			t.Fatalf("ThemeBlockSession contract must not include %s: %v", forbidden, sess)
		}
	}

	// 数据库只存 SHA-256 hash、不存明文；TTL 约 300 秒；scope/template/resource_id 正确；未撤销
	if got := sqlInt(t, `SELECT count(*) FROM extension.theme_block_sessions
		WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND token_hash = $3
		  AND plugin_id = $4 AND block_id = 'reviews-widget' AND template = 'product' AND resource_id = $5
		  AND scope = 'theme_ext' AND revoked_at IS NULL
		  AND expires_at > now() + interval '4 minutes' AND expires_at <= now() + interval '6 minutes'`,
		tid(), idA, extTokenHash(token), pluginA, resourceID); got != 1 {
		t.Fatalf("expected theme block session row with hashed token and ~300s TTL, got %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM extension.theme_block_sessions WHERE tenant_id = $1::uuid AND token_hash = $2`, tid(), token); got != 0 {
		t.Fatalf("plaintext theme block session token must not be stored in DB")
	}
	// 审计：actor_type=system，meta 含 plugin_id/block_id/template/resource_id/session_id/scope/expires_in，不含明文 token
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs
		WHERE tenant_id = $1::uuid AND action = 'extension.theme_block_session.issued'
		  AND actor_type = 'system' AND resource_type = 'extension' AND resource_id = $2
		  AND (after_summary->>'plugin_id') = $3 AND (after_summary->>'block_id') = 'reviews-widget'
		  AND (after_summary->>'template') = 'product' AND (after_summary->>'resource_id') = $4
		  AND (after_summary->>'scope') = 'theme_ext' AND (after_summary->>'expires_in') = '300'
		  AND (after_summary->>'session_id') IS NOT NULL`, tid(), idA, pluginA, resourceID); cnt < 1 {
		t.Fatalf("expected extension.theme_block_session.issued audit with full meta, got %d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs
		WHERE tenant_id = $1::uuid AND action = 'extension.theme_block_session.issued' AND after_summary::text LIKE '%' || $2 || '%'`,
		tid(), token); cnt != 0 {
		t.Fatalf("audit log must not contain plaintext session token")
	}

	// 2) 负例：未知 plugin 404；未声明区块 400；非法 template/block_id/resource_id/未知字段/空 body 400
	st, nf := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		themeBlockSessionPayload("com.w40test.missing"+sfx, "reviews-widget", "product", resourceID), nil)
	wantStatus(t, st, 404, nf, "theme block session unknown plugin")
	wantErrCode(t, nf, "NOT_FOUND")

	st, undeclared := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		themeBlockSessionPayload(pluginA, "not-declared-block", "product", resourceID), nil)
	wantStatus(t, st, 400, undeclared, "theme block session undeclared block")
	wantErrCode(t, undeclared, "VALIDATION_FAILED")
	if !strings.Contains(fmt.Sprint(undeclared["details"]), "block_id") {
		t.Fatalf("undeclared block error should reference block_id: %v", undeclared)
	}

	st, badTemplate := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		themeBlockSessionPayload(pluginA, "reviews-widget", "checkout", resourceID), nil)
	wantStatus(t, st, 400, badTemplate, "theme block session invalid template")
	wantErrCode(t, badTemplate, "VALIDATION_FAILED")

	st, badBlock := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		themeBlockSessionPayload(pluginA, "Bad_Block", "product", resourceID), nil)
	wantStatus(t, st, 400, badBlock, "theme block session invalid block_id format")
	wantErrCode(t, badBlock, "VALIDATION_FAILED")

	st, emptyRes := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		themeBlockSessionPayload(pluginA, "reviews-widget", "product", ""), nil)
	wantStatus(t, st, 400, emptyRes, "theme block session empty resource_id")
	st, longRes := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		themeBlockSessionPayload(pluginA, "reviews-widget", "product", strings.Repeat("x", 201)), nil)
	wantStatus(t, st, 400, longRes, "theme block session overlong resource_id")

	st, unknownField := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		map[string]any{"plugin_id": pluginA, "block_id": "reviews-widget", "template": "product", "resource_id": resourceID, "unexpected": true}, nil)
	wantStatus(t, st, 400, unknownField, "theme block session unknown field")
	wantErrCode(t, unknownField, "VALIDATION_FAILED")

	st, emptyBody := api(t, http.MethodPost, "/api/ext/v1/theme-block-session", nil, nil)
	wantStatus(t, st, 400, emptyBody, "theme block session empty body")
	wantErrCode(t, emptyBody, "VALIDATION_REQUIRED_FIELD")

	st, missingField := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		map[string]any{"plugin_id": pluginA}, nil)
	wantStatus(t, st, 400, missingField, "theme block session missing fields")
	wantErrCode(t, missingField, "VALIDATION_FAILED")

	// 3) 403：未授予 theme:extension（B 安装时未授予；C manifest capabilities 不含）→ AUTH_FORBIDDEN
	st, deniedB := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		themeBlockSessionPayload(pluginB, "reviews-widget", "product", resourceID), nil)
	wantStatus(t, st, 403, deniedB, "theme block session without granted theme:extension")
	wantErrCode(t, deniedB, "AUTH_FORBIDDEN")
	st, deniedC := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		themeBlockSessionPayload(pluginC, "reviews-widget", "product", resourceID), nil)
	wantStatus(t, st, 403, deniedC, "theme block session without manifest theme:extension capability")
	wantErrCode(t, deniedC, "AUTH_FORBIDDEN")

	// 4) 禁用 A：既有 theme_block_sessions 全部置 revoked_at；再调用 403 EXT_PLUGIN_DISABLED
	st, disA := extDisableAPI(t, hdr, idA)
	wantStatus(t, st, 200, disA, "disable theme block extension A")
	if unrevoked := sqlInt(t, `SELECT count(*) FROM extension.theme_block_sessions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NULL`, tid(), idA); unrevoked != 0 {
		t.Fatalf("expected all theme block sessions revoked on disable, got %d unrevoked", unrevoked)
	}
	if revoked := sqlInt(t, `SELECT count(*) FROM extension.theme_block_sessions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NOT NULL`, tid(), idA); revoked < 1 {
		t.Fatalf("expected revoked theme block session rows retained, got %d", revoked)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs
		WHERE tenant_id = $1::uuid AND action = 'extension.disabled' AND resource_id = $2
		  AND (after_summary->>'revoked_theme_block_sessions')::int >= 1`, tid(), idA); cnt < 1 {
		t.Fatalf("expected extension.disabled audit with revoked_theme_block_sessions >= 1, got %d", cnt)
	}
	st, disSess := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		themeBlockSessionPayload(pluginA, "reviews-widget", "product", resourceID), nil)
	wantStatus(t, st, 403, disSess, "theme block session after disable")
	wantErrCode(t, disSess, "EXT_PLUGIN_DISABLED")

	// 5) 重新启用 A 后可再签发（另一区块/模板）；旧 session 保持已撤销
	st, reA := extEnableAPI(t, hdr, idA)
	wantStatus(t, st, 200, reA, "re-enable theme block extension A")
	st, sess2 := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		themeBlockSessionPayload(pluginA, "cart-upsell", "index", ids.New()), nil)
	wantStatus(t, st, 200, sess2, "create theme block session after re-enable")
	token2 := s(sess2["session_token"])
	if !strings.HasPrefix(token2, "nstb_") || token2 == token {
		t.Fatalf("expected freshly issued distinct nstb_ token, got %q", token2)
	}
	if s(sess2["block_id"]) != "cart-upsell" || s(sess2["plugin_id"]) != pluginA || s(sess2["scope"]) != "theme_ext" || n(sess2["expires_in"]) != 300 {
		t.Fatalf("unexpected theme block session response after re-enable: %v", sess2)
	}
	if got := sqlInt(t, `SELECT count(*) FROM extension.theme_block_sessions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND token_hash = $3 AND block_id = 'cart-upsell' AND template = 'index' AND revoked_at IS NULL AND expires_at > now() + interval '4 minutes' AND expires_at <= now() + interval '6 minutes'`,
		tid(), idA, extTokenHash(token2)); got != 1 {
		t.Fatalf("expected new theme block session row after re-enable, got %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM extension.theme_block_sessions WHERE tenant_id = $1::uuid AND token_hash = $2 AND revoked_at IS NOT NULL`, tid(), extTokenHash(token)); got != 1 {
		t.Fatalf("previously issued session must stay revoked after re-enable, got %d", got)
	}

	// 6) 卸载 A：session 全部撤销，再调用 403 EXT_PLUGIN_DISABLED
	st, unA := extUninstallAPI(t, hdr, idA)
	wantStatus(t, st, 200, unA, "uninstall theme block extension A")
	if unrevoked := sqlInt(t, `SELECT count(*) FROM extension.theme_block_sessions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND revoked_at IS NULL`, tid(), idA); unrevoked != 0 {
		t.Fatalf("expected all theme block sessions revoked on uninstall, got %d unrevoked", unrevoked)
	}
	st, unSess := api(t, http.MethodPost, "/api/ext/v1/theme-block-session",
		themeBlockSessionPayload(pluginA, "reviews-widget", "product", resourceID), nil)
	wantStatus(t, st, 403, unSess, "theme block session after uninstall")
	wantErrCode(t, unSess, "EXT_PLUGIN_DISABLED")

	// 7) 重装（同 plugin_id 复用 installation 行）：清理旧 theme_block_sessions 行
	st, reInst := extInstallAPI(t, hdr, remoteThemeBlockManifest(pluginA, base, []string{"storage:kv", "theme:extension"}), nil)
	wantStatus(t, st, 201, reInst, "reinstall theme block extension A")
	if s(reInst["id"]) != idA {
		t.Fatalf("reinstall should reuse installation row: got %s want %s", s(reInst["id"]), idA)
	}
	if left := sqlInt(t, `SELECT count(*) FROM extension.theme_block_sessions WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), idA); left != 0 {
		t.Fatalf("expected reinstall to clear previous theme block sessions, got %d rows", left)
	}
}
