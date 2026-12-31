//go:build integration

// spec: UC-EXT-001, UC-EXT-002, UC-EXT-003, UC-EXT-004, UC-EXT-005, UC-EXT-006, UC-EXT-007, UC-EXT-008
package integration

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	extapp "niceshoply/api/internal/extension/app"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
)

const extTestRedirect = "https://ext.example.test/callback"

func extPluginID() string {
	return "com.w6test.p" + strings.ReplaceAll(ids.New(), "-", "")[:12]
}

func extBaseManifest(pluginID, disposition string) map[string]any {
	return map[string]any{
		"schemaVersion": "1",
		"id":            pluginID,
		"name":          "W6 Test Extension",
		"description":   "W6 integration test extension",
		"vendor":        "W6",
		"version":       "1.2.3",
		"license":       "MIT",
		"compatibility": map[string]any{"niceshoply": ">=1.0.0 <2.0.0", "pluginApi": "1"},
		"runtime":       map[string]any{"type": "remote", "entry": "https://ext.example.test/app"},
		"capabilities":  []any{"storage:kv", "storage:records"},
		"oauth": map[string]any{
			"authorizeUrl": "https://ext.example.test/oauth/authorize",
			"tokenUrl":     "https://ext.example.test/oauth/token",
			"scopes":       []any{"storage:kv", "storage:records"},
		},
		"data": map[string]any{
			"kv":          true,
			"disposition": disposition,
			"records": []any{
				map[string]any{
					"collection": "notes",
					"schema": map[string]any{
						"type":                 "object",
						"required":             []any{"title"},
						"additionalProperties": false,
						"properties": map[string]any{
							"title": map[string]any{"type": "string", "minLength": 1, "maxLength": 80},
							"qty":   map[string]any{"type": "integer", "minimum": 1},
						},
					},
				},
			},
		},
	}
}

func extSidecarManifest(pluginID string) map[string]any {
	return map[string]any{
		"schemaVersion": "1",
		"id":            pluginID,
		"name":          "W6 Sidecar",
		"description":   "W6 sidecar test extension",
		"vendor":        "W6",
		"version":       "0.1.0",
		"license":       "MIT",
		"compatibility": map[string]any{"niceshoply": "^1.0.0", "pluginApi": "1"},
		"runtime":       map[string]any{"type": "sidecar", "entry": "registry.example.test/w6-sidecar:0.1.0", "healthcheck": "/healthz"},
		"capabilities":  []any{"orders:read"},
		"hooks":         []any{map[string]any{"name": "checkout.fee", "mode": "sync"}},
	}
}

func extWasmManifest(pluginID string) map[string]any {
	return map[string]any{
		"schemaVersion": "1",
		"id":            pluginID,
		"name":          "W6 Wasm",
		"description":   "W6 wasm test extension",
		"vendor":        "W6",
		"version":       "1.0.0",
		"license":       "Apache-2.0",
		"compatibility": map[string]any{"niceshoply": "~1.0.0", "pluginApi": "1"},
		"runtime":       map[string]any{"type": "wasm", "entry": "rules/fee.wasm"},
		"capabilities":  []any{"checkout:fee"},
		"hooks":         []any{map[string]any{"name": "checkout.fee", "mode": "sync"}},
	}
}

func extInstallAPI(t *testing.T, hdr map[string]string, manifest map[string]any, extra map[string]any) (int, map[string]any) {
	t.Helper()
	body := map[string]any{"manifest": manifest}
	for k, v := range extra {
		body[k] = v
	}
	return api(t, http.MethodPost, "/api/admin/v1/extensions", body, with(hdr, "Idempotency-Key", idemKey()))
}

func extEnableAPI(t *testing.T, hdr map[string]string, id string) (int, map[string]any) {
	t.Helper()
	return api(t, http.MethodPost, "/api/admin/v1/extensions/"+id+"/enable", nil, with(hdr, "Idempotency-Key", idemKey()))
}

func extDisableAPI(t *testing.T, hdr map[string]string, id string) (int, map[string]any) {
	t.Helper()
	return api(t, http.MethodPost, "/api/admin/v1/extensions/"+id+"/disable", nil, with(hdr, "Idempotency-Key", idemKey()))
}

func extUninstallAPI(t *testing.T, hdr map[string]string, id string) (int, map[string]any) {
	t.Helper()
	return api(t, http.MethodDelete, "/api/admin/v1/extensions/"+id, nil, with(hdr, "Idempotency-Key", idemKey()))
}

func extPKCE() (verifier, challenge string) {
	verifier = "w6-pkce-verifier-" + strings.ReplaceAll(ids.New(), "-", "") + strings.ReplaceAll(ids.New(), "-", "")
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge
}

func extTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func extInstallAndEnable(t *testing.T, hdr map[string]string, pluginID, disposition string) string {
	t.Helper()
	st, inst := extInstallAPI(t, hdr, extBaseManifest(pluginID, disposition), nil)
	wantStatus(t, st, 201, inst, "install extension "+pluginID)
	id := s(inst["id"])
	st, en := extEnableAPI(t, hdr, id)
	wantStatus(t, st, 200, en, "enable extension "+pluginID)
	if s(en["status"]) != "enabled" {
		t.Fatalf("expected enabled status, got %v", en)
	}
	return id
}

func extTokenFor(t *testing.T, hdr map[string]string, pluginID, scope string) (access, refresh string) {
	t.Helper()
	verifier, challenge := extPKCE()
	state := "state-" + strings.ReplaceAll(ids.New(), "-", "")[:16]
	st, az := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id":             pluginID,
		"redirect_uri":          extTestRedirect,
		"scope":                 scope,
		"state":                 state,
		"code_challenge":        challenge,
		"code_challenge_method": "S256",
	}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, az, "oauth authorize "+pluginID)
	st, tok, _ := formRequest(t, http.MethodPost, "/api/ext/v1/oauth/token", url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {pluginID},
		"code":          {s(az["code"])},
		"code_verifier": {verifier},
		"redirect_uri":  {extTestRedirect},
	}, nil)
	wantStatus(t, st, 200, tok, "oauth token "+pluginID)
	access, refresh = s(tok["access_token"]), s(tok["refresh_token"])
	if access == "" || refresh == "" {
		t.Fatalf("token response missing tokens: %v", tok)
	}
	return access, refresh
}

func extKVPut(t *testing.T, access, key string, body map[string]any) (int, map[string]any) {
	t.Helper()
	return api(t, http.MethodPut, "/api/ext/v1/data/kv/"+key, body, with(bearer(access), "Idempotency-Key", idemKey()))
}

func extKVGet(t *testing.T, access, key string) (int, map[string]any) {
	t.Helper()
	return api(t, http.MethodGet, "/api/ext/v1/data/kv/"+key, nil, bearer(access))
}

func extKVList(t *testing.T, access, query string) (int, map[string]any) {
	t.Helper()
	return api(t, http.MethodGet, "/api/ext/v1/data/kv"+query, nil, bearer(access))
}

func extKVDelete(t *testing.T, access, key string) (int, map[string]any) {
	t.Helper()
	return api(t, http.MethodDelete, "/api/ext/v1/data/kv/"+key, nil, with(bearer(access), "Idempotency-Key", idemKey()))
}

func extRecordCreate(t *testing.T, access, collection string, data map[string]any) (int, map[string]any) {
	t.Helper()
	return api(t, http.MethodPost, "/api/ext/v1/data/records/"+collection, map[string]any{"data": data}, with(bearer(access), "Idempotency-Key", idemKey()))
}

// UC-EXT-001：合法 Manifest（remote/sidecar/wasm）安装成功并返回正确的 installation；
// 非法 Manifest 400 VALIDATION_FAILED（含字段明细）；重复安装 409；无权限 403；列表/详情可用。
func TestExtensionInstallAndManifestValidation(t *testing.T) {
	adminHdr := adminAuth(t)

	pluginID := extPluginID()
	manifest := extBaseManifest(pluginID, "delete")
	installKey := idemKey()
	st, inst := api(t, http.MethodPost, "/api/admin/v1/extensions", map[string]any{
		"manifest": manifest,
		"source":   "w6-test-suite",
	}, with(adminHdr, "Idempotency-Key", installKey))
	wantStatus(t, st, 201, inst, "install remote extension")
	instID := s(inst["id"])
	if !ids.Valid(instID) {
		t.Fatalf("expected uuid installation id, got %v", inst)
	}
	if s(inst["plugin_id"]) != pluginID || s(inst["version"]) != "1.2.3" || s(inst["runtime_type"]) != "remote" {
		t.Fatalf("unexpected installation fields: %v", inst)
	}
	if s(inst["status"]) != "installed" {
		t.Fatalf("initial status must be installed, got %v", inst["status"])
	}
	if s(inst["data_disposition"]) != "delete" || s(inst["source"]) != "w6-test-suite" {
		t.Fatalf("unexpected disposition/source: %v", inst)
	}
	if len(list(inst["capabilities"])) != 2 || len(list(inst["granted_capabilities"])) != 2 {
		t.Fatalf("expected 2 capabilities granted, got %v", inst)
	}
	if s(inst["installed_at"]) == "" || s(inst["updated_at"]) == "" {
		t.Fatalf("expected timestamps, got %v", inst)
	}
	if _, has := inst["manifest"]; has {
		t.Fatalf("admin response must not include manifest: %v", inst)
	}

	// 同键同请求幂等重放：返回同一 installation。
	st, replay := api(t, http.MethodPost, "/api/admin/v1/extensions", map[string]any{
		"manifest": manifest,
		"source":   "w6-test-suite",
	}, with(adminHdr, "Idempotency-Key", installKey))
	wantStatus(t, st, 201, replay, "install replay")
	if s(replay["id"]) != instID {
		t.Fatalf("idempotent replay returned different installation: %v vs %v", replay["id"], instID)
	}

	// 重复安装（新幂等键）→ 409 CONFLICT_DUPLICATE。
	st, dup := extInstallAPI(t, adminHdr, manifest, nil)
	wantStatus(t, st, 409, dup, "duplicate install")
	wantErrCode(t, dup, "CONFLICT_DUPLICATE")

	// 详情与列表。
	st, got := api(t, http.MethodGet, "/api/admin/v1/extensions/"+instID, nil, adminHdr)
	wantStatus(t, st, 200, got, "get extension")
	if s(got["plugin_id"]) != pluginID || s(got["status"]) != "installed" {
		t.Fatalf("unexpected detail: %v", got)
	}
	st, lst := api(t, http.MethodGet, "/api/admin/v1/extensions?status=installed&limit=100", nil, adminHdr)
	wantStatus(t, st, 200, lst, "list extensions")
	found := false
	for _, it := range list(lst["items"]) {
		if s(m(it)["id"]) == instID {
			found = true
		}
	}
	if !found {
		t.Fatalf("installed extension missing from list: %v", lst)
	}
	// sidecar 与 wasm 合法 Manifest 也可安装。
	sidecarID := extPluginID()
	st, sc := extInstallAPI(t, adminHdr, extSidecarManifest(sidecarID), nil)
	wantStatus(t, st, 201, sc, "install sidecar extension")
	if s(sc["runtime_type"]) != "sidecar" || s(sc["status"]) != "installed" {
		t.Fatalf("unexpected sidecar installation: %v", sc)
	}
	wasmID := extPluginID()
	st, wm := extInstallAPI(t, adminHdr, extWasmManifest(wasmID), nil)
	wantStatus(t, st, 201, wm, "install wasm extension")
	if s(wm["runtime_type"]) != "wasm" || s(wm["data_disposition"]) != "retain" {
		t.Fatalf("unexpected wasm installation: %v", wm)
	}

	// 游标分页（此时本租户已有 3 个 installation）：limit=1 首页应带 next_cursor，第二页为不同条目。
	st, page1 := api(t, http.MethodGet, "/api/admin/v1/extensions?limit=1", nil, adminHdr)
	wantStatus(t, st, 200, page1, "list extensions page1")
	if len(list(page1["items"])) != 1 || s(page1["next_cursor"]) == "" {
		t.Fatalf("expected paginated list with next_cursor, got %v", page1)
	}
	st, page2 := api(t, http.MethodGet, "/api/admin/v1/extensions?limit=1&cursor="+url.QueryEscape(s(page1["next_cursor"])), nil, adminHdr)
	wantStatus(t, st, 200, page2, "list extensions page2")
	if len(list(page2["items"])) != 1 || s(m(list(page2["items"])[0])["id"]) == s(m(list(page1["items"])[0])["id"]) {
		t.Fatalf("expected distinct second page item, got %v", page2)
	}
	// 非法 status 过滤 → 400。
	st, badStatus := api(t, http.MethodGet, "/api/admin/v1/extensions?status=bogus", nil, adminHdr)
	wantStatus(t, st, 400, badStatus, "list extensions invalid status filter")
	wantErrCode(t, badStatus, "VALIDATION_FAILED")

	// granted_capabilities 显式子集：只授予 storage:kv，后续授权 storage:records 被拒。
	subID := extPluginID()
	st, sub := extInstallAPI(t, adminHdr, extBaseManifest(subID, "retain"), map[string]any{
		"granted_capabilities": []any{"storage:kv"},
	})
	wantStatus(t, st, 201, sub, "install with granted subset")
	if len(list(sub["granted_capabilities"])) != 1 || s(list(sub["granted_capabilities"])[0]) != "storage:kv" {
		t.Fatalf("expected granted subset [storage:kv], got %v", sub["granted_capabilities"])
	}
	if len(list(sub["capabilities"])) != 2 {
		t.Fatalf("capabilities should still list manifest scopes: %v", sub)
	}
	verifier, challenge := extPKCE()
	st, az := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": subID, "redirect_uri": extTestRedirect, "scope": "storage:records",
		"state": "state-subset-1", "code_challenge": challenge, "code_challenge_method": "S256",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, az, "authorize non-granted scope")
	wantErrCode(t, az, "VALIDATION_FAILED")
	st, azOK := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": subID, "redirect_uri": extTestRedirect, "scope": "storage:kv",
		"state": "state-subset-2", "code_challenge": challenge, "code_challenge_method": "S256",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, azOK, "authorize granted subset")
	_ = verifier
	// granted_capabilities 非子集 → 400。
	st, badGrant := extInstallAPI(t, adminHdr, extBaseManifest(extPluginID(), "retain"), map[string]any{
		"granted_capabilities": []any{"orders:read"},
	})
	wantStatus(t, st, 400, badGrant, "install with non-subset granted")
	wantErrCode(t, badGrant, "VALIDATION_FAILED")

	// 非法 Manifest → 400 VALIDATION_FAILED + details。
	st, bad := extInstallAPI(t, adminHdr, map[string]any{
		"schemaVersion": "1", "id": extPluginID(), "name": "Broken", "description": "missing runtime etc",
	}, nil)
	wantStatus(t, st, 400, bad, "install invalid manifest")
	wantErrCode(t, bad, "VALIDATION_FAILED")
	if len(list(bad["details"])) == 0 {
		t.Fatalf("expected validation details, got %v", bad)
	}
	badNoOAuth := extBaseManifest(extPluginID(), "retain")
	delete(badNoOAuth, "oauth")
	st, bad2 := extInstallAPI(t, adminHdr, badNoOAuth, nil)
	wantStatus(t, st, 400, bad2, "install remote without oauth")
	wantErrCode(t, bad2, "VALIDATION_FAILED")
	badScope := extBaseManifest(extPluginID(), "retain")
	badScope["capabilities"] = []any{"storage:sql"}
	badScope["oauth"] = map[string]any{
		"authorizeUrl": "https://ext.example.test/a", "tokenUrl": "https://ext.example.test/t", "scopes": []any{"storage:sql"},
	}
	st, bad3 := extInstallAPI(t, adminHdr, badScope, nil)
	wantStatus(t, st, 400, bad3, "install unknown capability")
	wantErrCode(t, bad3, "VALIDATION_FAILED")

	// 缺失 Idempotency-Key → 400；未知字面量字段 → 400。
	st, noKey := api(t, http.MethodPost, "/api/admin/v1/extensions", map[string]any{"manifest": extBaseManifest(extPluginID(), "retain")}, adminHdr)
	wantStatus(t, st, 400, noKey, "install without idempotency key")
	wantErrCode(t, noKey, "VALIDATION_REQUIRED_FIELD")
	st, unknownField := api(t, http.MethodPost, "/api/admin/v1/extensions", map[string]any{
		"manifest": extBaseManifest(extPluginID(), "retain"), "bogus_field": true,
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, unknownField, "install unknown body field")
	wantErrCode(t, unknownField, "VALIDATION_FAILED")

	// RBAC：无 extensions:* 权限的管理员 403 AUTH_FORBIDDEN。
	email := "ext-no-perm-" + strings.ReplaceAll(ids.New(), "-", "")[:10] + "@admin.example.test"
	createLimitedAdmin(t, email, "limited-pass-123", "order_reader_ext", []string{"order:read"})
	st, login := api(t, http.MethodPost, "/api/admin/v1/auth/login", map[string]any{"email": email, "password": "limited-pass-123"}, nil)
	wantStatus(t, st, 200, login, "limited admin login")
	noPermHdr := bearer(s(login["access_token"]))
	st, denied := extInstallAPI(t, noPermHdr, extBaseManifest(extPluginID(), "retain"), nil)
	wantStatus(t, st, 403, denied, "install without permission")
	wantErrCode(t, denied, "AUTH_FORBIDDEN")
	st, deniedList := api(t, http.MethodGet, "/api/admin/v1/extensions", nil, noPermHdr)
	wantStatus(t, st, 403, deniedList, "list without permission")
	wantErrCode(t, deniedList, "AUTH_FORBIDDEN")
}

// UC-EXT-002：生命周期 installed→enabled→disabled(Kill Switch 立即失效)→enabled→uninstalled；
// 非法迁移 409；卸载撤销令牌并按 disposition 删除/保留数据；重装复用记录并清空残留数据；审计落库。
func TestExtensionLifecycleKillSwitchUninstallAudit(t *testing.T) {
	adminHdr := adminAuth(t)

	pluginID := extPluginID()
	st, inst := extInstallAPI(t, adminHdr, extBaseManifest(pluginID, "delete"), nil)
	wantStatus(t, st, 201, inst, "install extension")
	instID := s(inst["id"])

	// 非法迁移：installed 状态下 disable → 409 CONFLICT_STATE。
	st, badDisable := extDisableAPI(t, adminHdr, instID)
	wantStatus(t, st, 409, badDisable, "disable from installed")
	wantErrCode(t, badDisable, "CONFLICT_STATE")
	// 不存在的 installation → 404。
	st, missing := extEnableAPI(t, adminHdr, ids.New())
	wantStatus(t, st, 404, missing, "enable missing installation")
	wantErrCode(t, missing, "NOT_FOUND")

	// 启用。
	st, en := extEnableAPI(t, adminHdr, instID)
	wantStatus(t, st, 200, en, "enable extension")
	if s(en["status"]) != "enabled" || en["enabled_at"] == nil {
		t.Fatalf("expected enabled with enabled_at, got %v", en)
	}
	// 非法迁移：enabled 状态下再次 enable → 409 CONFLICT_STATE。
	st, reEnable := extEnableAPI(t, adminHdr, instID)
	wantStatus(t, st, 409, reEnable, "enable already enabled")
	wantErrCode(t, reEnable, "CONFLICT_STATE")

	// 授权并签发令牌，写入 KV。
	access1, refresh1 := extTokenFor(t, adminHdr, pluginID, "storage:kv storage:records")
	st, put1 := extKVPut(t, access1, "k-life-1", map[string]any{"value": map[string]any{"n": 1}})
	wantStatus(t, st, 200, put1, "kv put before disable")
	st, get1 := extKVGet(t, access1, "k-life-1")
	wantStatus(t, st, 200, get1, "kv get before disable")

	// Kill Switch：disable → 令牌立即失效。
	st, dis := extDisableAPI(t, adminHdr, instID)
	wantStatus(t, st, 200, dis, "disable extension")
	if s(dis["status"]) != "disabled" || dis["disabled_at"] == nil {
		t.Fatalf("expected disabled with disabled_at, got %v", dis)
	}
	st, deniedKV := extKVGet(t, access1, "k-life-1")
	wantStatus(t, st, 401, deniedKV, "kv get after disable")
	wantErrCode(t, deniedKV, "AUTH_UNAUTHENTICATED")
	st, badRefresh := extTokenRefresh(t, pluginID, refresh1)
	wantStatus(t, st, 401, badRefresh, "refresh after disable")
	wantErrCode(t, badRefresh, "AUTH_UNAUTHENTICATED")

	// 再次启用：旧令牌不恢复。
	st, en2 := extEnableAPI(t, adminHdr, instID)
	wantStatus(t, st, 200, en2, "re-enable extension")
	st, deniedKV2 := extKVGet(t, access1, "k-life-1")
	wantStatus(t, st, 401, deniedKV2, "old token after re-enable")
	st, reuseRefresh := extTokenRefresh(t, pluginID, refresh1)
	wantStatus(t, st, 401, reuseRefresh, "old refresh after re-enable")

	// 新授权令牌写入数据后卸载（disposition=delete）。
	access2, _ := extTokenFor(t, adminHdr, pluginID, "storage:kv")
	st, put2 := extKVPut(t, access2, "k-life-2", map[string]any{"value": "bye"})
	wantStatus(t, st, 200, put2, "kv put before uninstall")
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.kv_entries WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID); cnt != 2 {
		t.Fatalf("expected 2 kv rows before uninstall, got %d", cnt)
	}

	st, un := extUninstallAPI(t, adminHdr, instID)
	wantStatus(t, st, 200, un, "uninstall extension")
	if s(un["status"]) != "uninstalled" || un["uninstalled_at"] == nil {
		t.Fatalf("expected uninstalled with uninstalled_at, got %v", un)
	}
	st, deniedKV3 := extKVGet(t, access2, "k-life-2")
	wantStatus(t, st, 401, deniedKV3, "kv get after uninstall")
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.kv_entries WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID); cnt != 0 {
		t.Fatalf("disposition=delete must delete kv rows, got %d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.records WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), instID); cnt != 0 {
		t.Fatalf("disposition=delete must delete record rows, got %d", cnt)
	}
	// 终态：再次 enable / uninstall → 409 CONFLICT_STATE。
	st, en3 := extEnableAPI(t, adminHdr, instID)
	wantStatus(t, st, 409, en3, "enable uninstalled")
	wantErrCode(t, en3, "CONFLICT_STATE")
	st, un2 := extUninstallAPI(t, adminHdr, instID)
	wantStatus(t, st, 409, un2, "uninstall uninstalled")
	wantErrCode(t, un2, "CONFLICT_STATE")

	// 审计日志落库（extension.installed / enabled / disabled / uninstalled / oauth.authorized）。
	for _, action := range []string{"extension.installed", "extension.enabled", "extension.disabled", "extension.uninstalled", "extension.oauth.authorized"} {
		if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = $2 AND resource_id = $3`, tid(), action, instID); cnt < 1 {
			t.Fatalf("expected audit log for %s, got %d", action, cnt)
		}
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'extension.uninstalled' AND resource_id = $2 AND (after_summary->>'data_disposition') = 'delete' AND (after_summary->>'data_deleted') = 'true'`, tid(), instID); cnt < 1 {
		t.Fatalf("uninstall audit log missing disposition details")
	}

	// disposition=retain：卸载后行保留但不可访问；重新安装复用同一 installation 并清空残留数据。
	retainPlugin := extPluginID()
	retainID := extInstallAndEnable(t, adminHdr, retainPlugin, "retain")
	retainAccess, _ := extTokenFor(t, adminHdr, retainPlugin, "storage:kv")
	st, putR := extKVPut(t, retainAccess, "keep-me", map[string]any{"value": "retained"})
	wantStatus(t, st, 200, putR, "retain kv put")
	st, unR := extUninstallAPI(t, adminHdr, retainID)
	wantStatus(t, st, 200, unR, "uninstall retain extension")
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.kv_entries WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND key = 'keep-me'`, tid(), retainID); cnt != 1 {
		t.Fatalf("disposition=retain must keep kv rows, got %d", cnt)
	}
	st, deniedR := extKVGet(t, retainAccess, "keep-me")
	wantStatus(t, st, 401, deniedR, "retained kv inaccessible after uninstall")

	st, reinst := extInstallAPI(t, adminHdr, extBaseManifest(retainPlugin, "retain"), map[string]any{"source": "reinstall"})
	wantStatus(t, st, 201, reinst, "reinstall uninstalled extension")
	if s(reinst["id"]) != retainID {
		t.Fatalf("reinstall should reuse installation row: got %s want %s", s(reinst["id"]), retainID)
	}
	if s(reinst["status"]) != "installed" || reinst["uninstalled_at"] != nil {
		t.Fatalf("reinstalled installation should reset status/timestamps: %v", reinst)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.kv_entries WHERE tenant_id = $1::uuid AND installation_id = $2::uuid`, tid(), retainID); cnt != 0 {
		t.Fatalf("reinstall must clear residual kv rows, got %d", cnt)
	}
}

// UC-EXT-003：OAuth 授权码（仅 S256、一次性、5 分钟）→ 令牌交换（PKCE 校验）→ refresh 轮换与重放检测 → 撤销。
func TestExtensionOAuthAuthorizationCodeAndRefresh(t *testing.T) {
	adminHdr := adminAuth(t)
	pluginID := extPluginID()
	instID := extInstallAndEnable(t, adminHdr, pluginID, "retain")
	_ = instID

	// 缺少 Idempotency-Key → 400。
	verifier, challenge := extPKCE()
	st, noKey := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": pluginID, "redirect_uri": extTestRedirect, "scope": "storage:kv",
		"state": "state-nokey-1", "code_challenge": challenge, "code_challenge_method": "S256",
	}, adminHdr)
	wantStatus(t, st, 400, noKey, "authorize without idempotency key")
	wantErrCode(t, noKey, "VALIDATION_REQUIRED_FIELD")

	// 未授权 scope → 400 VALIDATION_FAILED。
	for i, scope := range []string{"orders:read", "storage:kv orders:read"} {
		st, az := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
			"plugin_id": pluginID, "redirect_uri": extTestRedirect, "scope": scope,
			"state": "state-unauth-" + itoa(int64(i)), "code_challenge": challenge, "code_challenge_method": "S256",
		}, with(adminHdr, "Idempotency-Key", idemKey()))
		wantStatus(t, st, 400, az, "authorize unauthorized scope "+scope)
		wantErrCode(t, az, "VALIDATION_FAILED")
	}
	// plain PKCE → 400。
	st, azPlain := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": pluginID, "redirect_uri": extTestRedirect, "scope": "storage:kv",
		"state": "state-plain-1", "code_challenge": challenge, "code_challenge_method": "plain",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, azPlain, "authorize plain PKCE")
	wantErrCode(t, azPlain, "VALIDATION_FAILED")
	// 非 https 非 localhost redirect_uri → 400。
	st, azHTTP := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": pluginID, "redirect_uri": "http://ext.example.test/callback", "scope": "storage:kv",
		"state": "state-http-1", "code_challenge": challenge, "code_challenge_method": "S256",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, azHTTP, "authorize insecure redirect uri")
	wantErrCode(t, azHTTP, "VALIDATION_FAILED")
	// 不存在插件 → 404。
	st, azMissing := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": extPluginID(), "redirect_uri": extTestRedirect, "scope": "storage:kv",
		"state": "state-missing-1", "code_challenge": challenge, "code_challenge_method": "S256",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, azMissing, "authorize unknown plugin")
	wantErrCode(t, azMissing, "NOT_FOUND")

	// 正常授权。
	state := "state-" + strings.ReplaceAll(ids.New(), "-", "")[:16]
	st, az := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": pluginID, "redirect_uri": extTestRedirect, "scope": "storage:kv",
		"state": state, "code_challenge": challenge, "code_challenge_method": "S256",
	}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, az, "oauth authorize")
	code := s(az["code"])
	if !strings.HasPrefix(code, "nsec_") || len(code) != 69 {
		t.Fatalf("unexpected authorization code shape: %q", code)
	}
	if n(az["expires_in"]) != 300 {
		t.Fatalf("expected code expires_in 300, got %v", az["expires_in"])
	}
	redirectTo := s(az["redirect_to"])
	if !strings.HasPrefix(redirectTo, extTestRedirect+"?") || !strings.Contains(redirectTo, "code="+url.QueryEscape(code)) || !strings.Contains(redirectTo, "state="+state) {
		t.Fatalf("unexpected redirect_to: %q", redirectTo)
	}
	// 数据库只存 hash，不存明文 code。
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.oauth_codes WHERE code_hash = $1`, extTokenHash(code)); cnt != 1 {
		t.Fatalf("expected auth code hash row, got %d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.oauth_codes WHERE code_hash = $1`, code); cnt != 0 {
		t.Fatalf("authorization code must not be stored in plaintext")
	}

	// token 端点：缺少 grant_type → 400。
	st, tokMissing := extTokenForm(t, url.Values{"client_id": {pluginID}})
	wantStatus(t, st, 400, tokMissing, "token missing grant_type")
	wantErrCode(t, tokMissing, "VALIDATION_REQUIRED_FIELD")
	st, tokBadGrant := extTokenForm(t, url.Values{"grant_type": {"password"}, "client_id": {pluginID}})
	wantStatus(t, st, 400, tokBadGrant, "token invalid grant_type")
	wantErrCode(t, tokBadGrant, "VALIDATION_FAILED")
	// 缺少 code_verifier → 400。
	st, tokNoVerifier := extTokenForm(t, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {pluginID}, "code": {code}, "redirect_uri": {extTestRedirect},
	})
	wantStatus(t, st, 400, tokNoVerifier, "token missing verifier")
	wantErrCode(t, tokNoVerifier, "VALIDATION_REQUIRED_FIELD")

	// PKCE verifier 错误 → 401，且 code 不被消费。
	wrongVerifier := "w6-wrong-verifier-" + strings.ReplaceAll(ids.New(), "-", "") + strings.ReplaceAll(ids.New(), "-", "")
	st, tokWrong := extTokenForm(t, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {pluginID}, "code": {code},
		"code_verifier": {wrongVerifier}, "redirect_uri": {extTestRedirect},
	})
	wantStatus(t, st, 401, tokWrong, "token with wrong verifier")
	wantErrCode(t, tokWrong, "AUTH_UNAUTHENTICATED")
	// client_id 不匹配 → 401。
	st, tokWrongClient := extTokenForm(t, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {"com.other.client"}, "code": {code},
		"code_verifier": {verifier}, "redirect_uri": {extTestRedirect},
	})
	wantStatus(t, st, 401, tokWrongClient, "token with wrong client_id")
	// redirect_uri 不匹配 → 401。
	st, tokWrongRedirect := extTokenForm(t, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {pluginID}, "code": {code},
		"code_verifier": {verifier}, "redirect_uri": {"https://other.example.test/cb"},
	})
	wantStatus(t, st, 401, tokWrongRedirect, "token with wrong redirect_uri")

	// 正确交换。
	st, tok := extTokenForm(t, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {pluginID}, "code": {code},
		"code_verifier": {verifier}, "redirect_uri": {extTestRedirect},
	})
	wantStatus(t, st, 200, tok, "token exchange")
	access1 := s(tok["access_token"])
	refresh1 := s(tok["refresh_token"])
	if !strings.HasPrefix(access1, "nsat_") || len(access1) != 69 {
		t.Fatalf("unexpected access token shape: %q", access1)
	}
	if !strings.HasPrefix(refresh1, "nsrt_") || len(refresh1) != 69 {
		t.Fatalf("unexpected refresh token shape: %q", refresh1)
	}
	if s(tok["token_type"]) != "Bearer" || n(tok["expires_in"]) != 900 || s(tok["scope"]) != "storage:kv" {
		t.Fatalf("unexpected token response: %v", tok)
	}
	// 令牌只存 hash。
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.tokens WHERE token_hash = $1`, extTokenHash(access1)); cnt != 1 {
		t.Fatalf("expected access token hash row, got %d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.tokens WHERE token_hash = $1`, access1); cnt != 0 {
		t.Fatalf("access token must not be stored in plaintext")
	}
	// 授权码一次性：重放失败。
	st, replay := extTokenForm(t, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {pluginID}, "code": {code},
		"code_verifier": {verifier}, "redirect_uri": {extTestRedirect},
	})
	wantStatus(t, st, 401, replay, "authorization code replay")
	wantErrCode(t, replay, "AUTH_UNAUTHENTICATED")

	// refresh 轮换：旧的立即失效，新的可用。
	st, rotated := extTokenForm(t, url.Values{
		"grant_type": {"refresh_token"}, "client_id": {pluginID}, "refresh_token": {refresh1},
	})
	wantStatus(t, st, 200, rotated, "refresh token rotation")
	access2, refresh2 := s(rotated["access_token"]), s(rotated["refresh_token"])
	if access2 == access1 || refresh2 == refresh1 || access2 == "" || refresh2 == "" {
		t.Fatalf("refresh rotation must issue new tokens: %v", rotated)
	}
	if s(rotated["scope"]) != "storage:kv" {
		t.Fatalf("refreshed token scope mismatch: %v", rotated)
	}
	st, okKV := extKVList(t, access2, "")
	wantStatus(t, st, 200, okKV, "kv list with rotated access token")

	// 旧 refresh 重放 → 401，并撤销整条令牌链（新 access token 也失效）。
	st, reused := extTokenForm(t, url.Values{
		"grant_type": {"refresh_token"}, "client_id": {pluginID}, "refresh_token": {refresh1},
	})
	wantStatus(t, st, 401, reused, "refresh token replay")
	wantErrCode(t, reused, "AUTH_UNAUTHENTICATED")
	st, familyRevoked := extKVList(t, access2, "")
	wantStatus(t, st, 401, familyRevoked, "token family revoked after refresh reuse")
	wantErrCode(t, familyRevoked, "AUTH_UNAUTHENTICATED")

	// 管理员撤销 refresh token：关联 access token 失效。
	access3, refresh3 := extTokenFor(t, adminHdr, pluginID, "storage:kv")
	st, put3 := extKVPut(t, access3, "revoked-kv", map[string]any{"value": 1})
	wantStatus(t, st, 200, put3, "kv put before admin revoke")
	st, rev := api(t, http.MethodPost, "/api/ext/v1/oauth/revoke", map[string]any{"token": refresh3}, adminHdr)
	wantStatus(t, st, 204, rev, "admin revoke token")
	st, afterRevoke := extKVGet(t, access3, "revoked-kv")
	wantStatus(t, st, 401, afterRevoke, "kv get after admin revoke")
	st, refreshRevoked := extTokenRefresh(t, pluginID, refresh3)
	wantStatus(t, st, 401, refreshRevoked, "refresh after admin revoke")
	// 未知 token 撤销幂等 204。
	st, revUnknown := api(t, http.MethodPost, "/api/ext/v1/oauth/revoke", map[string]any{"token": "nsrt_unknown"}, adminHdr)
	wantStatus(t, st, 204, revUnknown, "admin revoke unknown token")
	// 未认证撤销 → 401。
	st, revNoAuth := api(t, http.MethodPost, "/api/ext/v1/oauth/revoke", map[string]any{"token": refresh3}, nil)
	wantStatus(t, st, 401, revNoAuth, "revoke without auth")
	wantErrCode(t, revNoAuth, "AUTH_UNAUTHENTICATED")

	// 扩展自身撤销 refresh token（Bearer access token）。
	access4, refresh4 := extTokenFor(t, adminHdr, pluginID, "storage:kv")
	st, revSelf := api(t, http.MethodPost, "/api/ext/v1/oauth/revoke", map[string]any{"token": refresh4}, bearer(access4))
	wantStatus(t, st, 204, revSelf, "extension self revoke")
	st, afterSelf := extKVList(t, access4, "")
	wantStatus(t, st, 401, afterSelf, "kv list after self revoke")
}

func extTokenForm(t *testing.T, form url.Values) (int, map[string]any) {
	t.Helper()
	st, body, _ := formRequest(t, http.MethodPost, "/api/ext/v1/oauth/token", form, nil)
	return st, body
}

func extTokenRefresh(t *testing.T, clientID, refresh string) (int, map[string]any) {
	t.Helper()
	return extTokenForm(t, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {clientID},
		"refresh_token": {refresh},
	})
}

// UC-EXT-004：scope 强制：无 storage:kv 的令牌访问 KV、无 storage:records 的令牌访问 Records 均 403
// AUTH_INSUFFICIENT_SCOPE 且记录安全审计；无效/过期令牌 401。
func TestExtensionScopeEnforcement(t *testing.T) {
	adminHdr := adminAuth(t)
	pluginID := extPluginID()
	extInstallAndEnable(t, adminHdr, pluginID, "retain")

	kvAccess, _ := extTokenFor(t, adminHdr, pluginID, "storage:kv")
	// 有 storage:kv：KV 可访问（不存在 key 返回 404 而非 403）。
	st, missing := extKVGet(t, kvAccess, "no-such-key")
	wantStatus(t, st, 404, missing, "kv get missing key with scope")
	wantErrCode(t, missing, "NOT_FOUND")
	// 无 storage:records：Records 被拒 403。
	st, recDenied := extRecordCreate(t, kvAccess, "notes", map[string]any{"title": "x"})
	wantStatus(t, st, 403, recDenied, "records create without scope")
	wantErrCode(t, recDenied, "AUTH_INSUFFICIENT_SCOPE")
	st, recListDenied := api(t, http.MethodGet, "/api/ext/v1/data/records/notes", nil, bearer(kvAccess))
	wantStatus(t, st, 403, recListDenied, "records list without scope")
	wantErrCode(t, recListDenied, "AUTH_INSUFFICIENT_SCOPE")
	// 安全审计记录（resource_type=extension_scope, scope=storage:records）。
	deniedCnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'security.access_denied' AND resource_type = 'extension_scope' AND (after_summary->>'scope') = 'storage:records'`, tid())
	if deniedCnt < 1 {
		t.Fatalf("expected extension_scope access_denied audit row for storage:records, got %d", deniedCnt)
	}

	// 仅有 storage:records 的令牌：Records 可访问，KV 403。
	recAccess, _ := extTokenFor(t, adminHdr, pluginID, "storage:records")
	st, recListOK := api(t, http.MethodGet, "/api/ext/v1/data/records/notes", nil, bearer(recAccess))
	wantStatus(t, st, 200, recListOK, "records list with scope")
	st, kvDenied := extKVGet(t, recAccess, "any-key")
	wantStatus(t, st, 403, kvDenied, "kv get without scope")
	wantErrCode(t, kvDenied, "AUTH_INSUFFICIENT_SCOPE")
	kvDeniedCnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'security.access_denied' AND resource_type = 'extension_scope' AND (after_summary->>'scope') = 'storage:kv'`, tid())
	if kvDeniedCnt < 1 {
		t.Fatalf("expected extension_scope access_denied audit row for storage:kv, got %d", kvDeniedCnt)
	}

	// 无令牌 / 伪造令牌 / 管理员 JWT 均不能访问扩展数据 API。
	st, noAuth := api(t, http.MethodGet, "/api/ext/v1/data/kv", nil, nil)
	wantStatus(t, st, 401, noAuth, "kv list without token")
	wantErrCode(t, noAuth, "AUTH_UNAUTHENTICATED")
	st, fake := api(t, http.MethodGet, "/api/ext/v1/data/kv", nil, bearer("nsat_deadbeefdeadbeef"))
	wantStatus(t, st, 401, fake, "kv list with fake token")
	wantErrCode(t, fake, "AUTH_UNAUTHENTICATED")
	st, adminToken := api(t, http.MethodGet, "/api/ext/v1/data/kv", nil, adminHdr)
	wantStatus(t, st, 401, adminToken, "kv list with admin token")
	wantErrCode(t, adminToken, "AUTH_UNAUTHENTICATED")

	// 过期 access token → 401 AUTH_TOKEN_EXPIRED。
	expiredAccess, _ := extTokenFor(t, adminHdr, pluginID, "storage:kv")
	sqlExec(t, `UPDATE extension.tokens SET expires_at = now() - interval '1 minute' WHERE tenant_id = $1::uuid AND token_hash = $2`, tid(), extTokenHash(expiredAccess))
	st, expired := extKVGet(t, expiredAccess, "any-key")
	wantStatus(t, st, 401, expired, "kv get with expired token")
	wantErrCode(t, expired, "AUTH_TOKEN_EXPIRED")
}

// UC-EXT-005：KV PUT/GET/列表/前缀/游标/删除；TTL 过期后视为不存在；key 校验；配额超限 413。
func TestExtensionKVAPI(t *testing.T) {
	adminHdr := adminAuth(t)
	pluginID := extPluginID()
	instID := extInstallAndEnable(t, adminHdr, pluginID, "retain")
	access, _ := extTokenFor(t, adminHdr, pluginID, "storage:kv")

	// PUT → GET。
	st, put := extKVPut(t, access, "profile", map[string]any{"value": map[string]any{"name": "Alice", "n": 1}})
	wantStatus(t, st, 200, put, "kv put profile")
	if s(put["key"]) != "profile" || s(put["updated_at"]) == "" {
		t.Fatalf("unexpected kv put response: %v", put)
	}
	val := m(put["value"])
	if s(val["name"]) != "Alice" || n(val["n"]) != 1 {
		t.Fatalf("unexpected kv value: %v", put)
	}
	st, got := extKVGet(t, access, "profile")
	wantStatus(t, st, 200, got, "kv get profile")
	if s(m(got["value"])["name"]) != "Alice" {
		t.Fatalf("unexpected kv get value: %v", got)
	}

	// 缺失 Idempotency-Key → 400；缺失 value → 400。
	st, noKey := api(t, http.MethodPut, "/api/ext/v1/data/kv/profile", map[string]any{"value": 1}, bearer(access))
	wantStatus(t, st, 400, noKey, "kv put without idempotency key")
	wantErrCode(t, noKey, "VALIDATION_REQUIRED_FIELD")
	st, noVal := api(t, http.MethodPut, "/api/ext/v1/data/kv/no-value", map[string]any{}, with(bearer(access), "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, noVal, "kv put missing value")
	wantErrCode(t, noVal, "VALIDATION_REQUIRED_FIELD")

	// 更多 key 用于列表/前缀/游标。
	st, p1 := extKVPut(t, access, "a:b", map[string]any{"value": "plain-string"})
	wantStatus(t, st, 200, p1, "kv put a:b")
	st, p2 := extKVPut(t, access, "other", map[string]any{"value": 42})
	wantStatus(t, st, 200, p2, "kv put other")
	st, p3 := extKVPut(t, access, "tmp.1", map[string]any{"value": []any{1, 2, 3}})
	wantStatus(t, st, 200, p3, "kv put tmp.1")

	// 列表：按 key 升序，limit=2 两页。
	st, l1 := extKVList(t, access, "?limit=2")
	wantStatus(t, st, 200, l1, "kv list page1")
	items1 := list(l1["items"])
	if len(items1) != 2 || s(m(items1[0])["key"]) != "a:b" || s(m(items1[1])["key"]) != "other" {
		t.Fatalf("unexpected kv list page1: %v", l1)
	}
	if s(m(items1[0])["value"]) != "plain-string" {
		t.Fatalf("unexpected kv string value: %v", items1[0])
	}
	next := s(l1["next_cursor"])
	if next == "" {
		t.Fatalf("expected next_cursor on page1: %v", l1)
	}
	st, l2 := extKVList(t, access, "?limit=2&cursor="+url.QueryEscape(next))
	wantStatus(t, st, 200, l2, "kv list page2")
	items2 := list(l2["items"])
	if len(items2) != 2 || s(m(items2[0])["key"]) != "profile" || s(m(items2[1])["key"]) != "tmp.1" {
		t.Fatalf("unexpected kv list page2: %v", l2)
	}
	if v, ok := l2["next_cursor"]; !ok || v != nil {
		t.Fatalf("expected next_cursor null on last page, got %v", l2)
	}

	// 前缀过滤。
	st, pref := extKVList(t, access, "?prefix=p")
	wantStatus(t, st, 200, pref, "kv list prefix p")
	pi := list(pref["items"])
	if len(pi) != 1 || s(m(pi[0])["key"]) != "profile" {
		t.Fatalf("unexpected prefix list: %v", pref)
	}
	st, prefColon := extKVList(t, access, "?prefix=a:")
	wantStatus(t, st, 200, prefColon, "kv list prefix a:")
	if len(list(prefColon["items"])) != 1 || s(m(list(prefColon["items"])[0])["key"]) != "a:b" {
		t.Fatalf("unexpected prefix list a:: %v", prefColon)
	}
	// LIKE 通配符转义：prefix "%" 不应匹配所有 key。
	st, prefPct := extKVList(t, access, "?prefix=%25")
	wantStatus(t, st, 200, prefPct, "kv list prefix percent")
	if len(list(prefPct["items"])) != 0 {
		t.Fatalf("percent prefix must be escaped, got %v", prefPct)
	}

	// 非法 key → 400。
	st, badKey := extKVPut(t, access, "bad!key", map[string]any{"value": 1})
	wantStatus(t, st, 400, badKey, "kv put invalid key")
	wantErrCode(t, badKey, "VALIDATION_FAILED")
	st, badGet := extKVGet(t, access, "bad!key")
	wantStatus(t, st, 400, badGet, "kv get invalid key")
	wantErrCode(t, badGet, "VALIDATION_FAILED")
	// 非法 ttl → 400；超大 value → 413。
	st, badTTL := extKVPut(t, access, "ttl-zero", map[string]any{"value": 1, "ttl_seconds": 0})
	wantStatus(t, st, 400, badTTL, "kv put ttl 0")
	wantErrCode(t, badTTL, "VALIDATION_FAILED")
	st, bigVal := extKVPut(t, access, "big-value", map[string]any{"value": strings.Repeat("x", 70*1024)})
	wantStatus(t, st, 413, bigVal, "kv put oversized value")
	wantErrCode(t, bigVal, "EXT_QUOTA_EXCEEDED")

	// TTL 过期：写入后过期时间已过 → GET 404、列表不返回。
	st, ttl := extKVPut(t, access, "expiring", map[string]any{"value": "soon", "ttl_seconds": 60})
	wantStatus(t, st, 200, ttl, "kv put ttl")
	if ttl["expires_at"] == nil {
		t.Fatalf("expected expires_at for ttl entry: %v", ttl)
	}
	sqlExec(t, `UPDATE extension.kv_entries SET expires_at = now() - interval '1 second' WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND key = 'expiring'`, tid(), instID)
	st, expiredGet := extKVGet(t, access, "expiring")
	wantStatus(t, st, 404, expiredGet, "kv get expired")
	wantErrCode(t, expiredGet, "NOT_FOUND")
	st, expiredList := extKVList(t, access, "?prefix=expiring")
	wantStatus(t, st, 200, expiredList, "kv list expired")
	if len(list(expiredList["items"])) != 0 {
		t.Fatalf("expired kv must not be listed: %v", expiredList)
	}

	// DELETE 幂等 204。
	st, del := extKVDelete(t, access, "profile")
	wantStatus(t, st, 204, del, "kv delete profile")
	st, gone := extKVGet(t, access, "profile")
	wantStatus(t, st, 404, gone, "kv get deleted")
	st, delAgain := extKVDelete(t, access, "profile")
	wantStatus(t, st, 204, delAgain, "kv delete again idempotent")
	st, delNoKey := api(t, http.MethodDelete, "/api/ext/v1/data/kv/other", nil, bearer(access))
	wantStatus(t, st, 400, delNoKey, "kv delete without idempotency key")
	wantErrCode(t, delNoKey, "VALIDATION_REQUIRED_FIELD")

	// 配额：1000 条/installation；超限 413；更新已有 key 不受影响；删除后可再写入。
	qPlugin := extPluginID()
	qInst := extInstallAndEnable(t, adminHdr, qPlugin, "retain")
	qAccess, _ := extTokenFor(t, adminHdr, qPlugin, "storage:kv")
	sqlExec(t, `INSERT INTO extension.kv_entries (tenant_id, id, installation_id, plugin_id, key, value)
		SELECT $1::uuid, gen_random_uuid(), $2::uuid, $3, 'q-' || lpad(g::text, 5, '0'), '1'::jsonb
		FROM generate_series(1, 1000) AS g`, tid(), qInst, qPlugin)
	st, overQuota := extKVPut(t, qAccess, "q-new", map[string]any{"value": 1})
	wantStatus(t, st, 413, overQuota, "kv put over quota")
	wantErrCode(t, overQuota, "EXT_QUOTA_EXCEEDED")
	st, updateExisting := extKVPut(t, qAccess, "q-00001", map[string]any{"value": 2})
	wantStatus(t, st, 200, updateExisting, "kv update existing at quota")
	st, delQ := extKVDelete(t, qAccess, "q-00001")
	wantStatus(t, st, 204, delQ, "kv delete to free quota")
	st, afterFree := extKVPut(t, qAccess, "q-new", map[string]any{"value": 1})
	wantStatus(t, st, 200, afterFree, "kv put after freeing quota")
}

// UC-EXT-006：Records 创建（Manifest 声明 schema 校验）/列表游标/单条读取/整体替换 PATCH/删除；
// 未声明 collection 400 EXT_COLLECTION_UNKNOWN；配额 413。
func TestExtensionRecordsAPI(t *testing.T) {
	adminHdr := adminAuth(t)
	pluginID := extPluginID()
	extInstallAndEnable(t, adminHdr, pluginID, "retain")
	access, _ := extTokenFor(t, adminHdr, pluginID, "storage:records")

	// 缺失 Idempotency-Key → 400。
	st, noKey := api(t, http.MethodPost, "/api/ext/v1/data/records/notes", map[string]any{"data": map[string]any{"title": "x"}}, bearer(access))
	wantStatus(t, st, 400, noKey, "record create without idempotency key")
	wantErrCode(t, noKey, "VALIDATION_REQUIRED_FIELD")

	// schema 校验：符合通过，不符合 400。
	st, rec1 := extRecordCreate(t, access, "notes", map[string]any{"title": "first", "qty": 2})
	wantStatus(t, st, 201, rec1, "record create")
	rec1ID := s(rec1["id"])
	if !ids.Valid(rec1ID) || s(rec1["collection"]) != "notes" {
		t.Fatalf("unexpected record create response: %v", rec1)
	}
	if s(m(rec1["data"])["title"]) != "first" || n(m(rec1["data"])["qty"]) != 2 {
		t.Fatalf("unexpected record data: %v", rec1)
	}
	if s(rec1["created_at"]) == "" || s(rec1["updated_at"]) == "" {
		t.Fatalf("record timestamps missing: %v", rec1)
	}
	invalidPayloads := []map[string]any{
		{"title": ""},
		{"qty": 1},
		{"title": "x", "extra": true},
		{"title": "x", "qty": "two"},
		{"title": "x", "qty": 0},
	}
	for i, payload := range invalidPayloads {
		st, bad := extRecordCreate(t, access, "notes", payload)
		wantStatus(t, st, 400, bad, "record create invalid payload "+itoa(int64(i)))
		wantErrCode(t, bad, "VALIDATION_FAILED")
	}
	// data 非对象 / 缺失 → 400。
	st, nonObj := api(t, http.MethodPost, "/api/ext/v1/data/records/notes", map[string]any{"data": "text"}, with(bearer(access), "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, nonObj, "record create non-object data")
	st, missingData := api(t, http.MethodPost, "/api/ext/v1/data/records/notes", map[string]any{}, with(bearer(access), "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, missingData, "record create missing data")
	wantErrCode(t, missingData, "VALIDATION_REQUIRED_FIELD")

	// 未声明 collection → 400 EXT_COLLECTION_UNKNOWN。
	st, unknownCreate := extRecordCreate(t, access, "unknown_coll", map[string]any{"title": "x"})
	wantStatus(t, st, 400, unknownCreate, "record create undeclared collection")
	wantErrCode(t, unknownCreate, "EXT_COLLECTION_UNKNOWN")
	st, unknownList := api(t, http.MethodGet, "/api/ext/v1/data/records/unknown_coll", nil, bearer(access))
	wantStatus(t, st, 400, unknownList, "record list undeclared collection")
	wantErrCode(t, unknownList, "EXT_COLLECTION_UNKNOWN")

	// 再创建两条，验证分页顺序（created_at DESC, id DESC）。
	st, rec2 := extRecordCreate(t, access, "notes", map[string]any{"title": "second"})
	wantStatus(t, st, 201, rec2, "record create 2")
	st, rec3 := extRecordCreate(t, access, "notes", map[string]any{"title": "third", "qty": 3})
	wantStatus(t, st, 201, rec3, "record create 3")

	st, page1 := api(t, http.MethodGet, "/api/ext/v1/data/records/notes?limit=2", nil, bearer(access))
	wantStatus(t, st, 200, page1, "record list page1")
	p1items := list(page1["items"])
	if len(p1items) != 2 || s(m(p1items[0])["id"]) != s(rec3["id"]) || s(m(p1items[1])["id"]) != s(rec2["id"]) {
		t.Fatalf("unexpected records page1: %v", page1)
	}
	next := s(page1["next_cursor"])
	if next == "" {
		t.Fatalf("expected records next_cursor: %v", page1)
	}
	st, page2 := api(t, http.MethodGet, "/api/ext/v1/data/records/notes?limit=2&cursor="+url.QueryEscape(next), nil, bearer(access))
	wantStatus(t, st, 200, page2, "record list page2")
	p2items := list(page2["items"])
	if len(p2items) != 1 || s(m(p2items[0])["id"]) != rec1ID {
		t.Fatalf("unexpected records page2: %v", page2)
	}
	if v, ok := page2["next_cursor"]; !ok || v != nil {
		t.Fatalf("expected next_cursor null on last records page, got %v", page2)
	}

	// 单条读取。
	st, got := api(t, http.MethodGet, "/api/ext/v1/data/records/notes/"+rec1ID, nil, bearer(access))
	wantStatus(t, st, 200, got, "record get")
	if s(m(got["data"])["title"]) != "first" {
		t.Fatalf("unexpected record get: %v", got)
	}
	st, notFound := api(t, http.MethodGet, "/api/ext/v1/data/records/notes/"+ids.New(), nil, bearer(access))
	wantStatus(t, st, 404, notFound, "record get missing")
	wantErrCode(t, notFound, "NOT_FOUND")
	st, badID := api(t, http.MethodGet, "/api/ext/v1/data/records/notes/not-a-uuid", nil, bearer(access))
	wantStatus(t, st, 400, badID, "record get invalid id")
	wantErrCode(t, badID, "VALIDATION_INVALID_FORMAT")

	// PATCH 整体替换（按 schema 校验）。
	st, patched := api(t, http.MethodPatch, "/api/ext/v1/data/records/notes/"+rec1ID, map[string]any{
		"data": map[string]any{"title": "updated", "qty": 5},
	}, with(bearer(access), "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, patched, "record patch")
	if s(m(patched["data"])["title"]) != "updated" || n(m(patched["data"])["qty"]) != 5 {
		t.Fatalf("unexpected patched record: %v", patched)
	}
	if _, hasExtra := m(patched["data"])["extra"]; hasExtra {
		t.Fatalf("patch must replace data entirely: %v", patched)
	}
	st, badPatch := api(t, http.MethodPatch, "/api/ext/v1/data/records/notes/"+rec1ID, map[string]any{
		"data": map[string]any{"qty": -1},
	}, with(bearer(access), "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, badPatch, "record patch invalid schema")
	wantErrCode(t, badPatch, "VALIDATION_FAILED")
	st, patchMissing := api(t, http.MethodPatch, "/api/ext/v1/data/records/notes/"+ids.New(), map[string]any{
		"data": map[string]any{"title": "x"},
	}, with(bearer(access), "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, patchMissing, "record patch missing")
	st, patchNoKey := api(t, http.MethodPatch, "/api/ext/v1/data/records/notes/"+rec1ID, map[string]any{
		"data": map[string]any{"title": "x"},
	}, bearer(access))
	wantStatus(t, st, 400, patchNoKey, "record patch without idempotency key")
	wantErrCode(t, patchNoKey, "VALIDATION_REQUIRED_FIELD")

	// DELETE 幂等 204。
	st, del := api(t, http.MethodDelete, "/api/ext/v1/data/records/notes/"+rec1ID, nil, with(bearer(access), "Idempotency-Key", idemKey()))
	wantStatus(t, st, 204, del, "record delete")
	st, gone := api(t, http.MethodGet, "/api/ext/v1/data/records/notes/"+rec1ID, nil, bearer(access))
	wantStatus(t, st, 404, gone, "record get after delete")
	st, delAgain := api(t, http.MethodDelete, "/api/ext/v1/data/records/notes/"+rec1ID, nil, with(bearer(access), "Idempotency-Key", idemKey()))
	wantStatus(t, st, 204, delAgain, "record delete idempotent")
	st, delNoKey := api(t, http.MethodDelete, "/api/ext/v1/data/records/notes/"+rec1ID, nil, bearer(access))
	wantStatus(t, st, 400, delNoKey, "record delete without idempotency key")
	wantErrCode(t, delNoKey, "VALIDATION_REQUIRED_FIELD")

	// 配额：每 collection 1000 条；超限 413 EXT_QUOTA_EXCEEDED。
	qPlugin := extPluginID()
	qInst := extInstallAndEnable(t, adminHdr, qPlugin, "retain")
	qAccess, _ := extTokenFor(t, adminHdr, qPlugin, "storage:records")
	sqlExec(t, `INSERT INTO extension.records (tenant_id, id, installation_id, plugin_id, collection, data)
		SELECT $1::uuid, gen_random_uuid(), $2::uuid, $3, 'notes', '{"title":"bulk"}'::jsonb
		FROM generate_series(1, 1000)`, tid(), qInst, qPlugin)
	st, overQuota := extRecordCreate(t, qAccess, "notes", map[string]any{"title": "overflow"})
	wantStatus(t, st, 413, overQuota, "record create over quota")
	wantErrCode(t, overQuota, "EXT_QUOTA_EXCEEDED")
}

// UC-EXT-007：租户与 installation 隔离：不同租户/不同 installation 的令牌无法读写对方的 KV/Records/installation。
func TestExtensionTenantAndInstallationIsolation(t *testing.T) {
	adminHdr := adminAuth(t)

	// 租户 A（默认租户）：API 安装并启用。
	pluginA := extPluginID()
	instA := extInstallAndEnable(t, adminHdr, pluginA, "retain")
	accessA, _ := extTokenFor(t, adminHdr, pluginA, "storage:kv storage:records")
	st, putA := extKVPut(t, accessA, "shared-key", map[string]any{"value": "tenant-a"})
	wantStatus(t, st, 200, putA, "tenant A kv put")
	st, putAOnly := extKVPut(t, accessA, "only-a-key", map[string]any{"value": "a-only"})
	wantStatus(t, st, 200, putAOnly, "tenant A kv put only-a-key")
	st, recA := extRecordCreate(t, accessA, "notes", map[string]any{"title": "tenant-a-note"})
	wantStatus(t, st, 201, recA, "tenant A record create")
	recAID := s(recA["id"])

	// 租户 B：通过服务层安装/启用/授权/发令牌（租户来自 ctx，绝不信任请求头）。
	tenantB := ids.New()
	ctxB := tenant.WithTenant(context.Background(), tenantB)
	pluginB := extPluginID()
	rawB, err := json.Marshal(extBaseManifest(pluginB, "retain"))
	if err != nil {
		t.Fatalf("marshal manifest B: %v", err)
	}
	instB, err := env.srv.Extensions.Install(ctxB, extapp.InstallInput{ManifestRaw: rawB, Source: "tenant-b"})
	if err != nil {
		t.Fatalf("tenant B install: %v", err)
	}
	if instB.TenantID != tenantB {
		t.Fatalf("tenant B installation tenant mismatch: %s vs %s", instB.TenantID, tenantB)
	}
	if _, err := env.srv.Extensions.Enable(ctxB, instB.ID, "", "", ""); err != nil {
		t.Fatalf("tenant B enable: %v", err)
	}
	verifierB, challengeB := extPKCE()
	azB, err := env.srv.Extensions.Authorize(ctxB, extapp.AuthorizeInput{
		PluginID: pluginB, RedirectURI: extTestRedirect, Scope: "storage:kv storage:records",
		State: "state-tenant-b", CodeChallenge: challengeB, CodeChallengeMethod: "S256",
	})
	if err != nil {
		t.Fatalf("tenant B authorize: %v", err)
	}
	pairB, err := env.srv.Extensions.ExchangeToken(ctxB, extapp.TokenInput{
		GrantType: "authorization_code", ClientID: pluginB, Code: azB.Code,
		CodeVerifier: verifierB, RedirectURI: extTestRedirect,
	})
	if err != nil {
		t.Fatalf("tenant B exchange token: %v", err)
	}
	accessB := pairB.AccessToken
	tcB, err := env.srv.Extensions.AuthenticateAccessToken(ctxB, accessB)
	if err != nil {
		t.Fatalf("tenant B authenticate token: %v", err)
	}
	if tcB.TenantID != tenantB || tcB.InstallationID != instB.ID || tcB.PluginID != pluginB {
		t.Fatalf("tenant B token context mismatch: %+v", tcB)
	}
	ctxTB := extapp.WithTokenContext(tenant.WithTenant(context.Background(), tcB.TenantID), *tcB)
	if _, err := env.srv.Extensions.KVPut(ctxTB, "shared-key", json.RawMessage(`"tenant-b"`), nil); err != nil {
		t.Fatalf("tenant B kv put: %v", err)
	}
	if _, err := env.srv.Extensions.KVPut(ctxTB, "only-b-key", json.RawMessage(`"b-only"`), nil); err != nil {
		t.Fatalf("tenant B kv put only-b-key: %v", err)
	}
	if _, err := env.srv.Extensions.RecordCreate(ctxTB, "notes", json.RawMessage(`{"title":"tenant-b-note"}`)); err != nil {
		t.Fatalf("tenant B record create: %v", err)
	}

	// 同 key 各自读写互不串租户。
	st, getA := extKVGet(t, accessA, "shared-key")
	wantStatus(t, st, 200, getA, "tenant A get shared-key")
	if s(getA["value"]) != "tenant-a" {
		t.Fatalf("tenant A shared-key leaked: %v", getA)
	}
	st, getB := extKVGet(t, accessB, "shared-key")
	wantStatus(t, st, 200, getB, "tenant B get shared-key")
	if s(getB["value"]) != "tenant-b" {
		t.Fatalf("tenant B shared-key mismatch: %v", getB)
	}
	st, crossB := extKVGet(t, accessB, "only-a-key")
	wantStatus(t, st, 404, crossB, "tenant B read tenant A kv")
	wantErrCode(t, crossB, "NOT_FOUND")
	st, crossA := extKVGet(t, accessA, "only-b-key")
	wantStatus(t, st, 404, crossA, "tenant A read tenant B kv")
	wantErrCode(t, crossA, "NOT_FOUND")

	// Records 跨租户不可见。
	st, getRecA := api(t, http.MethodGet, "/api/ext/v1/data/records/notes/"+recAID, nil, bearer(accessA))
	wantStatus(t, st, 200, getRecA, "tenant A get own record")
	st, crossRec := api(t, http.MethodGet, "/api/ext/v1/data/records/notes/"+recAID, nil, bearer(accessB))
	wantStatus(t, st, 404, crossRec, "tenant B get tenant A record")
	wantErrCode(t, crossRec, "NOT_FOUND")
	st, listRecA := api(t, http.MethodGet, "/api/ext/v1/data/records/notes", nil, bearer(accessA))
	wantStatus(t, st, 200, listRecA, "tenant A list records")
	if len(list(listRecA["items"])) != 1 || s(m(list(listRecA["items"])[0])["id"]) != recAID {
		t.Fatalf("tenant A records list leaked: %v", listRecA)
	}
	st, listRecB := api(t, http.MethodGet, "/api/ext/v1/data/records/notes", nil, bearer(accessB))
	wantStatus(t, st, 200, listRecB, "tenant B list records")
	if len(list(listRecB["items"])) != 1 || s(m(m(list(listRecB["items"])[0])["data"])["title"]) != "tenant-b-note" {
		t.Fatalf("tenant B records list leaked: %v", listRecB)
	}

	// installation 读取隔离：只能读自己。
	st, instReadB := api(t, http.MethodGet, "/api/ext/v1/installations/"+instB.ID, nil, bearer(accessB))
	wantStatus(t, st, 200, instReadB, "tenant B read own installation")
	if s(instReadB["plugin_id"]) != pluginB || s(instReadB["status"]) != "enabled" {
		t.Fatalf("unexpected tenant B installation: %v", instReadB)
	}
	st, crossInstA := api(t, http.MethodGet, "/api/ext/v1/installations/"+instB.ID, nil, bearer(accessA))
	wantStatus(t, st, 404, crossInstA, "tenant A read tenant B installation")
	st, crossInstB := api(t, http.MethodGet, "/api/ext/v1/installations/"+instA, nil, bearer(accessB))
	wantStatus(t, st, 404, crossInstB, "tenant B read tenant A installation")

	// 管理端默认租户看不到租户 B 的 installation。
	st, adminCross := api(t, http.MethodGet, "/api/admin/v1/extensions/"+instB.ID, nil, adminHdr)
	wantStatus(t, st, 404, adminCross, "admin get cross-tenant installation")
	wantErrCode(t, adminCross, "NOT_FOUND")
	st, adminList := api(t, http.MethodGet, "/api/admin/v1/extensions?limit=100", nil, adminHdr)
	wantStatus(t, st, 200, adminList, "admin list installations")
	for _, it := range list(adminList["items"]) {
		if s(m(it)["id"]) == instB.ID {
			t.Fatalf("tenant B installation leaked into default tenant admin list: %v", adminList)
		}
	}

	// 同租户不同 installation 之间同样隔离。
	pluginA2 := extPluginID()
	instA2 := extInstallAndEnable(t, adminHdr, pluginA2, "retain")
	accessA2, _ := extTokenFor(t, adminHdr, pluginA2, "storage:kv storage:records")
	st, a2KV := extKVGet(t, accessA2, "shared-key")
	wantStatus(t, st, 404, a2KV, "installation A2 read A1 kv")
	wantErrCode(t, a2KV, "NOT_FOUND")
	st, a2Rec := api(t, http.MethodGet, "/api/ext/v1/data/records/notes/"+recAID, nil, bearer(accessA2))
	wantStatus(t, st, 404, a2Rec, "installation A2 read A1 record")
	st, a2KvList := extKVList(t, accessA2, "")
	wantStatus(t, st, 200, a2KvList, "installation A2 kv list")
	if len(list(a2KvList["items"])) != 0 {
		t.Fatalf("installation A2 kv list leaked: %v", a2KvList)
	}
	st, a2RecList := api(t, http.MethodGet, "/api/ext/v1/data/records/notes", nil, bearer(accessA2))
	wantStatus(t, st, 200, a2RecList, "installation A2 record list")
	if len(list(a2RecList["items"])) != 0 {
		t.Fatalf("installation A2 record list leaked: %v", a2RecList)
	}
	st, a2Inst := api(t, http.MethodGet, "/api/ext/v1/installations/"+instA, nil, bearer(accessA2))
	wantStatus(t, st, 404, a2Inst, "installation A2 read A1 installation")

	// 数据库行绑定 tenant_id + installation_id + plugin_id。
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.kv_entries WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3`, tenantB, instB.ID, pluginB); cnt != 2 {
		t.Fatalf("expected 2 tenant B kv rows, got %d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.kv_entries WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3`, tid(), instA, pluginA); cnt != 2 {
		t.Fatalf("expected 2 tenant A kv rows, got %d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.records WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3`, tenantB, instB.ID, pluginB); cnt != 1 {
		t.Fatalf("expected 1 tenant B record row, got %d", cnt)
	}
	if cnt := sqlInt(t, `SELECT count(*) FROM extension.records WHERE tenant_id = $1::uuid AND installation_id = $2::uuid AND plugin_id = $3`, tid(), instA, pluginA); cnt != 1 {
		t.Fatalf("expected 1 tenant A record row, got %d", cnt)
	}
	_ = instA2
}

// UC-EXT-008：GET /api/ext/v1/installations/{installationId}：
// 扩展令牌仅可读自己（读他人 404）；管理员 extensions:manage 可读；无权限 403；未认证 401。
func TestExtensionInstallationReadPermissions(t *testing.T) {
	adminHdr := adminAuth(t)

	plugin1 := extPluginID()
	inst1 := extInstallAndEnable(t, adminHdr, plugin1, "retain")
	plugin2 := extPluginID()
	inst2 := extInstallAndEnable(t, adminHdr, plugin2, "retain")
	access1, _ := extTokenFor(t, adminHdr, plugin1, "storage:kv")

	// 扩展令牌读自己：capabilities 返回 granted_capabilities 摘要。
	st, own := api(t, http.MethodGet, "/api/ext/v1/installations/"+inst1, nil, bearer(access1))
	wantStatus(t, st, 200, own, "extension read own installation")
	if s(own["id"]) != inst1 || s(own["plugin_id"]) != plugin1 {
		t.Fatalf("unexpected installation content: %v", own)
	}
	if s(own["status"]) != "enabled" || s(own["version"]) != "1.2.3" || s(own["runtime_type"]) != "remote" {
		t.Fatalf("unexpected installation fields: %v", own)
	}
	if s(own["installed_at"]) == "" {
		t.Fatalf("installation installed_at missing: %v", own)
	}
	capsOwn := list(own["capabilities"])
	if len(capsOwn) != 2 || s(capsOwn[0]) != "storage:kv" || s(capsOwn[1]) != "storage:records" {
		t.Fatalf("installation capabilities should expose granted scopes: %v", own)
	}
	allowedKeys := map[string]bool{
		"id": true, "plugin_id": true, "version": true, "runtime_type": true, "status": true,
		"capabilities": true, "installed_at": true, "updated_at": true,
	}
	for k := range own {
		if !allowedKeys[k] {
			t.Fatalf("unexpected field %q in installation response: %v", k, own)
		}
	}

	// 扩展令牌读他人 → 404。
	st, other := api(t, http.MethodGet, "/api/ext/v1/installations/"+inst2, nil, bearer(access1))
	wantStatus(t, st, 404, other, "extension read other installation")
	wantErrCode(t, other, "NOT_FOUND")

	// 管理员（extensions:manage）可读任意本租户 installation。
	st, adminRead := api(t, http.MethodGet, "/api/ext/v1/installations/"+inst1, nil, adminHdr)
	wantStatus(t, st, 200, adminRead, "admin read installation via ext api")
	if s(adminRead["plugin_id"]) != plugin1 {
		t.Fatalf("unexpected admin installation read: %v", adminRead)
	}
	st, adminRead2 := api(t, http.MethodGet, "/api/ext/v1/installations/"+inst2, nil, adminHdr)
	wantStatus(t, st, 200, adminRead2, "admin read second installation")
	st, adminMissing := api(t, http.MethodGet, "/api/ext/v1/installations/"+ids.New(), nil, adminHdr)
	wantStatus(t, st, 404, adminMissing, "admin read missing installation")
	wantErrCode(t, adminMissing, "NOT_FOUND")
	// 管理端详情接口同样可读。
	st, adminDetail := api(t, http.MethodGet, "/api/admin/v1/extensions/"+inst1, nil, adminHdr)
	wantStatus(t, st, 200, adminDetail, "admin detail")
	st, adminDetailMissing := api(t, http.MethodGet, "/api/admin/v1/extensions/"+ids.New(), nil, adminHdr)
	wantStatus(t, st, 404, adminDetailMissing, "admin detail missing")
	wantErrCode(t, adminDetailMissing, "NOT_FOUND")

	// 未认证 → 401。
	st, noAuth := api(t, http.MethodGet, "/api/ext/v1/installations/"+inst1, nil, nil)
	wantStatus(t, st, 401, noAuth, "installation read without auth")
	wantErrCode(t, noAuth, "AUTH_UNAUTHENTICATED")

	// 只有 extensions:install 权限的管理员：可 approve authorize，但读/列 installation 403（需要 manage）。
	email := "ext-installer-" + strings.ReplaceAll(ids.New(), "-", "")[:10] + "@admin.example.test"
	createLimitedAdmin(t, email, "installer-pass-123", "ext_installer_role", []string{"extensions:install"})
	st, login := api(t, http.MethodPost, "/api/admin/v1/auth/login", map[string]any{"email": email, "password": "installer-pass-123"}, nil)
	wantStatus(t, st, 200, login, "installer admin login")
	installerHdr := bearer(s(login["access_token"]))
	st, installerRead := api(t, http.MethodGet, "/api/ext/v1/installations/"+inst1, nil, installerHdr)
	wantStatus(t, st, 403, installerRead, "installer admin read installation")
	wantErrCode(t, installerRead, "AUTH_FORBIDDEN")
	st, installerList := api(t, http.MethodGet, "/api/admin/v1/extensions", nil, installerHdr)
	wantStatus(t, st, 403, installerList, "installer admin list extensions")
	wantErrCode(t, installerList, "AUTH_FORBIDDEN")
	_, challenge := extPKCE()
	st, installerAz := api(t, http.MethodPost, "/api/ext/v1/oauth/authorize", map[string]any{
		"plugin_id": plugin1, "redirect_uri": extTestRedirect, "scope": "storage:kv",
		"state": "state-installer-1", "code_challenge": challenge, "code_challenge_method": "S256",
	}, with(installerHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, installerAz, "installer admin authorize")
}
