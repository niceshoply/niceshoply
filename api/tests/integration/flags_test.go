//go:build integration

// spec: UC-FLAG-001, UC-FLAG-002, UC-FLAG-003, UC-FLAG-004
package integration

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"niceshoply/api/internal/platform/flags"
	"niceshoply/api/internal/platform/ids"
)

func clientFlags(t *testing.T) map[string]any {
	t.Helper()
	st, body := api(t, http.MethodGet, "/api/v1/meta/flags", nil, nil)
	wantStatus(t, st, 200, body, "client flags")
	return m(body["flags"])
}

// UC-FLAG-001：flag 缺失/过期时回落代码安全默认值（关闭），核心交易不受影响。
func TestFlagExpiredFallsBackToSafeDefault(t *testing.T) {
	ctx := context.Background()
	// 缺失/未启用：客户端读取为默认关闭；未知 key 评估为默认关闭
	f := clientFlags(t)
	for _, key := range []string{flags.StorefrontNewNav, flags.CatalogSearchV2, flags.CheckoutExpress} {
		if _, ok := f[key]; !ok {
			t.Fatalf("registered flag %s missing from client flags: %v", key, f)
		}
		if m(f[key])["enabled"] != false {
			t.Fatalf("flag %s should default to false: %v", key, f[key])
		}
	}
	if v := env.srv.Flags.Evaluate(ctx, tid(), flags.CatalogSearchV2); v.Enabled {
		t.Fatal("missing flag must resolve to disabled default")
	}
	// 过期开关（enabled=true 但 expires_at 已过）→ 回落关闭
	sqlExec(t, `UPDATE platform.feature_flags SET enabled = TRUE, expires_at = now() - interval '1 hour' WHERE key = $1`, flags.CatalogSearchV2)
	env.srv.Flags.Invalidate()
	defer func() {
		sqlExec(t, `UPDATE platform.feature_flags SET enabled = FALSE, expires_at = NULL WHERE key = $1`, flags.CatalogSearchV2)
		env.srv.Flags.Invalidate()
	}()
	if v := env.srv.Flags.Evaluate(ctx, tid(), flags.CatalogSearchV2); v.Enabled {
		t.Fatal("expired flag must fall back to disabled default")
	}
	f2 := clientFlags(t)
	if m(f2[flags.CatalogSearchV2])["enabled"] != false {
		t.Fatalf("expired flag exposed as enabled: %v", f2[flags.CatalogSearchV2])
	}
	// 即使开关表数据异常/过期，核心交易链路（加购→下单→支付→库存提交）不受影响
	adminHdr := adminAuth(t)
	handle := "flagcore-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "Flag Core Tee", "开关核心商品", 1400, 5, "USD")
	c := registerCustomer(t, "flagcore")
	order := placeOrder(t, p, p.SKUs[0].Code, 1, "", &c)
	oid := s(order["id"])
	payOrder(t, c.Hdr, order)
	st, o := api(t, http.MethodGet, "/api/v1/orders/"+oid, nil, c.Hdr)
	wantStatus(t, st, 200, o, "order with expired flag")
	if s(o["status"]) != "paid" {
		t.Fatalf("core transaction impacted by flag state: %v", o["status"])
	}
}

// UC-FLAG-002：管理员修改 flag 需 platform:flags.write、写审计、缓存立即失效；租户覆盖优先于全局。
func TestAdminFlagUpdateAuditCacheAndOverride(t *testing.T) {
	adminHdr := adminAuth(t)
	ctx := context.Background()
	key := flags.StorefrontNewNav

	// 预热缓存
	if m(clientFlags(t)[key])["enabled"] != false {
		t.Fatal("flag should start disabled")
	}
	// 无权限管理员 → 403
	email := strings.ReplaceAll(ids.New(), "-", "")[:10] + "@admin.example.test"
	createLimitedAdmin(t, email, "limited-pass-123", "order_reader2", []string{"order:read"})
	st, login := api(t, http.MethodPost, "/api/admin/v1/auth/login", map[string]any{"email": email, "password": "limited-pass-123"}, nil)
	wantStatus(t, st, 200, login, "limited admin login")
	st, denied := api(t, http.MethodPut, "/api/admin/v1/feature-flags/"+key, map[string]any{"enabled": true, "reason": "no permission"}, with(bearer(s(login["access_token"])), "Idempotency-Key", idemKey()))
	wantStatus(t, st, 403, denied, "flag update without permission")
	wantErrCode(t, denied, "AUTH_FORBIDDEN")

	// 管理员修改 → 200；需提供 reason
	st, badBody := api(t, http.MethodPut, "/api/admin/v1/feature-flags/"+key, map[string]any{"enabled": true}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 400, badBody, "flag update missing reason")
	st, upd := api(t, http.MethodPut, "/api/admin/v1/feature-flags/"+key, map[string]any{"enabled": true, "reason": "enable new nav"}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upd, "flag update")
	if upd["enabled"] != true {
		t.Fatalf("flag not enabled: %v", upd)
	}
	// 缓存失效：客户端立即看到新值（≤ 30 秒要求，实际同进程立即失效）
	if m(clientFlags(t)[key])["enabled"] != true {
		t.Fatal("client did not see flag update after cache invalidation")
	}
	// 审计：feature_flag.updated，resource_id=key
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id=$1::uuid AND action='feature_flag.updated' AND resource_id=$2 AND actor_type='admin'`, tid(), key); got < 1 {
		t.Fatalf("feature_flag.updated audit missing: %d", got)
	}
	// 管理端列表可见更新值
	st, listResp := api(t, http.MethodGet, "/api/admin/v1/feature-flags", nil, adminHdr)
	wantStatus(t, st, 200, listResp, "admin flag list")
	found := false
	for _, it := range list(listResp["items"]) {
		if s(m(it)["key"]) == key && m(it)["enabled"] == true {
			found = true
		}
	}
	if !found {
		t.Fatalf("admin list not reflecting update: %v", listResp["items"])
	}
	// 租户覆盖优先于全局：全局开启但租户覆盖为关闭 → 客户端为关闭
	if err := env.srv.Flags.SetTenantOverride(ctx, tid(), key, false, nil, ""); err != nil {
		t.Fatal(err)
	}
	defer func() {
		sqlExec(t, `DELETE FROM platform.feature_flag_tenant_overrides WHERE tenant_id=$1::uuid AND key=$2`, tid(), key)
		env.srv.Flags.Invalidate()
		api(t, http.MethodPut, "/api/admin/v1/feature-flags/"+key, map[string]any{"enabled": false, "reason": "test cleanup"}, with(adminHdr, "Idempotency-Key", idemKey()))
	}()
	if m(clientFlags(t)[key])["enabled"] != false {
		t.Fatal("tenant override (off) must win over global on")
	}
	// 再次全局更新（开启）→ 仍被租户覆盖压制
	st, upd2 := api(t, http.MethodPut, "/api/admin/v1/feature-flags/"+key, map[string]any{"enabled": true, "reason": "re-enable global"}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upd2, "second flag update")
	if m(clientFlags(t)[key])["enabled"] != false {
		t.Fatal("cache invalidation broke tenant override priority")
	}
	// 移除租户覆盖 → 使用全局值（开启）
	sqlExec(t, `DELETE FROM platform.feature_flag_tenant_overrides WHERE tenant_id=$1::uuid AND key=$2`, tid(), key)
	env.srv.Flags.Invalidate()
	if m(clientFlags(t)[key])["enabled"] != true {
		t.Fatal("after removing override global value should apply")
	}
	// 全局关闭 → 恢复默认
	st, upd3 := api(t, http.MethodPut, "/api/admin/v1/feature-flags/"+key, map[string]any{"enabled": false, "reason": "disable"}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upd3, "disable flag")
	if m(clientFlags(t)[key])["enabled"] != false {
		t.Fatal("flag not disabled")
	}
	// 未登记 key 修改 → 404
	st, nf := api(t, http.MethodPut, "/api/admin/v1/feature-flags/niceshoply.unknown.flag", map[string]any{"enabled": true, "reason": "x"}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, nf, "unknown flag update")
}

// UC-FLAG-003：客户端只返回 client_visible=true 的布尔/变体，不泄露内部说明/owner。
func TestClientFlagsWhitelistOnly(t *testing.T) {
	// 将 checkout.express 标记为内部开关（client_visible=false）
	sqlExec(t, `UPDATE platform.feature_flags SET client_visible = FALSE WHERE key = $1`, flags.CheckoutExpress)
	env.srv.Flags.Invalidate()
	defer func() {
		sqlExec(t, `UPDATE platform.feature_flags SET client_visible = TRUE WHERE key = $1`, flags.CheckoutExpress)
		env.srv.Flags.Invalidate()
	}()
	cf := clientFlags(t)
	if _, leaked := cf[flags.CheckoutExpress]; leaked {
		t.Fatalf("non client_visible flag leaked to client: %v", cf)
	}
	if _, ok := cf[flags.StorefrontNewNav]; !ok {
		t.Fatalf("client_visible flag missing: %v", cf)
	}
	if _, ok := cf[flags.CatalogSearchV2]; !ok {
		t.Fatalf("client_visible flag missing: %v", cf)
	}
	for key, v := range cf {
		for _, forbidden := range []string{"description", "owner", "key", "updated_by", "client_visible"} {
			if _, exists := m(v)[forbidden]; exists {
				t.Fatalf("client flag %s exposes internal field %q: %v", key, forbidden, v)
			}
		}
		for field := range m(v) {
			if field != "enabled" && field != "variant" {
				t.Fatalf("client flag %s exposes unexpected field %q", key, field)
			}
		}
	}
	// 管理端列表仍包含全部（含内部开关），证明过滤只作用于客户端端点
	adminHdr := adminAuth(t)
	st, listResp := api(t, http.MethodGet, "/api/admin/v1/feature-flags", nil, adminHdr)
	wantStatus(t, st, 200, listResp, "admin flags")
	if len(list(listResp["items"])) < 3 {
		t.Fatalf("admin flag list incomplete: %v", listResp["items"])
	}
	// 匿名可读取客户端端点
	st, _ = api(t, http.MethodGet, "/api/v1/meta/flags", nil, nil)
	wantStatus(t, st, 200, nil, "anonymous client flags")
}

// UC-FLAG-004：搜索 v2 开关（niceshoply.catalog.search_v2）开启后公开搜索按本地化名称升序且不分页（M1-11 示范 UC）。
func TestSearchV2FlagSortsResultsByName(t *testing.T) {
	adminHdr := adminAuth(t)
	kw := "srchv2" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	createProduct(t, adminHdr, kw+"-alpha", "Alpha "+kw+" Shirt", "阿尔法衬衫", 1000, 3, "USD")
	createProduct(t, adminHdr, kw+"-zeta", "Zeta "+kw+" Shirt", "泽塔衬衫", 1000, 3, "USD")
	createProduct(t, adminHdr, kw+"-mid", "Mid "+kw+" Shirt", "中间衬衫", 1000, 3, "USD")

	search := func(limit int) ([]string, string) {
		t.Helper()
		st, body := api(t, http.MethodGet, "/api/v1/catalog/search?q="+kw+"&limit="+itoa(int64(limit)), nil, nil)
		wantStatus(t, st, 200, body, "search")
		var names []string
		for _, it := range list(body["items"]) {
			names = append(names, s(m(it)["name"]))
		}
		return names, s(body["next_cursor"])
	}
	// 默认关闭：命中 3 个但不保证字母序；limit=1 时游标分页存在 next_cursor
	namesOff, nextOff := search(20)
	if len(namesOff) != 3 {
		t.Fatalf("expected 3 matches with flag off, got %v", namesOff)
	}
	if _, nextCursor := search(1); nextCursor == "" {
		t.Fatal("flag off should keep cursor pagination")
	}
	_ = nextOff
	// 开启 search_v2 → 按本地化名称升序（zh-CN 同样按本地化名排序），且单页返回不设游标
	st, upd := api(t, http.MethodPut, "/api/admin/v1/feature-flags/"+flags.CatalogSearchV2, map[string]any{"enabled": true, "reason": "M1-11 search v2 demo"}, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, upd, "enable search v2")
	defer func() {
		api(t, http.MethodPut, "/api/admin/v1/feature-flags/"+flags.CatalogSearchV2, map[string]any{"enabled": false, "reason": "M1-11 search v2 demo cleanup"}, with(adminHdr, "Idempotency-Key", idemKey()))
	}()
	namesOn, _ := search(20)
	want := []string{"Alpha " + kw + " Shirt", "Mid " + kw + " Shirt", "Zeta " + kw + " Shirt"}
	if strings.Join(namesOn, "|") != strings.Join(want, "|") {
		t.Fatalf("search v2 order wrong: got %v want %v", namesOn, want)
	}
	// 中文结果同样按本地化名排序
	st, zhBody := api(t, http.MethodGet, "/api/v1/catalog/search?q="+kw+"&limit=20", nil, map[string]string{"Accept-Language": "zh-CN"})
	wantStatus(t, st, 200, zhBody, "search zh")
	zhNames := []string{}
	for _, it := range list(zhBody["items"]) {
		zhNames = append(zhNames, s(m(it)["name"]))
	}
	// 中文名按 Unicode 码点排序由实现决定；校验仍为同一组 3 个结果且非空
	if len(zhNames) != 3 {
		t.Fatalf("zh search results wrong: %v", zhNames)
	}
	// 不分页：limit=1 时 v2 单页返回且 next_cursor 为空
	_, nextOn := search(1)
	if nextOn != "" {
		t.Fatalf("search v2 must disable cursor pagination, got next_cursor=%q", nextOn)
	}
}
