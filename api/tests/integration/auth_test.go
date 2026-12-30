//go:build integration

// spec: UC-AUTH-001, UC-AUTH-002, UC-AUTH-003, UC-AUTH-004, UC-AUTH-005
package integration

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/secure"
	"niceshoply/api/internal/server"
)

// UC-AUTH-001：会员通过 OIDC 授权码 + PKCE 登录，获取有效身份；授权码一次性使用。
func TestOIDCAuthorizationCodePKCE(t *testing.T) {
	c := registerCustomer(t, "oidc")
	verifier := strings.Repeat("v", 48) + strings.ReplaceAll(ids.New(), "-", "")
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	redirectURI := "http://localhost:3000/auth/callback"
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", "storefront-web")
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", "openid profile email")
	q.Set("state", "state-xyz")
	q.Set("nonce", "nonce-123")
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")

	req, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/oauth2/authorize?"+q.Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+c.Access)
	resp, err := env.noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize status=%d want 302", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("bad redirect location: %v", err)
	}
	if !strings.HasPrefix(loc.String(), redirectURI) || loc.Query().Get("state") != "state-xyz" {
		t.Fatalf("unexpected redirect: %s", loc.String())
	}
	code := loc.Query().Get("code")
	if code == "" {
		t.Fatalf("missing authorization code in %s", loc.String())
	}

	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("client_id", "storefront-web")
	form.Set("redirect_uri", redirectURI)
	form.Set("code_verifier", verifier)
	st, tok, _ := formRequest(t, http.MethodPost, "/oauth2/token", form, nil)
	wantStatus(t, st, 200, tok, "token exchange")
	access, idToken, refresh := s(tok["access_token"]), s(tok["id_token"]), s(tok["refresh_token"])
	if access == "" || idToken == "" || refresh == "" {
		t.Fatalf("token response incomplete: %v", tok)
	}
	if s(tok["token_type"]) != "Bearer" {
		t.Fatalf("unexpected token_type: %v", tok)
	}
	// userinfo 返回有效身份
	st, ui := api(t, http.MethodGet, "/oauth2/userinfo", nil, bearer(access))
	wantStatus(t, st, 200, ui, "userinfo")
	if s(ui["email"]) != c.Email || s(ui["sub"]) == "" {
		t.Fatalf("userinfo mismatch: %v (want email %s)", ui, c.Email)
	}
	// discovery 与 JWKS 可访问
	st, disc := api(t, http.MethodGet, "/.well-known/openid-configuration", nil, nil)
	wantStatus(t, st, 200, disc, "discovery")
	if !strings.Contains(s(disc["jwks_uri"]), "/.well-known/jwks.json") || !strings.Contains(s(disc["id_token_signing_alg_values_supported"]), "EdDSA") {
		t.Fatalf("discovery document unexpected: %v", disc)
	}
	st, jwks := api(t, http.MethodGet, "/.well-known/jwks.json", nil, nil)
	wantStatus(t, st, 200, jwks, "jwks")
	if len(list(jwks["keys"])) == 0 || s(m(list(jwks["keys"])[0])["kty"]) != "OKP" {
		t.Fatalf("jwks unexpected: %v", jwks)
	}
	// 授权码一次性：重复使用失败
	st, reuse, _ := formRequest(t, http.MethodPost, "/oauth2/token", form, nil)
	if st == 200 {
		t.Fatalf("authorization code reuse must fail: %v", reuse)
	}
	// 错误 PKCE verifier 失败（新建授权码）
	req2, _ := http.NewRequest(http.MethodGet, env.ts.URL+"/oauth2/authorize?"+q.Encode(), nil)
	req2.Header.Set("Authorization", "Bearer "+c.Access)
	resp2, err := env.noRedirect.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	loc2, _ := url.Parse(resp2.Header.Get("Location"))
	form.Set("code", loc2.Query().Get("code"))
	form.Set("code_verifier", strings.Repeat("z", 64))
	st, bad, _ := formRequest(t, http.MethodPost, "/oauth2/token", form, nil)
	if st == 200 {
		t.Fatalf("wrong PKCE verifier must fail: %v", bad)
	}
}

func createLimitedAdmin(t *testing.T, email, password, role string, perms []string) {
	t.Helper()
	roleID := ids.New()
	sqlExec(t, `INSERT INTO identity.roles (tenant_id, id, name, description, permissions, is_system) VALUES ($1::uuid, $2::uuid, $3, 'test role', $4, FALSE)`,
		tid(), roleID, role, perms)
	hash, err := secure.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	adminID := ids.New()
	sqlExec(t, `INSERT INTO identity.admin_users (tenant_id, id, email, password_hash, name, is_active) VALUES ($1::uuid, $2::uuid, $3, $4, 'Limited Admin', TRUE)`,
		tid(), adminID, email, hash)
	sqlExec(t, `INSERT INTO identity.admin_user_roles (tenant_id, admin_user_id, role_id) VALUES ($1::uuid, $2::uuid, $3::uuid)`, tid(), adminID, roleID)
}

// UC-AUTH-002：无权限管理员访问敏感接口返回 403，并写入安全审计。
func TestAdminRBACDeniedAudit(t *testing.T) {
	email := strings.ReplaceAll(ids.New(), "-", "")[:10] + "@admin.example.test"
	createLimitedAdmin(t, email, "limited-pass-123", "order_reader", []string{"order:read"})
	st, login := api(t, http.MethodPost, "/api/admin/v1/auth/login", map[string]any{"email": email, "password": "limited-pass-123"}, nil)
	wantStatus(t, st, 200, login, "limited admin login")
	hdr := bearer(s(login["access_token"]))

	// 有 order:read 权限：订单列表可访问
	st, body := api(t, http.MethodGet, "/api/admin/v1/orders", nil, hdr)
	wantStatus(t, st, 200, body, "orders list with order:read")

	// 无 audit:read 权限：审计接口 403 AUTH_FORBIDDEN
	st, denied := api(t, http.MethodGet, "/api/admin/v1/audit-logs", nil, hdr)
	wantStatus(t, st, 403, denied, "audit logs denied")
	wantErrCode(t, denied, "AUTH_FORBIDDEN")

	// 无 catalog:product.write：写接口 403
	st, denied2 := api(t, http.MethodPost, "/api/admin/v1/categories", map[string]any{"handle": "x-" + ids.New()[:8], "name": "X"}, with(hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 403, denied2, "category create denied")
	wantErrCode(t, denied2, "AUTH_FORBIDDEN")

	// 记录安全审计（security.access_denied，resource_id=缺少的权限码）
	cnt := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'security.access_denied' AND resource_id = 'audit:read'`, tid())
	if cnt < 1 {
		t.Fatal("expected security.access_denied audit entry for audit:read")
	}
	cnt = sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'security.access_denied' AND resource_id = 'catalog:category.write'`, tid())
	if cnt < 1 {
		t.Fatal("expected security.access_denied audit entry for catalog:category.write")
	}
	// 无明显泄露：403 响应不含权限以外的内部信息
	if strings.Contains(s(denied["message"]), "stack") {
		t.Fatalf("unexpected error body: %v", denied)
	}
}

// UC-AUTH-003：用户 A 的订单/地址/支付资源不能被用户 B 通过修改 ID 越权访问（IDOR → 404）。
func TestIDORCrossCustomerDenied(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "idor-" + strings.ReplaceAll(ids.New(), "-", "")[:10]
	p := createProduct(t, adminHdr, handle, "IDOR Product", "IDOR 商品", 1500, 10, "USD")
	a := registerCustomer(t, "idor-a")
	b := registerCustomer(t, "idor-b")

	order := placeOrder(t, p, p.SKUs[0].Code, 1, "", &a)
	oid := s(order["id"])
	st, pay := createPayment(t, a.Hdr, oid)
	wantStatus(t, st, 201, pay, "create payment")
	st, addr := api(t, http.MethodPost, "/api/v1/customers/me/addresses", map[string]any{
		"recipient_name": "Alice", "line1": "1 Main", "city": "Austin", "country_code": "US",
	}, with(a.Hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, addr, "create address")

	// B 访问 A 的资源一律 404（不泄露存在性）
	st, body := api(t, http.MethodGet, "/api/v1/orders/"+oid, nil, b.Hdr)
	wantStatus(t, st, 404, body, "IDOR order")
	wantErrCode(t, body, "NOT_FOUND")
	st, body = api(t, http.MethodGet, "/api/v1/payments/"+s(pay["id"]), nil, b.Hdr)
	wantStatus(t, st, 404, body, "IDOR payment")
	st, body = api(t, http.MethodPatch, "/api/v1/customers/me/addresses/"+s(addr["id"]), map[string]any{
		"recipient_name": "Bob", "line1": "x", "city": "y", "country_code": "US",
	}, with(b.Hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "IDOR address update")
	st, body = api(t, http.MethodDelete, "/api/v1/customers/me/addresses/"+s(addr["id"]), nil, with(b.Hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "IDOR address delete")
	st, body = api(t, http.MethodPost, "/api/v1/orders/"+oid+"/cancel", map[string]any{"reason": "x"}, with(b.Hdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 404, body, "IDOR cancel")
	// B 也无法为 A 的订单创建支付
	st, body = createPayment(t, b.Hdr, oid)
	wantStatus(t, st, 404, body, "IDOR create payment")
	// A 本人仍可访问，订单未被越权修改
	st, own := api(t, http.MethodGet, "/api/v1/orders/"+oid, nil, a.Hdr)
	wantStatus(t, st, 200, own, "owner access")
	if s(own["status"]) != "pending_payment" {
		t.Fatalf("order status changed by IDOR attempt: %v", own["status"])
	}
}

// UC-AUTH-004：过期/撤销令牌访问 API 返回 401，可刷新或重新登录。
func TestExpiredAndRevokedTokens(t *testing.T) {
	c := registerCustomer(t, "tok")
	// 登出撤销 refresh token → 刷新失败 401
	st, _ := api(t, http.MethodPost, "/api/v1/auth/logout", map[string]any{"refresh_token": c.Refresh}, with(c.Hdr, "Idempotency-Key", idemKey()))
	if st != 204 {
		t.Fatalf("logout status=%d want 204", st)
	}
	st, body := api(t, http.MethodPost, "/api/v1/auth/refresh", map[string]any{"refresh_token": c.Refresh}, nil)
	wantStatus(t, st, 401, body, "refresh after logout")

	// 无效令牌 401
	st, body = api(t, http.MethodGet, "/api/v1/auth/me", nil, bearer("invalid.token.here"))
	wantStatus(t, st, 401, body, "invalid token")
	wantErrCode(t, body, "AUTH_UNAUTHENTICATED")

	// 过期令牌：使用负 TTL 配置的服务实例签发（同库同签名密钥）
	cfg3 := env.cfg
	cfg3.AccessTokenTTL = -time.Second
	srv3 := server.New(env.db, cfg3, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts3 := httptest.NewServer(srv3.Handler())
	defer ts3.Close()
	req3, _ := http.NewRequest(http.MethodPost, ts3.URL+"/api/v1/auth/login", strings.NewReader(`{"email":"`+c.Email+`","password":"password-123"}`))
	req3.Header.Set("Content-Type", "application/json")
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp3.Body)
	resp3.Body.Close()
	if resp3.StatusCode != 200 {
		t.Fatalf("short-ttl login failed: %d %s", resp3.StatusCode, b)
	}
	var tokResp map[string]any
	if err := json.Unmarshal(b, &tokResp); err != nil {
		t.Fatal(err)
	}
	expired := s(tokResp["access_token"])
	if expired == "" {
		t.Fatalf("missing access token: %s", b)
	}
	// 过期令牌访问 /api/v1/auth/me → 401 AUTH_TOKEN_EXPIRED
	st, body = api(t, http.MethodGet, "/api/v1/auth/me", nil, bearer(expired))
	wantStatus(t, st, 401, body, "expired token")
	wantErrCode(t, body, "AUTH_TOKEN_EXPIRED")
}

// UC-AUTH-005：登录无法区分账号是否存在；高频失败触发限流 429。
func TestLoginRateLimitAndNoAccountEnumeration(t *testing.T) {
	c := registerCustomer(t, "rl")
	unknown := "nobody-" + strings.ReplaceAll(ids.New(), "-", "")[:10] + "@example.test"
	st1, existing := api(t, http.MethodPost, "/api/v1/auth/login", map[string]any{"email": c.Email, "password": "wrong-password-1"}, nil)
	st2, ghost := api(t, http.MethodPost, "/api/v1/auth/login", map[string]any{"email": unknown, "password": "wrong-password-1"}, nil)
	wantStatus(t, st1, 401, existing, "wrong password existing")
	wantStatus(t, st2, 401, ghost, "wrong password unknown")
	if s(existing["message"]) != s(ghost["message"]) || s(existing["code"]) != s(ghost["code"]) {
		t.Fatalf("login responses must not reveal account existence: %v vs %v", existing, ghost)
	}
	// 同邮箱连续失败：5 次/分钟后第 6 次触发 429
	st := 0
	var last map[string]any
	// 上面已有 1 次失败；再失败 4 次达到 5 次/分钟上限
	for i := 0; i < 4; i++ {
		st, last = api(t, http.MethodPost, "/api/v1/auth/login", map[string]any{"email": c.Email, "password": "wrong-password-1"}, nil)
		if st != 401 {
			t.Fatalf("attempt %d status=%d want=401 body=%v", i+2, st, last)
		}
	}
	st, last = api(t, http.MethodPost, "/api/v1/auth/login", map[string]any{"email": c.Email, "password": "wrong-password-1"}, nil)
	wantStatus(t, st, 429, last, "rate limited login")
	wantErrCode(t, last, "RATE_LIMITED")

	// 限流不影响其他账号
	c2 := registerCustomer(t, "rl-other")
	st, ok := api(t, http.MethodPost, "/api/v1/auth/login", map[string]any{"email": c2.Email, "password": "password-123"}, nil)
	wantStatus(t, st, 200, ok, "other account login")
}

var _ = context.Background
