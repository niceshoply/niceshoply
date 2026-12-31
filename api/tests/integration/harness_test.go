//go:build integration

// Package integration 基于真实 PostgreSQL 运行 M1 关键链路集成测试（迁移、种子、HTTP 全链路、并发与 Outbox）。
// 运行：TEST_DATABASE_URL=postgres://... go test -tags=integration ./tests/integration/...
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"niceshoply/api/internal/platform/config"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/ids"
	"niceshoply/api/internal/platform/tenant"
	"niceshoply/api/internal/platform/webhook"
	"niceshoply/api/internal/seed"
	"niceshoply/api/internal/server"
)

const (
	defaultTestDSN = "postgres://niceshoply:niceshoply@localhost:55433/niceshoply?sslmode=disable"
	adminEmail     = "admin@example.test"
	adminPassword  = "test-only-password-123"
)

type testEnv struct {
	cfg        config.Config
	db         *db.DB
	srv        *server.Server
	ts         *httptest.Server
	client     *http.Client
	noRedirect *http.Client
}

var (
	env       *testEnv
	adminOnce sync.Once
	adminHdr  map[string]string
	adminErr  error
	shipping  = map[string]any{
		"recipient_name": "Alice Doe", "line1": "1 Main St", "city": "Austin",
		"province": "TX", "postal_code": "73301", "country_code": "US",
	}
)

func TestMain(m *testing.M) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = defaultTestDSN
	}
	cfg := config.Load()
	cfg.DatabaseURL = dsn
	cfg.SandboxSecret = "dev-only-sandbox-webhook-secret"
	cfg.PublicBaseURL = "http://localhost:8080"
	cfg.MediaRoot = filepath.Join(os.TempDir(), "niceshoply-test-media-"+strings.ReplaceAll(ids.New(), "-", "")[:12])
	cfg.MediaBaseURL = "/media"
	cfg.MediaMaxBytes = 64 * 1024
	// Market 集成（M5-03 / RFC-2027-008）：默认未配置（MARKET_BASE_URL 为空 → market 端点返回 503 MARKET_UNAVAILABLE）；
	// market 集成测试用 pkgServer 复制 cfg 并注入假 Market 地址。
	cfg.MarketBaseURL = ""
	cfg.MarketHTTPTimeout = 2 * time.Second
	cfg.MarketMaxArtifactBytes = 16 << 20
	ctx := tenant.WithTenant(context.Background(), cfg.DefaultTenantID)

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "integration: invalid TEST_DATABASE_URL:", err)
		os.Exit(1)
	}
	if err := pool.Ping(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "integration: PostgreSQL unavailable (start deploy/compose.yaml deps or set TEST_DATABASE_URL):", err)
		os.Exit(1)
	}
	for _, schema := range []string{"identity", "customer", "catalog", "inventory", "pricing", "cart", "orders", "payment", "content", "notification", "extension", "media", "theme", "platform", "networkconnector"} {
		if _, err := pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			fmt.Fprintln(os.Stderr, "integration: drop schema failed:", err)
			os.Exit(1)
		}
	}
	if _, err := pool.Exec(ctx, "DROP TABLE IF EXISTS public.goose_db_version"); err != nil {
		fmt.Fprintln(os.Stderr, "integration: drop goose table failed:", err)
		os.Exit(1)
	}
	pool.Close()

	if err := db.Migrate(ctx, dsn); err != nil {
		fmt.Fprintln(os.Stderr, "integration: migrate failed:", err)
		os.Exit(1)
	}
	d, err := db.Open(ctx, dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "integration: open failed:", err)
		os.Exit(1)
	}
	if err := seed.Run(ctx, d, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "integration: seed failed:", err)
		os.Exit(1)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(d, cfg, logger)
	ts := httptest.NewServer(srv.Handler())
	env = &testEnv{
		cfg: cfg, db: d, srv: srv, ts: ts,
		client:     &http.Client{Timeout: 30 * time.Second},
		noRedirect: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	code := m.Run()
	ts.Close()
	d.Close()
	_ = os.RemoveAll(cfg.MediaRoot)
	os.Exit(code)
}

func idemKey() string { return ids.New() }

// api 发送 JSON 请求并解析 JSON 响应（空响应体返回 nil）。
func api(t *testing.T, method, path string, body any, headers map[string]string) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, env.ts.URL+path, rd)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, decodeBody(t, resp)
}

func rawReq(t *testing.T, method, path string, body []byte, contentType string, headers map[string]string) (int, map[string]any, http.Header) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, env.ts.URL+path, rd)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, decodeBody(t, resp), resp.Header
}

func decodeBody(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	b, _ := io.ReadAll(resp.Body)
	if len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return map[string]any{"_raw": string(b)}
	}
	return m
}

func with(base map[string]string, kv ...string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

func bearer(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }

func s(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}

func n(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	case json.Number:
		i, _ := x.Int64()
		return i
	}
	return 0
}

func m(v any) map[string]any {
	if mm, ok := v.(map[string]any); ok {
		return mm
	}
	return map[string]any{}
}

func list(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return nil
}

func wantStatus(t *testing.T, got, want int, body map[string]any, what string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: status=%d want=%d body=%v", what, got, want, body)
	}
}

func wantErrCode(t *testing.T, body map[string]any, code string) {
	t.Helper()
	if s(body["code"]) != code {
		t.Fatalf("expected error code %s, got %v", code, body)
	}
}

func sqlExec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := env.db.Pool.Exec(context.Background(), query, args...); err != nil {
		t.Fatalf("sql exec failed: %v\n%s", err, query)
	}
}

func sqlInt(t *testing.T, query string, args ...any) int64 {
	t.Helper()
	var v int64
	if err := env.db.Pool.QueryRow(context.Background(), query, args...).Scan(&v); err != nil {
		t.Fatalf("sql query failed: %v\n%s", err, query)
	}
	return v
}

func tid() string { return env.cfg.DefaultTenantID }

// adminAuth 返回 super_admin 登录后的认证头（整个测试进程复用一次）。
func adminAuth(t *testing.T) map[string]string {
	t.Helper()
	adminOnce.Do(func() {
		st, body := api(t, http.MethodPost, "/api/admin/v1/auth/login", map[string]any{"email": adminEmail, "password": adminPassword}, nil)
		if st != 200 {
			adminErr = fmt.Errorf("admin login failed: %d %v", st, body)
			return
		}
		adminHdr = bearer(s(body["access_token"]))
	})
	if adminErr != nil {
		t.Fatal(adminErr)
	}
	return adminHdr
}

type customer struct {
	Email   string
	Access  string
	Refresh string
	Hdr     map[string]string
}

func uniqueEmail(prefix string) string {
	return fmt.Sprintf("%s-%s@example.test", prefix, strings.ReplaceAll(ids.New()[:13], "-", ""))
}

func registerCustomer(t *testing.T, prefix string) customer {
	t.Helper()
	email := uniqueEmail(prefix)
	st, body := api(t, http.MethodPost, "/api/v1/auth/register", map[string]any{
		"email": email, "name": "Test User", "password": "password-123",
	}, map[string]string{"Idempotency-Key": idemKey()})
	wantStatus(t, st, 201, body, "register")
	c := customer{Email: email, Access: s(body["access_token"]), Refresh: s(body["refresh_token"])}
	c.Hdr = bearer(c.Access)
	return c
}

type testSKU struct {
	ID           string
	Code         string
	PriceMinor   int64
	OptionValues []map[string]any
}

type testProduct struct {
	ID        string
	Handle    string
	Version   int64
	OptionIDs map[string]string // option name → id
	SKUs      []testSKU
}

func (p testProduct) sku(code string) testSKU {
	for _, sk := range p.SKUs {
		if sk.Code == code {
			return sk
		}
	}
	return p.SKUs[0]
}

// createProduct 通过管理端 API 创建并上架含 select/自由文本选项的商品（英文名 = displayName，中文名 = 中文显示名）。
func createProduct(t *testing.T, adminHdr map[string]string, handle, displayName, zhName string, priceMinor int64, onHand int, currency string) testProduct {
	t.Helper()
	skuA := "SKU-" + strings.ToUpper(strings.ReplaceAll(handle, "-", "")) + "-BM"
	skuB := "SKU-" + strings.ToUpper(strings.ReplaceAll(handle, "-", "")) + "-BL"
	req := map[string]any{
		"handle": handle,
		"brand":  "TestBrand",
		"translations": []map[string]any{
			{"locale": "en", "name": displayName, "description": "English description of " + displayName},
			{"locale": "zh-CN", "name": zhName, "description": "中文描述 " + zhName},
		},
		"images": []map[string]any{{"url": "/images/" + handle + ".svg"}},
		"options": []map[string]any{
			{"name": "Color", "type": "select", "values": []map[string]any{{"value": "Black"}, {"value": "White"}}},
			{"name": "Size", "type": "select", "values": []map[string]any{{"value": "M"}, {"value": "L"}}},
			{"name": "Embroidery", "type": "input"},
		},
		"skus": []map[string]any{
			{"sku_code": skuA, "price_minor": priceMinor, "currency": currency, "initial_on_hand": onHand,
				"option_values": []map[string]any{{"option_name": "Color", "value": "Black"}, {"option_name": "Size", "value": "M"}}},
			{"sku_code": skuB, "price_minor": priceMinor + 200, "currency": currency, "initial_on_hand": onHand,
				"option_values": []map[string]any{{"option_name": "Color", "value": "Black"}, {"option_name": "Size", "value": "L"}}},
		},
	}
	st, body := api(t, http.MethodPost, "/api/admin/v1/products", req, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 201, body, "create product")
	pid := s(body["id"])
	st, body = api(t, http.MethodPost, "/api/admin/v1/products/"+pid+"/publish", nil, with(adminHdr, "Idempotency-Key", idemKey()))
	wantStatus(t, st, 200, body, "publish product")

	st, pub := api(t, http.MethodGet, "/api/v1/catalog/products/"+pid, nil, nil)
	wantStatus(t, st, 200, pub, "public product")
	p := testProduct{ID: pid, Handle: handle, OptionIDs: map[string]string{}}
	st, ap := api(t, http.MethodGet, "/api/admin/v1/products/"+pid, nil, adminHdr)
	wantStatus(t, st, 200, ap, "admin product")
	p.Version = n(ap["version"])
	for _, o := range list(pub["options"]) {
		om := m(o)
		p.OptionIDs[s(om["name"])] = s(om["id"])
	}
	for _, o := range list(pub["skus"]) {
		om := m(o)
		sk := testSKU{ID: s(om["id"]), Code: s(om["sku_code"]), PriceMinor: n(m(om["price"])["amount_minor"])}
		for _, ov := range list(om["option_values"]) {
			sk.OptionValues = append(sk.OptionValues, m(ov))
		}
		p.SKUs = append(p.SKUs, sk)
	}
	if len(p.SKUs) < 2 {
		t.Fatalf("product %s missing skus: %v", handle, pub)
	}
	return p
}

// lineOptions 返回加入购物车时提交的选项：select 选项可省略（由 SKU 决定），仅显式提交自由文本。
func lineOptions(p testProduct, freeText string) []map[string]any {
	if freeText == "" {
		freeText = "Hello"
	}
	return []map[string]any{{"option_id": p.OptionIDs["Embroidery"], "value": freeText}}
}

// addItem 加购，headers 可含游客 X-Cart-Token 或会员 Authorization。返回完整购物车响应。
func addItem(t *testing.T, headers map[string]string, skuID string, qty int, options []map[string]any) (int, map[string]any) {
	t.Helper()
	return api(t, http.MethodPost, "/api/v1/cart/items", map[string]any{
		"sku_id": skuID, "quantity": qty, "options": options,
	}, with(headers, "Idempotency-Key", idemKey()))
}

func getQuote(t *testing.T, headers map[string]string, methodID string) (int, map[string]any) {
	t.Helper()
	return api(t, http.MethodPost, "/api/v1/checkout/quote", map[string]any{
		"address": shipping, "shipping_method_id": methodID,
	}, with(headers, "Idempotency-Key", idemKey()))
}

func postOrder(t *testing.T, headers map[string]string, email, pricingVersion, key string) (int, map[string]any) {
	t.Helper()
	return api(t, http.MethodPost, "/api/v1/orders", map[string]any{
		"email": email, "shipping_address": shipping, "shipping_method_id": "standard", "pricing_version": pricingVersion,
	}, with(headers, "Idempotency-Key", key))
}

// placeOrder 走完加购 → 报价 → 下单，返回订单响应。customer 为 nil 时以游客（X-Cart-Token）下单。
func placeOrder(t *testing.T, p testProduct, skuCode string, qty int, freeText string, c *customer) map[string]any {
	t.Helper()
	var sku testSKU
	for _, sk := range p.SKUs {
		if sk.Code == skuCode {
			sku = sk
		}
	}
	if sku.ID == "" {
		t.Fatalf("sku %s not found", skuCode)
	}
	var headers map[string]string
	email := "guest-" + ids.New()[:8] + "@example.test"
	if c != nil {
		headers = c.Hdr
		email = c.Email
	} else {
		st, cart := addItem(t, nil, sku.ID, qty, lineOptions(p, freeText))
		wantStatus(t, st, 201, cart, "guest add item")
		headers = map[string]string{"X-Cart-Token": s(cart["cart_token"])}
	}
	if c != nil {
		st, cart := addItem(t, headers, sku.ID, qty, lineOptions(p, freeText))
		wantStatus(t, st, 201, cart, "customer add item")
	}
	st, q := getQuote(t, headers, "standard")
	wantStatus(t, st, 200, q, "quote")
	st, order := postOrder(t, headers, email, s(q["pricing_version"]), idemKey())
	wantStatus(t, st, 201, order, "create order")
	order["_headers"] = headers
	order["_email"] = email
	return order
}

func createPayment(t *testing.T, headers map[string]string, orderID string) (int, map[string]any) {
	t.Helper()
	return api(t, http.MethodPost, "/api/v1/orders/"+orderID+"/payments", map[string]any{"provider": "sandbox"}, with(headers, "Idempotency-Key", idemKey()))
}

func callbackEvent(paymentID, orderID string, amountMinor int64, currency, status string) map[string]any {
	evt := map[string]any{
		"event_id": ids.New(), "payment_id": paymentID, "order_id": orderID, "status": status,
		"amount_minor": amountMinor, "currency": currency,
		"occurred_at": time.Now().UTC().Format(time.RFC3339),
	}
	if status == "succeeded" {
		evt["provider_txn_id"] = "sbx_" + strings.ReplaceAll(ids.New()[:13], "-", "")
	} else {
		evt["failure_reason"] = "sandbox_declined"
	}
	return evt
}

func sandboxCallbackSigned(t *testing.T, evt map[string]any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(evt)
	ts := time.Now().Unix()
	sig := webhook.Sign(env.cfg.SandboxSecret, ts, body)
	st, resp, _ := rawReq(t, http.MethodPost, "/api/v1/payments/callbacks/sandbox", body, "application/json", map[string]string{
		"X-Sandbox-Timestamp": strconv.FormatInt(ts, 10),
		"X-Sandbox-Signature": sig,
	})
	return st, resp
}

// payOrder 创建支付意图并发送成功回调，返回 paymentID。
func payOrder(t *testing.T, headers map[string]string, order map[string]any) string {
	t.Helper()
	st, pay := createPayment(t, headers, s(order["id"]))
	wantStatus(t, st, 201, pay, "create payment")
	evt := callbackEvent(s(pay["id"]), s(order["id"]), n(m(pay["amount"])["amount_minor"]), s(m(pay["amount"])["currency"]), "succeeded")
	st, cb := sandboxCallbackSigned(t, evt)
	wantStatus(t, st, 200, cb, "payment callback")
	return s(pay["id"])
}

func invRow(t *testing.T, skuID string) (onHand, reserved int64) {
	t.Helper()
	err := env.db.Pool.QueryRow(context.Background(),
		`SELECT on_hand, reserved FROM inventory.levels WHERE tenant_id = $1::uuid AND sku_id = $2::uuid AND warehouse_id = 'default'`,
		tid(), skuID).Scan(&onHand, &reserved)
	if err != nil {
		t.Fatalf("inventory row: %v", err)
	}
	return
}

func adminOrder(t *testing.T, adminHdr map[string]string, orderID string) map[string]any {
	t.Helper()
	st, body := api(t, http.MethodGet, "/api/admin/v1/orders/"+orderID, nil, adminHdr)
	wantStatus(t, st, 200, body, "admin order")
	return body
}

func outflowCount(t *testing.T, eventType, aggregateID string) int64 {
	t.Helper()
	return sqlInt(t, `SELECT count(*) FROM platform.outbox WHERE tenant_id = $1::uuid AND event_type = $2 AND aggregate_id = $3::uuid`, tid(), eventType, aggregateID)
}

func formRequest(t *testing.T, method, path string, form url.Values, headers map[string]string) (int, map[string]any, http.Header) {
	t.Helper()
	return rawReq(t, method, path, []byte(form.Encode()), "application/x-www-form-urlencoded", headers)
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func nowUnix() int64 { return time.Now().Unix() }

func itoa(i int64) string { return strconv.FormatInt(i, 10) }

func signSandbox(ts int64, body []byte) string { return webhook.Sign(env.cfg.SandboxSecret, ts, body) }

// newCaptureServer 启动一个返回 200 并转发请求体的 webhook 接收端。
func newCaptureServer(t *testing.T, out chan<- []byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		select {
		case out <- b:
		default:
		}
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}
