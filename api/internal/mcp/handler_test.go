package mcp

// spec: UC-ADMIN-008, UC-ADMIN-009

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	catalogapp "niceshoply/api/internal/catalog/app"
	adm "niceshoply/api/internal/gen/contracts/adminapi"
	inventoryapp "niceshoply/api/internal/inventory/app"
	ordersapp "niceshoply/api/internal/orders/app"
	paymentapp "niceshoply/api/internal/payment/app"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/ids"
)

// 本文件为管理后台 MCP 网关（POST /api/admin/v1/mcp，12 工具）单元测试：
// JSON-RPC 信封与协议版本协商、工具定义（与契约一致）、严格参数校验、权限点逐工具校验、
// 写工具 confirm 拦截、幂等 scope/键/指纹、只读/写工具服务层透传与业务错误映射。
// 不依赖数据库：服务层以 fake 替身注入，写工具幂等执行器与审计日志查询以桩函数替换。

const (
	testAdminID    = "01900000-0000-7000-8000-0000000000a1"
	testOrderID    = "01900000-0000-7000-8000-000000000101"
	testProductID  = "01900000-0000-7000-8000-000000000201"
	testSKUID      = "01900000-0000-7000-8000-000000000301"
	testAuditLogID = "01900000-0000-7000-8000-000000000401"
)

// ---------- fake 服务 ----------

type fakeOrders struct {
	calls       int
	err         error
	listRes     []ordersapp.Order
	listNext    string
	getRes      *ordersapp.Order
	cancelRes   *ordersapp.Order
	shipRes     *ordersapp.Order
	lastStatus  string
	lastQuery   string
	lastCursor  string
	lastLimit   int
	lastOrderID string
	lastCancel  ordersapp.CancelInput
	lastShip    ordersapp.ShipInput
}

func (f *fakeOrders) ListAdmin(_ context.Context, status, query string, limit int, cursor string) ([]ordersapp.Order, string, error) {
	f.calls++
	f.lastStatus, f.lastQuery, f.lastLimit, f.lastCursor = status, query, limit, cursor
	if f.err != nil {
		return nil, "", f.err
	}
	return f.listRes, f.listNext, nil
}

func (f *fakeOrders) GetAdminOrder(_ context.Context, orderID string) (*ordersapp.Order, error) {
	f.calls++
	f.lastOrderID = orderID
	if f.err != nil {
		return nil, f.err
	}
	return f.getRes, nil
}

func (f *fakeOrders) CancelOrder(_ context.Context, in ordersapp.CancelInput) (*ordersapp.Order, error) {
	f.calls++
	f.lastCancel = in
	if f.err != nil {
		return nil, f.err
	}
	return f.cancelRes, nil
}

func (f *fakeOrders) Ship(_ context.Context, in ordersapp.ShipInput) (*ordersapp.Order, error) {
	f.calls++
	f.lastShip = in
	if f.err != nil {
		return nil, f.err
	}
	return f.shipRes, nil
}

type fakePayment struct {
	calls  int
	err    error
	res    *paymentapp.Refund
	lastIn paymentapp.CreateRefundInput
}

func (f *fakePayment) CreateRefund(_ context.Context, in paymentapp.CreateRefundInput) (*paymentapp.Refund, error) {
	f.calls++
	f.lastIn = in
	if f.err != nil {
		return nil, f.err
	}
	return f.res, nil
}

type fakeCatalog struct {
	calls         int
	err           error
	listRes       []catalogapp.Product
	listNext      string
	getRes        *catalogapp.Product
	publishRes    *catalogapp.Product
	unpublishRes  *catalogapp.Product
	avail         map[string]int64
	lastStatus    string
	lastQuery     string
	lastCursor    string
	lastLimit     int
	lastProductID string
}

func (f *fakeCatalog) ListProductsAdmin(_ context.Context, status, query string, limit int, cursor string) ([]catalogapp.Product, string, error) {
	f.calls++
	f.lastStatus, f.lastQuery, f.lastLimit, f.lastCursor = status, query, limit, cursor
	if f.err != nil {
		return nil, "", f.err
	}
	return f.listRes, f.listNext, nil
}

func (f *fakeCatalog) GetProductAdmin(_ context.Context, id string) (*catalogapp.Product, error) {
	f.calls++
	f.lastProductID = id
	if f.err != nil {
		return nil, f.err
	}
	return f.getRes, nil
}

func (f *fakeCatalog) PublishProduct(_ context.Context, id string) (*catalogapp.Product, error) {
	f.calls++
	f.lastProductID = id
	if f.err != nil {
		return nil, f.err
	}
	return f.publishRes, nil
}

func (f *fakeCatalog) UnpublishProduct(_ context.Context, id string) (*catalogapp.Product, error) {
	f.calls++
	f.lastProductID = id
	if f.err != nil {
		return nil, f.err
	}
	return f.unpublishRes, nil
}

func (f *fakeCatalog) SKUAvailability(_ context.Context, _ []catalogapp.SKU) (map[string]int64, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.avail == nil {
		return map[string]int64{}, nil
	}
	return f.avail, nil
}

type fakeInventory struct {
	calls      int
	err        error
	listRes    []inventoryapp.LevelRow
	listNext   string
	levelRow   *inventoryapp.LevelRow
	onHand     int64
	reserved   int64
	lastLimit  int
	lastCursor string
	lastSKU    string
	lastAdjust inventoryapp.AdjustInput
}

func (f *fakeInventory) List(_ context.Context, limit int, afterSkuID string) ([]inventoryapp.LevelRow, string, error) {
	f.calls++
	f.lastLimit, f.lastCursor = limit, afterSkuID
	if f.err != nil {
		return nil, "", f.err
	}
	return f.listRes, f.listNext, nil
}

func (f *fakeInventory) Adjust(_ context.Context, skuID string, in inventoryapp.AdjustInput) (int64, int64, error) {
	f.calls++
	f.lastSKU, f.lastAdjust = skuID, in
	if f.err != nil {
		return 0, 0, f.err
	}
	return f.onHand, f.reserved, nil
}

func (f *fakeInventory) GetLevelRow(_ context.Context, skuID string) (*inventoryapp.LevelRow, error) {
	f.lastSKU = skuID
	if f.err != nil {
		return nil, f.err
	}
	return f.levelRow, nil
}

type mcpFakes struct {
	orders    *fakeOrders
	payment   *fakePayment
	catalog   *fakeCatalog
	inventory *fakeInventory
}

func newHandlerForTest() (*Handler, *mcpFakes) {
	fakes := &mcpFakes{
		orders: &fakeOrders{
			listRes: []ordersapp.Order{{
				ID: testOrderID, OrderNumber: "ORD-20270102-0001", Email: "buyer@example.test",
				Status: "pending_payment", PaymentStatus: "unpaid", FulfillmentStatus: "unfulfilled", RefundStatus: "none",
				Currency: "USD", SubtotalMinor: 1999, GrandTotalMinor: 2499, ShippingMethodID: "standard",
				ShippingAddress: ordersapp.Address{RecipientName: "Alice", Line1: "1 Main St", City: "Austin", CountryCode: "US"},
				Items: []ordersapp.OrderItem{{
					ID: "01900000-0000-7000-8000-000000000111", SkuID: testSKUID, ProductID: testProductID,
					ProductName: "Demo Tee", SkuCode: "SKU-DEMO", Quantity: 1, UnitPriceMinor: 1999,
					LineSubtotalMinor: 1999, LineTotalMinor: 1999, Currency: "USD",
				}},
			}},
			listNext:  "next-order-cursor",
			getRes:    &ordersapp.Order{ID: testOrderID, OrderNumber: "ORD-20270102-0001", Email: "buyer@example.test", Status: "pending_payment", Currency: "USD"},
			cancelRes: &ordersapp.Order{ID: testOrderID, OrderNumber: "ORD-20270102-0001", Email: "buyer@example.test", Status: "cancelled", Currency: "USD"},
			shipRes:   &ordersapp.Order{ID: testOrderID, OrderNumber: "ORD-20270102-0001", Email: "buyer@example.test", Status: "fulfilled", FulfillmentStatus: "fulfilled", Currency: "USD"},
		},
		payment: &fakePayment{res: &paymentapp.Refund{
			ID: "01900000-0000-7000-8000-000000000501", RefundNumber: "RFD-20270102-ABCD", OrderID: testOrderID,
			PaymentID: "01900000-0000-7000-8000-000000000601", Status: "succeeded", AmountMinor: 2499, Currency: "USD", Reason: "customer_return",
		}},
		catalog: &fakeCatalog{
			listRes: []catalogapp.Product{{
				ID: testProductID, Handle: "demo-tee", Status: "published", Version: 2,
				SKUs: []catalogapp.SKU{{ID: testSKUID, SKUCode: "SKU-DEMO", PriceMinor: 1999, Currency: "USD", Version: 1}},
			}},
			listNext: "next-product-cursor",
			getRes: &catalogapp.Product{
				ID: testProductID, Handle: "demo-tee", Status: "published", Version: 2,
				SKUs: []catalogapp.SKU{{ID: testSKUID, SKUCode: "SKU-DEMO", PriceMinor: 1999, Currency: "USD", Version: 1}},
			},
			publishRes: &catalogapp.Product{
				ID: testProductID, Handle: "demo-tee", Status: "published", Version: 3,
				SKUs: []catalogapp.SKU{{ID: testSKUID, SKUCode: "SKU-DEMO", PriceMinor: 1999, Currency: "USD", Version: 1}},
			},
			unpublishRes: &catalogapp.Product{
				ID: testProductID, Handle: "demo-tee", Status: "unpublished", Version: 4,
				SKUs: []catalogapp.SKU{{ID: testSKUID, SKUCode: "SKU-DEMO", PriceMinor: 1999, Currency: "USD", Version: 1}},
			},
			avail: map[string]int64{testSKUID: 7},
		},
		inventory: &fakeInventory{
			listRes:  []inventoryapp.LevelRow{{SkuID: testSKUID, SkuCode: "SKU-DEMO", WarehouseID: "default", OnHand: 10, Reserved: 3}},
			listNext: "next-sku-cursor",
			levelRow: &inventoryapp.LevelRow{SkuID: testSKUID, SkuCode: "SKU-DEMO", WarehouseID: "default", OnHand: 15, Reserved: 3},
			onHand:   15, reserved: 3,
		},
	}
	h := New(fakes.orders, fakes.payment, fakes.catalog, fakes.inventory, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	// 审计日志查询默认以桩替代数据库（需要真实查询条件的用例自行覆盖）。
	h.listAudit = func(context.Context, *db.DB, auditLogQuery) (*adm.AuditLogList, error) {
		return &adm.AuditLogList{Items: []adm.AuditLog{}}, nil
	}
	// 幂等执行器默认以不触达数据库的桩替代（需要核对 scope/key/指纹的用例自行覆盖）。
	h.runIdem = func(ctx context.Context, _ *db.DB, _, _, _ string, fn func(ctx context.Context) (int, any, error)) (json.RawMessage, error) {
		_, res, err := fn(ctx)
		if err != nil {
			return nil, err
		}
		return marshalResult(res)
	}
	return h, fakes
}

// ---------- JSON-RPC 测试辅助 ----------

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// postRPC 向处理器发送 JSON-RPC 请求（ctx 携带鉴权主体；body 原样发送）。
func postRPC(t *testing.T, h http.Handler, ctx context.Context, method, body string) (*httptest.ResponseRecorder, *rpcEnvelope) {
	t.Helper()
	req := httptest.NewRequest(method, Endpoint, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if method != http.MethodPost || rec.Code != http.StatusOK {
		return rec, nil
	}
	var env rpcEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON-RPC: %v (%s)", err, rec.Body.String())
	}
	return rec, &env
}

// superAdminCtx 返回 super_admin 主体（拥有全部权限）。
func superAdminCtx() context.Context {
	return authctx.WithPrincipal(context.Background(), authctx.Principal{
		Kind: authctx.KindAdmin, ID: testAdminID, Email: "admin@example.test", Roles: []string{"super_admin"},
	})
}

// adminWithPermsCtx 返回仅拥有指定权限点的管理员主体。
func adminWithPermsCtx(perms ...string) context.Context {
	return authctx.WithPrincipal(context.Background(), authctx.Principal{
		Kind: authctx.KindAdmin, ID: testAdminID, Email: "limited@example.test", Roles: []string{"operator"}, Permissions: perms,
	})
}

func rpcCallBody(id any, method string, params any) string {
	req := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != nil {
		req["id"] = id
	}
	if params != nil {
		req["params"] = params
	}
	b, _ := json.Marshal(req)
	return string(b)
}

func toolCallBody(name string, args map[string]any) string {
	return rpcCallBody(1, "tools/call", map[string]any{"name": name, "arguments": args})
}

// parseToolResult 解析 tools/call 的 result（content[0].text + isError）。
func parseToolResult(t *testing.T, env *rpcEnvelope) (isError bool, text string) {
	t.Helper()
	if env == nil || env.Error != nil {
		t.Fatalf("期望 tools/call 成功响应，实际 error=%+v", env)
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(env.Result, &res); err != nil {
		t.Fatalf("解析 tool result 失败: %v (%s)", err, env.Result)
	}
	if len(res.Content) != 1 || res.Content[0].Type != "text" {
		t.Fatalf("tool result content 不符: %s", env.Result)
	}
	return res.IsError, res.Content[0].Text
}

// toolErrorCode 解析 isError 工具结果的错误码。
func toolErrorCode(t *testing.T, text string) (code, message string) {
	t.Helper()
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(text), &body); err != nil {
		t.Fatalf("工具错误文本不是合法 JSON: %v (%s)", err, text)
	}
	return body.Error.Code, body.Error.Message
}

func schemaStrings(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func containsString(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

func numIs(v any, want float64) bool {
	f, ok := v.(float64)
	return ok && f == want
}

// ---------- 幂等桩 ----------

type idemRecord struct {
	scope       string
	key         string
	fingerprint string
}

// stubIdem 返回不触达数据库的幂等执行桩：记录 scope/key/指纹后直接执行 fn 并序列化结果。
func stubIdem(recs *[]idemRecord) idemRunner {
	return func(ctx context.Context, _ *db.DB, scope, key, fingerprint string, fn func(ctx context.Context) (int, any, error)) (json.RawMessage, error) {
		*recs = append(*recs, idemRecord{scope: scope, key: key, fingerprint: fingerprint})
		_, res, err := fn(ctx)
		if err != nil {
			return nil, err
		}
		return marshalResult(res)
	}
}

// ---------- UC-ADMIN-008：协议握手与信封 ----------

// spec: UC-ADMIN-008
func TestAdminMCPInitializeAndEnvelope(t *testing.T) {
	h, _ := newHandlerForTest()
	ctx := superAdminCtx()

	// initialize：serverInfo.name = niceshoply-admin；受支持版本回显；capabilities.tools.listChanged=false。
	_, env := postRPC(t, h, ctx, http.MethodPost, rpcCallBody(1, "initialize", map[string]any{"protocolVersion": "2025-06-18"}))
	if env == nil || env.Error != nil {
		t.Fatalf("initialize 失败: %+v", env)
	}
	var initRes struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools map[string]any `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(env.Result, &initRes); err != nil {
		t.Fatalf("解析 initialize 失败: %v", err)
	}
	if initRes.ProtocolVersion != "2025-06-18" || initRes.ServerInfo.Name != ServerName || initRes.ServerInfo.Version != ServerVersion {
		t.Fatalf("initialize result 不符: %+v", initRes)
	}
	if ServerName != "niceshoply-admin" {
		t.Fatalf("serverInfo.name 必须为 niceshoply-admin，实际 %q", ServerName)
	}
	if initRes.Capabilities.Tools == nil || initRes.Capabilities.Tools["listChanged"] != false {
		t.Fatalf("capabilities.tools.listChanged 必须为 false: %s", env.Result)
	}
	if !strings.Contains(initRes.Instructions, "confirm") || !strings.Contains(initRes.Instructions, "管理后台") {
		t.Fatalf("instructions 应为中文管理后台说明: %q", initRes.Instructions)
	}
	// 三个受支持版本均回显。
	for _, pv := range []string{"2025-03-26", "2025-06-18", "2025-11-25"} {
		_, env = postRPC(t, h, ctx, http.MethodPost, rpcCallBody(1, "initialize", map[string]any{"protocolVersion": pv}))
		if err := json.Unmarshal(env.Result, &initRes); err != nil || initRes.ProtocolVersion != pv {
			t.Fatalf("受支持版本 %s 应回显: %s", pv, env.Result)
		}
	}
	// 不受支持版本 / 缺省 → 2025-11-25。
	_, env = postRPC(t, h, ctx, http.MethodPost, rpcCallBody(1, "initialize", map[string]any{"protocolVersion": "2025-01-01"}))
	if err := json.Unmarshal(env.Result, &initRes); err != nil || initRes.ProtocolVersion != DefaultProtocolVersion {
		t.Fatalf("不受支持版本应返回 %s: %s", DefaultProtocolVersion, env.Result)
	}
	_, env = postRPC(t, h, ctx, http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	if err := json.Unmarshal(env.Result, &initRes); err != nil || initRes.ProtocolVersion != DefaultProtocolVersion {
		t.Fatalf("缺省版本应返回 %s: %s", DefaultProtocolVersion, env.Result)
	}
	// ping → 空对象结果。
	_, env = postRPC(t, h, ctx, http.MethodPost, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if env == nil || env.Error != nil || strings.TrimSpace(string(env.Result)) != "{}" {
		t.Fatalf("ping 应返回 {}: %+v", env)
	}

	// 解析失败 / 空体 / 超 64 KiB → -32700（id=null）。
	_, env = postRPC(t, h, ctx, http.MethodPost, `{"jsonrpc":`)
	if env == nil || env.Error == nil || env.Error.Code != CodeParseError || string(env.ID) != "null" || env.JSONRPC != JSONRPCVersion {
		t.Fatalf("非法 JSON 应返回 -32700: %+v", env)
	}
	_, env = postRPC(t, h, ctx, http.MethodPost, "   ")
	if env == nil || env.Error == nil || env.Error.Code != CodeParseError {
		t.Fatalf("空体应返回 -32700: %+v", env)
	}
	big := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"x":"` + strings.Repeat("a", MaxRequestBodyBytes) + `"}}`
	_, env = postRPC(t, h, ctx, http.MethodPost, big)
	if env == nil || env.Error == nil || env.Error.Code != CodeParseError {
		t.Fatalf("超过 64 KiB 应返回 -32700: %+v", env)
	}
	// 批量数组 → -32600；非对象 → -32600；非法 jsonrpc/方法缺失/id 非法 → -32600。
	_, env = postRPC(t, h, ctx, http.MethodPost, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`)
	if env == nil || env.Error == nil || env.Error.Code != CodeInvalidRequest {
		t.Fatalf("批量请求应返回 -32600: %+v", env)
	}
	_, env = postRPC(t, h, ctx, http.MethodPost, `"hello"`)
	if env == nil || env.Error == nil || env.Error.Code != CodeInvalidRequest {
		t.Fatalf("非对象请求应返回 -32600: %+v", env)
	}
	_, env = postRPC(t, h, ctx, http.MethodPost, `{"jsonrpc":"1.0","id":1,"method":"ping"}`)
	if env == nil || env.Error == nil || env.Error.Code != CodeInvalidRequest {
		t.Fatalf("非法 jsonrpc 版本应返回 -32600: %+v", env)
	}
	_, env = postRPC(t, h, ctx, http.MethodPost, `{"jsonrpc":"2.0","id":1}`)
	if env == nil || env.Error == nil || env.Error.Code != CodeInvalidRequest {
		t.Fatalf("缺少 method 应返回 -32600: %+v", env)
	}
	_, env = postRPC(t, h, ctx, http.MethodPost, `{"jsonrpc":"2.0","id":true,"method":"ping"}`)
	if env == nil || env.Error == nil || env.Error.Code != CodeInvalidRequest {
		t.Fatalf("非法 id 应返回 -32600: %+v", env)
	}
	// 未知方法 → -32601。
	_, env = postRPC(t, h, ctx, http.MethodPost, `{"jsonrpc":"2.0","id":9,"method":"resources/list"}`)
	if env == nil || env.Error == nil || env.Error.Code != CodeMethodNotFound {
		t.Fatalf("未知方法应返回 -32601: %+v", env)
	}
	// 通知（无 id）→ HTTP 202 空体。
	rec, _ := postRPC(t, h, ctx, http.MethodPost, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Fatalf("通知应返回 202 空体: status=%d body=%q", rec.Code, rec.Body.String())
	}
	// 带 id 的 notifications/* → 正常 JSON-RPC 空对象结果。
	_, env = postRPC(t, h, ctx, http.MethodPost, `{"jsonrpc":"2.0","id":3,"method":"notifications/cancelled"}`)
	if env == nil || env.Error != nil || strings.TrimSpace(string(env.Result)) != "{}" {
		t.Fatalf("带 id 的 notifications/* 应返回 {}: %+v", env)
	}
	// GET / DELETE → 405 + Allow: POST（处理器兜底）。
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		rec, _ := postRPC(t, h, ctx, method, "")
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
			t.Fatalf("%s 应返回 405 Allow: POST: status=%d allow=%q", method, rec.Code, rec.Header().Get("Allow"))
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["code"] != "VALIDATION_FAILED" {
			t.Fatalf("%s 405 应返回统一 JSON 错误包: %s", method, rec.Body.String())
		}
	}
}

// spec: UC-ADMIN-008
func TestAdminMCPToolsList(t *testing.T) {
	h, _ := newHandlerForTest()
	_, env := postRPC(t, h, superAdminCtx(), http.MethodPost, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if env == nil || env.Error != nil {
		t.Fatalf("tools/list 失败: %+v", env)
	}
	var res struct {
		Tools []Tool `json:"tools"`
	}
	if err := json.Unmarshal(env.Result, &res); err != nil {
		t.Fatalf("解析 tools/list 失败: %v", err)
	}
	wantNames := []string{
		"list_orders", "get_order", "list_inventory", "list_products", "get_product", "list_audit_logs",
		"adjust_inventory", "publish_product", "unpublish_product", "cancel_order", "ship_order", "refund_order",
	}
	if len(res.Tools) != len(wantNames) {
		t.Fatalf("应暴露 %d 个工具，实际 %d", len(wantNames), len(res.Tools))
	}
	byName := map[string]Tool{}
	for i, tool := range res.Tools {
		if tool.Name != wantNames[i] {
			t.Fatalf("工具顺序不符: tools[%d]=%q want %q", i, tool.Name, wantNames[i])
		}
		byName[tool.Name] = tool
		if tool.Title == "" || tool.Description == "" || tool.Annotations.Title != tool.Title {
			t.Fatalf("工具 %s 的 title/description/annotations.title 不完整", tool.Name)
		}
		if tool.InputSchema["type"] != "object" || tool.InputSchema["additionalProperties"] != false {
			t.Fatalf("工具 %s inputSchema 必须为 object 且 additionalProperties=false", tool.Name)
		}
		if tool.Annotations.OpenWorldHint {
			t.Fatalf("工具 %s openWorldHint 应为 false", tool.Name)
		}
	}
	// 契约描述逐一对齐。
	wantDesc := map[string]string{
		"list_orders":       "按状态/关键词分页查询订单（只读），返回 AdminOrderList JSON 文本。",
		"get_order":         "按订单 ID 获取订单详情（只读）。",
		"list_inventory":    "分页查询 SKU 库存（只读）。",
		"list_products":     "按状态/关键词分页查询商品（只读），含草稿与已下架商品。",
		"get_product":       "按商品 ID 获取商品详情（只读）。",
		"list_audit_logs":   "按资源类型/动作分页查询后台审计日志（只读）。",
		"adjust_inventory":  "调整指定 SKU 的现有库存（写操作，需 confirm=true）；写入既有审计日志。",
		"publish_product":   "将商品发布上架（写操作，需 confirm=true）；写入既有审计日志。",
		"unpublish_product": "将商品下架（写操作，需 confirm=true）；写入既有审计日志。",
		"cancel_order":      "取消指定订单（写操作，需 confirm=true）；写入既有审计日志。",
		"ship_order":        "为订单创建发货单（写操作，需 confirm=true）；省略 order_item_ids 表示整单发货。",
		"refund_order":      "为订单创建退款（写操作，需 confirm=true）；金额为最小单位整数 + ISO 4217 币种。",
	}
	for name, desc := range wantDesc {
		if byName[name].Description != desc {
			t.Fatalf("工具 %s 描述与契约不一致: %q", name, byName[name].Description)
		}
	}
	// 只读工具注解与属性。
	for _, name := range []string{"list_orders", "get_order", "list_inventory", "list_products", "get_product", "list_audit_logs"} {
		tool := byName[name]
		if !tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint || !tool.Annotations.IdempotentHint {
			t.Fatalf("只读工具 %s 注解不符: %+v", name, tool.Annotations)
		}
		if _, has := tool.InputSchema["properties"].(map[string]any)["confirm"]; has {
			t.Fatalf("只读工具 %s 不应包含 confirm", name)
		}
	}
	// 写工具注解、confirm 与 idempotency_key。
	writeDestructive := map[string]bool{
		"adjust_inventory":  true,
		"publish_product":   false,
		"unpublish_product": true,
		"cancel_order":      true,
		"ship_order":        false,
		"refund_order":      true,
	}
	withIdemKey := map[string]bool{"adjust_inventory": true, "refund_order": true}
	for name, destructive := range writeDestructive {
		tool := byName[name]
		if tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint != destructive || tool.Annotations.IdempotentHint {
			t.Fatalf("写工具 %s 注解不符: %+v", name, tool.Annotations)
		}
		props := tool.InputSchema["properties"].(map[string]any)
		confirm, ok := props["confirm"].(map[string]any)
		if !ok || confirm["type"] != "boolean" || confirm["const"] != true {
			t.Fatalf("写工具 %s 的 confirm 必须是 {type:boolean, const:true}: %+v", name, props["confirm"])
		}
		required := schemaStrings(tool.InputSchema["required"])
		if !containsString(required, "confirm") {
			t.Fatalf("写工具 %s 的 required 必须包含 confirm: %v", name, required)
		}
		key, hasKey := props["idempotency_key"]
		if withIdemKey[name] != hasKey {
			t.Fatalf("写工具 %s 的 idempotency_key 声明不符（期望 %v，实际 %v）", name, withIdemKey[name], hasKey)
		}
		if hasKey {
			km, ok := key.(map[string]any)
			if !ok || !numIs(km["minLength"], 16) || !numIs(km["maxLength"], 255) || km["type"] != "string" {
				t.Fatalf("写工具 %s 的 idempotency_key 定义不符: %+v", name, key)
			}
		}
	}
	// 属性集合与契约一致。
	checkProps := func(name string, want ...string) {
		t.Helper()
		props := byName[name].InputSchema["properties"].(map[string]any)
		if len(props) != len(want) {
			t.Fatalf("工具 %s 属性数量不符: got %d want %d", name, len(props), len(want))
		}
		for _, k := range want {
			if _, ok := props[k]; !ok {
				t.Fatalf("工具 %s 缺少属性 %s", name, k)
			}
		}
	}
	checkProps("list_orders", "status", "query", "limit", "cursor")
	checkProps("get_order", "order_id")
	checkProps("list_inventory", "limit", "cursor")
	checkProps("list_products", "status", "query", "limit", "cursor")
	checkProps("get_product", "product_id")
	checkProps("list_audit_logs", "resource_type", "action", "limit", "cursor")
	checkProps("adjust_inventory", "sku_id", "delta_on_hand", "reason", "confirm", "idempotency_key")
	checkProps("publish_product", "product_id", "confirm")
	checkProps("unpublish_product", "product_id", "confirm")
	checkProps("cancel_order", "order_id", "reason", "confirm")
	checkProps("ship_order", "order_id", "carrier", "tracking_number", "order_item_ids", "confirm")
	checkProps("refund_order", "order_id", "amount_minor", "currency", "reason", "restock", "confirm", "idempotency_key")
	// required 集合。
	checkRequired := func(name string, want ...string) {
		t.Helper()
		required := schemaStrings(byName[name].InputSchema["required"])
		if len(required) != len(want) {
			t.Fatalf("工具 %s required 数量不符: got %v want %v", name, required, want)
		}
		for _, k := range want {
			if !containsString(required, k) {
				t.Fatalf("工具 %s required 缺少 %s: %v", name, k, required)
			}
		}
	}
	checkRequired("get_order", "order_id")
	checkRequired("get_product", "product_id")
	checkRequired("adjust_inventory", "sku_id", "delta_on_hand", "reason", "confirm")
	checkRequired("publish_product", "product_id", "confirm")
	checkRequired("unpublish_product", "product_id", "confirm")
	checkRequired("cancel_order", "order_id", "reason", "confirm")
	checkRequired("ship_order", "order_id", "carrier", "tracking_number", "confirm")
	checkRequired("refund_order", "order_id", "amount_minor", "currency", "reason", "confirm")
	// 枚举值。
	enumOf := func(tool, prop string) []string {
		t.Helper()
		p := byName[tool].InputSchema["properties"].(map[string]any)[prop].(map[string]any)
		return schemaStrings(p["enum"])
	}
	if got := strings.Join(enumOf("list_orders", "status"), ","); got != "pending_payment,paid,processing,fulfilled,completed,cancelled" {
		t.Fatalf("list_orders.status 枚举不符: %s", got)
	}
	if got := strings.Join(enumOf("list_products", "status"), ","); got != "draft,published,unpublished" {
		t.Fatalf("list_products.status 枚举不符: %s", got)
	}
	// 数值/字符串约束。
	props := func(tool string) map[string]any { return byName[tool].InputSchema["properties"].(map[string]any) }
	if !numIs(props("list_orders")["query"].(map[string]any)["maxLength"], 200) || !numIs(props("list_audit_logs")["action"].(map[string]any)["maxLength"], 100) {
		t.Fatalf("query/action maxLength 不符")
	}
	if !numIs(props("refund_order")["amount_minor"].(map[string]any)["minimum"], 1) || props("refund_order")["currency"].(map[string]any)["pattern"] != "^[A-Z]{3}$" {
		t.Fatalf("refund_order amount_minor/currency 约束不符: %+v", props("refund_order"))
	}
	if props("adjust_inventory")["delta_on_hand"].(map[string]any)["description"] != "现有库存增减量（非 0，可为负）" {
		t.Fatalf("delta_on_hand description 不符")
	}
	if !numIs(props("ship_order")["carrier"].(map[string]any)["maxLength"], 100) || !numIs(props("ship_order")["tracking_number"].(map[string]any)["maxLength"], 200) {
		t.Fatalf("ship_order carrier/tracking_number maxLength 不符")
	}
}

// spec: UC-ADMIN-008
func TestAdminMCPInvalidParams(t *testing.T) {
	h, fakes := newHandlerForTest()
	ctx := superAdminCtx()
	expectInvalidParams := func(label, body string) {
		t.Helper()
		_, env := postRPC(t, h, ctx, http.MethodPost, body)
		if env == nil || env.Error == nil || env.Error.Code != CodeInvalidParams {
			t.Fatalf("%s: 应返回 -32602，实际 %+v", label, env)
		}
	}
	expectInvalidParams("未知工具", toolCallBody("delete_product", map[string]any{}))
	expectInvalidParams("未知字段", toolCallBody("list_orders", map[string]any{"foo": 1}))
	expectInvalidParams("arguments 非对象", rpcCallBody(1, "tools/call", map[string]any{"name": "list_orders", "arguments": "x"}))
	expectInvalidParams("tools/call 缺少 name", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`)
	expectInvalidParams("tools/call 未知字段", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_orders","foo":1}}`)
	expectInvalidParams("tools/call params 非对象", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":[]}`)
	expectInvalidParams("list_orders status 枚举非法", toolCallBody("list_orders", map[string]any{"status": "draft"}))
	expectInvalidParams("list_orders limit=0", toolCallBody("list_orders", map[string]any{"limit": 0}))
	expectInvalidParams("list_orders limit=51", toolCallBody("list_orders", map[string]any{"limit": 51}))
	expectInvalidParams("list_orders limit 非整数", toolCallBody("list_orders", map[string]any{"limit": 2.5}))
	expectInvalidParams("list_orders query 超长", toolCallBody("list_orders", map[string]any{"query": strings.Repeat("q", 201)}))
	expectInvalidParams("list_orders cursor 为 null", toolCallBody("list_orders", map[string]any{"cursor": nil}))
	expectInvalidParams("list_orders cursor 超长", toolCallBody("list_orders", map[string]any{"cursor": strings.Repeat("c", 513)}))
	expectInvalidParams("list_products status 枚举非法", toolCallBody("list_products", map[string]any{"status": "archived"}))
	expectInvalidParams("list_audit_logs resource_type 超长", toolCallBody("list_audit_logs", map[string]any{"resource_type": strings.Repeat("r", 101)}))
	expectInvalidParams("get_order 缺 order_id", toolCallBody("get_order", map[string]any{}))
	expectInvalidParams("get_order 非法 UUID", toolCallBody("get_order", map[string]any{"order_id": "x"}))
	expectInvalidParams("get_product 非法 UUID", toolCallBody("get_product", map[string]any{"product_id": "not-a-uuid"}))
	expectInvalidParams("adjust_inventory 缺 sku_id", toolCallBody("adjust_inventory", map[string]any{"delta_on_hand": 1, "reason": "x", "confirm": true}))
	expectInvalidParams("adjust_inventory delta_on_hand 非整数", toolCallBody("adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": "1", "reason": "x", "confirm": true}))
	expectInvalidParams("adjust_inventory reason 空串", toolCallBody("adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": 1, "reason": "", "confirm": true}))
	expectInvalidParams("adjust_inventory reason 超长", toolCallBody("adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": 1, "reason": strings.Repeat("r", 501), "confirm": true}))
	expectInvalidParams("adjust_inventory confirm 非布尔", toolCallBody("adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": 1, "reason": "x", "confirm": "true"}))
	expectInvalidParams("adjust_inventory confirm 为 null", toolCallBody("adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": 1, "reason": "x", "confirm": nil}))
	expectInvalidParams("adjust_inventory idempotency_key 过短", toolCallBody("adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": 1, "reason": "x", "confirm": true, "idempotency_key": "1234567"}))
	expectInvalidParams("adjust_inventory idempotency_key 过长", toolCallBody("adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": 1, "reason": "x", "confirm": true, "idempotency_key": strings.Repeat("k", 256)}))
	expectInvalidParams("publish_product 缺 product_id", toolCallBody("publish_product", map[string]any{"confirm": true}))
	expectInvalidParams("publish_product 不接受 idempotency_key", toolCallBody("publish_product", map[string]any{"product_id": testProductID, "confirm": true, "idempotency_key": "abcdefghijklmnop"}))
	expectInvalidParams("cancel_order 缺 reason", toolCallBody("cancel_order", map[string]any{"order_id": testOrderID, "confirm": true}))
	expectInvalidParams("ship_order 缺 carrier", toolCallBody("ship_order", map[string]any{"order_id": testOrderID, "tracking_number": "T1", "confirm": true}))
	expectInvalidParams("ship_order 缺 tracking_number", toolCallBody("ship_order", map[string]any{"order_id": testOrderID, "carrier": "UPS", "confirm": true}))
	expectInvalidParams("ship_order carrier 超长", toolCallBody("ship_order", map[string]any{"order_id": testOrderID, "carrier": strings.Repeat("c", 101), "tracking_number": "T1", "confirm": true}))
	expectInvalidParams("ship_order tracking_number 超长", toolCallBody("ship_order", map[string]any{"order_id": testOrderID, "carrier": "UPS", "tracking_number": strings.Repeat("t", 201), "confirm": true}))
	expectInvalidParams("ship_order order_item_ids 非数组", toolCallBody("ship_order", map[string]any{"order_id": testOrderID, "carrier": "UPS", "tracking_number": "T1", "order_item_ids": "x", "confirm": true}))
	expectInvalidParams("ship_order order_item_ids 含非法 UUID", toolCallBody("ship_order", map[string]any{"order_id": testOrderID, "carrier": "UPS", "tracking_number": "T1", "order_item_ids": []string{"bad"}, "confirm": true}))
	expectInvalidParams("refund_order amount_minor=0", toolCallBody("refund_order", map[string]any{"order_id": testOrderID, "amount_minor": 0, "currency": "USD", "reason": "x", "confirm": true}))
	expectInvalidParams("refund_order currency 格式非法", toolCallBody("refund_order", map[string]any{"order_id": testOrderID, "amount_minor": 1, "currency": "usd", "reason": "x", "confirm": true}))
	expectInvalidParams("refund_order restock 非布尔", toolCallBody("refund_order", map[string]any{"order_id": testOrderID, "amount_minor": 1, "currency": "USD", "reason": "x", "restock": "yes", "confirm": true}))
	expectInvalidParams("refund_order idempotency_key 过短", toolCallBody("refund_order", map[string]any{"order_id": testOrderID, "amount_minor": 1, "currency": "USD", "reason": "x", "confirm": true, "idempotency_key": "short"}))

	if fakes.orders.calls != 0 || fakes.payment.calls != 0 || fakes.catalog.calls != 0 || fakes.inventory.calls != 0 {
		t.Fatalf("参数非法的请求不得触达服务层: orders=%d payment=%d catalog=%d inventory=%d",
			fakes.orders.calls, fakes.payment.calls, fakes.catalog.calls, fakes.inventory.calls)
	}
}

// spec: UC-ADMIN-008
func TestAdminMCPReadTools(t *testing.T) {
	h, fakes := newHandlerForTest()
	ctx := superAdminCtx()

	// list_orders：缺省参数（status/query/cursor 空，limit 20）。
	_, env := postRPC(t, h, ctx, http.MethodPost, toolCallBody("list_orders", map[string]any{}))
	isError, text := parseToolResult(t, env)
	if isError {
		t.Fatalf("list_orders 不应报错: %s", text)
	}
	if fakes.orders.lastStatus != "" || fakes.orders.lastQuery != "" || fakes.orders.lastLimit != 20 || fakes.orders.lastCursor != "" {
		t.Fatalf("list_orders 默认参数不符: status=%q query=%q limit=%d cursor=%q", fakes.orders.lastStatus, fakes.orders.lastQuery, fakes.orders.lastLimit, fakes.orders.lastCursor)
	}
	var orderList adm.AdminOrderList
	if err := json.Unmarshal([]byte(text), &orderList); err != nil || len(orderList.Items) != 1 || orderList.Items[0].OrderNumber != "ORD-20270102-0001" || orderList.NextCursor != "next-order-cursor" {
		t.Fatalf("list_orders 成功文本应为 AdminOrderList JSON: %s", text)
	}
	if orderList.Items[0].GrandTotal.AmountMinor != 2499 || len(orderList.Items[0].Items) != 1 || orderList.Items[0].Items[0].SkuCode != "SKU-DEMO" {
		t.Fatalf("list_orders 订单输出字段不符: %+v", orderList.Items[0])
	}
	if strings.Contains(text, "tenant_id") {
		t.Fatalf("工具输出不得包含 tenant_id: %s", text)
	}
	// 过滤参数透传。
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("list_orders", map[string]any{"status": "paid", "query": "ORD-2027", "cursor": " cur ", "limit": 5}))
	if isError, text = parseToolResult(t, env); isError || fakes.orders.lastStatus != "paid" || fakes.orders.lastQuery != "ORD-2027" || fakes.orders.lastCursor != "cur" || fakes.orders.lastLimit != 5 {
		t.Fatalf("list_orders 过滤参数透传失败: isError=%v status=%q query=%q cursor=%q limit=%d", isError, fakes.orders.lastStatus, fakes.orders.lastQuery, fakes.orders.lastCursor, fakes.orders.lastLimit)
	}

	// get_order：返回 AdminOrder JSON。
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("get_order", map[string]any{"order_id": strings.ToUpper(testOrderID)}))
	if isError, text = parseToolResult(t, env); isError {
		t.Fatalf("get_order 不应报错: %s", text)
	}
	if fakes.orders.lastOrderID != testOrderID {
		t.Fatalf("get_order 应透传小写规范 UUID: %q", fakes.orders.lastOrderID)
	}
	var orderOut adm.AdminOrder
	if err := json.Unmarshal([]byte(text), &orderOut); err != nil || orderOut.OrderNumber != "ORD-20270102-0001" {
		t.Fatalf("get_order 成功文本应为 AdminOrder JSON: %s", text)
	}

	// list_inventory：返回 InventoryList（available = on_hand - reserved）。
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("list_inventory", map[string]any{"limit": 10, "cursor": " sku-cursor "}))
	if isError, text = parseToolResult(t, env); isError {
		t.Fatalf("list_inventory 不应报错: %s", text)
	}
	if fakes.inventory.lastLimit != 10 || fakes.inventory.lastCursor != "sku-cursor" {
		t.Fatalf("list_inventory 参数透传失败: limit=%d cursor=%q", fakes.inventory.lastLimit, fakes.inventory.lastCursor)
	}
	var invList adm.InventoryList
	if err := json.Unmarshal([]byte(text), &invList); err != nil || len(invList.Items) != 1 || invList.Items[0].OnHand != 10 || invList.Items[0].Reserved != 3 || invList.Items[0].Available != 7 || invList.NextCursor != "next-sku-cursor" {
		t.Fatalf("list_inventory 成功文本应为 InventoryList JSON: %s", text)
	}

	// list_products：返回 AdminProductList（含 SKU 可售状态）。
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("list_products", map[string]any{"status": "published", "query": "demo", "limit": 3}))
	if isError, text = parseToolResult(t, env); isError {
		t.Fatalf("list_products 不应报错: %s", text)
	}
	if fakes.catalog.lastStatus != "published" || fakes.catalog.lastQuery != "demo" || fakes.catalog.lastLimit != 3 {
		t.Fatalf("list_products 参数透传失败: status=%q query=%q limit=%d", fakes.catalog.lastStatus, fakes.catalog.lastQuery, fakes.catalog.lastLimit)
	}
	var prodList adm.AdminProductList
	if err := json.Unmarshal([]byte(text), &prodList); err != nil || len(prodList.Items) != 1 || prodList.Items[0].Handle != "demo-tee" || prodList.Items[0].Skus[0].Available != true || prodList.NextCursor != "next-product-cursor" {
		t.Fatalf("list_products 成功文本应为 AdminProductList JSON: %s", text)
	}

	// get_product：返回 AdminProduct JSON。
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("get_product", map[string]any{"product_id": testProductID}))
	if isError, text = parseToolResult(t, env); isError {
		t.Fatalf("get_product 不应报错: %s", text)
	}
	var prodOut adm.AdminProduct
	if err := json.Unmarshal([]byte(text), &prodOut); err != nil || prodOut.Id.String() != testProductID || prodOut.Status != "published" || prodOut.Skus[0].SkuCode != "SKU-DEMO" {
		t.Fatalf("get_product 成功文本应为 AdminProduct JSON: %s", text)
	}

	// list_audit_logs：默认查询条件与透传（以桩函数替代数据库）。
	var gotQuery auditLogQuery
	h.listAudit = func(_ context.Context, _ *db.DB, q auditLogQuery) (*adm.AuditLogList, error) {
		gotQuery = q
		return &adm.AuditLogList{Items: []adm.AuditLog{{
			Id: httpx.ToUUID(testAuditLogID), ActorType: "admin", Action: "inventory.adjusted", ResourceType: "inventory", ResourceId: strPtr(testSKUID),
		}}, NextCursor: "next-audit-cursor"}, nil
	}
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("list_audit_logs", map[string]any{"resource_type": "inventory", "action": "inventory.adjusted", "limit": 7, "cursor": " ac "}))
	if isError, text = parseToolResult(t, env); isError {
		t.Fatalf("list_audit_logs 不应报错: %s", text)
	}
	if gotQuery.resourceType != "inventory" || gotQuery.action != "inventory.adjusted" || gotQuery.limit != 7 || gotQuery.cursor != "ac" {
		t.Fatalf("list_audit_logs 查询条件透传失败: %+v", gotQuery)
	}
	var auditList adm.AuditLogList
	if err := json.Unmarshal([]byte(text), &auditList); err != nil || len(auditList.Items) != 1 || auditList.Items[0].Action != "inventory.adjusted" || auditList.NextCursor != "next-audit-cursor" {
		t.Fatalf("list_audit_logs 成功文本应为 AuditLogList JSON: %s", text)
	}
	// 缺省 limit=20。
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("list_audit_logs", map[string]any{}))
	_, _ = parseToolResult(t, env)
	if gotQuery.limit != 20 || gotQuery.resourceType != "" || gotQuery.action != "" || gotQuery.cursor != "" {
		t.Fatalf("list_audit_logs 默认参数不符: %+v", gotQuery)
	}
}

// spec: UC-ADMIN-008
func TestAdminMCPBusinessErrors(t *testing.T) {
	h, fakes := newHandlerForTest()
	ctx := superAdminCtx()
	cases := []struct {
		err  error
		code string
	}{
		{apperr.New(apperr.CodeNotFound, "order not found"), "NOT_FOUND"},
		{apperr.New(apperr.CodeConflictState, "order cannot be cancelled"), "CONFLICT_STATE"},
		{apperr.New(apperr.CodeConflictIdempotent, "Idempotency-Key reused with a different request"), "CONFLICT_IDEMPOTENCY"},
		{apperr.New(apperr.CodeConflictDuplicate, "duplicate"), "CONFLICT_STATE"},
		{apperr.New(apperr.CodeForbidden, "admin account is disabled"), "FORBIDDEN"},
		{apperr.Required("reason"), "VALIDATION_FAILED"},
		{apperr.InvalidFormat("cursor", "invalid cursor"), "VALIDATION_FAILED"},
		{apperr.New(apperr.CodeOutOfRange, "amount_minor must be greater than zero"), "VALIDATION_FAILED"},
		{apperr.New(apperr.CodeInternal, "internal server error"), "INTERNAL_ERROR"},
	}
	for _, tc := range cases {
		fakes.orders.err = tc.err
		_, env := postRPC(t, h, ctx, http.MethodPost, toolCallBody("list_orders", map[string]any{}))
		isError, text := parseToolResult(t, env)
		if code, _ := toolErrorCode(t, text); !isError || code != tc.code {
			t.Fatalf("错误映射 %v: isError=%v code=%q want %q", tc.err, isError, code, tc.code)
		}
	}
	fakes.orders.err = nil
	// VALIDATION 细分码的 message 由 details 拼装（"field: reason"）。
	fakes.catalog.err = apperr.Validation("status", "invalid")
	_, env := postRPC(t, h, ctx, http.MethodPost, toolCallBody("list_products", map[string]any{}))
	isError, text := parseToolResult(t, env)
	if code, msg := toolErrorCode(t, text); !isError || code != "VALIDATION_FAILED" || msg != "status: invalid" {
		t.Fatalf("VALIDATION_FAILED 消息应由 details 拼装: isError=%v code=%q msg=%q", isError, code, msg)
	}
	fakes.catalog.err = nil
	// 非预期内部错误（非 apperr）→ JSON-RPC -32603，不泄露内部细节。
	fakes.orders.err = errors.New("sql: connection refused secret-dsn")
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("list_orders", map[string]any{}))
	if env == nil || env.Error == nil || env.Error.Code != CodeInternalError {
		t.Fatalf("非 apperr 内部错误应返回 -32603: %+v", env)
	}
	if strings.Contains(env.Error.Message, "secret-dsn") || strings.Contains(env.Error.Message, "sql") {
		t.Fatalf("内部错误不得泄露内部细节: %q", env.Error.Message)
	}
	fakes.orders.err = nil
}

// spec: UC-ADMIN-008
func TestAdminMCPPermissions(t *testing.T) {
	h, fakes := newHandlerForTest()

	// 只有 order:read 的管理员：订单只读可用；其余工具一律 FORBIDDEN 且不触达服务层。
	ctxOrderRead := adminWithPermsCtx("order:read")
	_, env := postRPC(t, h, ctxOrderRead, http.MethodPost, toolCallBody("list_orders", map[string]any{}))
	if isError, text := parseToolResult(t, env); isError {
		t.Fatalf("order:read 应可调用 list_orders: %s", text)
	}
	_, env = postRPC(t, h, ctxOrderRead, http.MethodPost, toolCallBody("get_order", map[string]any{"order_id": testOrderID}))
	if isError, text := parseToolResult(t, env); isError {
		t.Fatalf("order:read 应可调用 get_order: %s", text)
	}
	deniedCalls := []struct {
		tool string
		args map[string]any
	}{
		{"list_inventory", map[string]any{}},
		{"list_products", map[string]any{}},
		{"get_product", map[string]any{"product_id": testProductID}},
		{"list_audit_logs", map[string]any{}},
		{"adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": 1, "reason": "x", "confirm": true}},
		{"publish_product", map[string]any{"product_id": testProductID, "confirm": true}},
		{"unpublish_product", map[string]any{"product_id": testProductID, "confirm": true}},
		{"cancel_order", map[string]any{"order_id": testOrderID, "reason": "x", "confirm": true}},
		{"ship_order", map[string]any{"order_id": testOrderID, "carrier": "UPS", "tracking_number": "T1", "confirm": true}},
		{"refund_order", map[string]any{"order_id": testOrderID, "amount_minor": 1, "currency": "USD", "reason": "x", "confirm": true}},
	}
	beforeOrders, beforeCatalog, beforeInventory, beforePayment := fakes.orders.calls, fakes.catalog.calls, fakes.inventory.calls, fakes.payment.calls
	for _, tc := range deniedCalls {
		_, env := postRPC(t, h, ctxOrderRead, http.MethodPost, toolCallBody(tc.tool, tc.args))
		isError, text := parseToolResult(t, env)
		code, msg := toolErrorCode(t, text)
		if !isError || code != "FORBIDDEN" {
			t.Fatalf("无权限调用 %s 应返回 FORBIDDEN: isError=%v code=%q", tc.tool, isError, code)
		}
		if msg == "" {
			t.Fatalf("FORBIDDEN 应带中文说明: %s", text)
		}
	}
	if fakes.orders.calls != beforeOrders || fakes.catalog.calls != beforeCatalog || fakes.inventory.calls != beforeInventory || fakes.payment.calls != beforePayment {
		t.Fatalf("无权限不得触达服务层: orders=%d catalog=%d inventory=%d payment=%d",
			fakes.orders.calls-beforeOrders, fakes.catalog.calls-beforeCatalog, fakes.inventory.calls-beforeInventory, fakes.payment.calls-beforePayment)
	}

	// 各工具声明的权限点逐一验证：具备声明权限可调用（业务成功），仅具备任意其它权限为 FORBIDDEN。
	allTools := []struct {
		perm string
		tool string
		args map[string]any
	}{
		{"order:read", "list_orders", map[string]any{}},
		{"order:read", "get_order", map[string]any{"order_id": testOrderID}},
		{"inventory:write", "list_inventory", map[string]any{}},
		{"catalog:product.write", "list_products", map[string]any{}},
		{"catalog:product.write", "get_product", map[string]any{"product_id": testProductID}},
		{"audit:read", "list_audit_logs", map[string]any{}},
		{"inventory:write", "adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": 1, "reason": "x", "confirm": true}},
		{"catalog:product.write", "publish_product", map[string]any{"product_id": testProductID, "confirm": true}},
		{"catalog:product.write", "unpublish_product", map[string]any{"product_id": testProductID, "confirm": true}},
		{"order:write", "cancel_order", map[string]any{"order_id": testOrderID, "reason": "x", "confirm": true}},
		{"order:write", "ship_order", map[string]any{"order_id": testOrderID, "carrier": "UPS", "tracking_number": "T1", "confirm": true}},
		{"order:refund", "refund_order", map[string]any{"order_id": testOrderID, "amount_minor": 100, "currency": "USD", "reason": "x", "confirm": true}},
	}
	for _, tc := range allTools {
		// 拥有声明权限：可调用（业务成功）。
		_, env := postRPC(t, h, adminWithPermsCtx(tc.perm), http.MethodPost, toolCallBody(tc.tool, tc.args))
		if isError, text := parseToolResult(t, env); isError {
			t.Fatalf("拥有 %s 应可调用 %s: %s", tc.perm, tc.tool, text)
		}
		// 拥有任意其它权限（而非声明权限）：FORBIDDEN。
		for _, other := range []string{"order:read", "inventory:write", "catalog:product.write", "audit:read", "order:write", "order:refund"} {
			if other == tc.perm {
				continue
			}
			_, env := postRPC(t, h, adminWithPermsCtx(other), http.MethodPost, toolCallBody(tc.tool, tc.args))
			isError, text := parseToolResult(t, env)
			if code, _ := toolErrorCode(t, text); !isError || code != "FORBIDDEN" {
				t.Fatalf("仅拥有 %s 调用 %s（需要 %s）应返回 FORBIDDEN: isError=%v code=%q", other, tc.tool, tc.perm, isError, code)
			}
		}
	}

	// super_admin 角色全通（即使 Permissions 为空）。
	_, env = postRPC(t, h, superAdminCtx(), http.MethodPost, toolCallBody("list_audit_logs", map[string]any{}))
	if isError, text := parseToolResult(t, env); isError {
		t.Fatalf("super_admin 应拥有全部权限: %s", text)
	}
	// 缺少管理员主体 / 非管理员主体 → FORBIDDEN，不触达服务层。
	before := fakes.orders.calls
	_, env = postRPC(t, h, context.Background(), http.MethodPost, toolCallBody("list_orders", map[string]any{}))
	if isError, text := parseToolResult(t, env); !isError {
		t.Fatalf("缺少管理员主体应返回 FORBIDDEN: %s", text)
	} else if code, _ := toolErrorCode(t, text); code != "FORBIDDEN" {
		t.Fatalf("缺少管理员主体 code=%q want FORBIDDEN", code)
	}
	customerCtx := authctx.WithPrincipal(context.Background(), authctx.Principal{Kind: authctx.KindCustomer, ID: "c1"})
	_, env = postRPC(t, h, customerCtx, http.MethodPost, toolCallBody("list_orders", map[string]any{}))
	if isError, text := parseToolResult(t, env); !isError {
		t.Fatalf("非管理员主体应返回 FORBIDDEN: %s", text)
	}
	if fakes.orders.calls != before {
		t.Fatalf("无管理员主体不得触达服务层: %d → %d", before, fakes.orders.calls)
	}
}

// spec: UC-ADMIN-009
func TestAdminMCPWriteToolsRequireConfirmation(t *testing.T) {
	h, fakes := newHandlerForTest()
	ctx := superAdminCtx()
	cases := []struct {
		name string
		tool string
		args map[string]any
	}{
		{"adjust_inventory 缺 confirm", "adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": 1, "reason": "x"}},
		{"adjust_inventory confirm=false", "adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": 1, "reason": "x", "confirm": false}},
		{"adjust_inventory 缺 confirm 且其它必填也缺失", "adjust_inventory", map[string]any{}},
		{"publish_product 缺 confirm", "publish_product", map[string]any{"product_id": testProductID}},
		{"publish_product confirm=false", "publish_product", map[string]any{"product_id": testProductID, "confirm": false}},
		{"publish_product 缺 confirm 且缺 product_id", "publish_product", map[string]any{}},
		{"unpublish_product 缺 confirm", "unpublish_product", map[string]any{"product_id": testProductID}},
		{"unpublish_product confirm=false", "unpublish_product", map[string]any{"product_id": testProductID, "confirm": false}},
		{"cancel_order 缺 confirm", "cancel_order", map[string]any{"order_id": testOrderID, "reason": "x"}},
		{"cancel_order confirm=false", "cancel_order", map[string]any{"order_id": testOrderID, "reason": "x", "confirm": false}},
		{"ship_order 缺 confirm", "ship_order", map[string]any{"order_id": testOrderID, "carrier": "UPS", "tracking_number": "T1"}},
		{"ship_order confirm=false", "ship_order", map[string]any{"order_id": testOrderID, "carrier": "UPS", "tracking_number": "T1", "confirm": false}},
		{"refund_order 缺 confirm", "refund_order", map[string]any{"order_id": testOrderID, "amount_minor": 100, "currency": "USD", "reason": "x"}},
		{"refund_order confirm=false", "refund_order", map[string]any{"order_id": testOrderID, "amount_minor": 100, "currency": "USD", "reason": "x", "confirm": false}},
	}
	for _, tc := range cases {
		_, env := postRPC(t, h, ctx, http.MethodPost, toolCallBody(tc.tool, tc.args))
		isError, text := parseToolResult(t, env)
		if !isError {
			t.Fatalf("%s: 必须返回 isError=true: %s", tc.name, text)
		}
		code, message := toolErrorCode(t, text)
		if code != CodeConfirmationRequired {
			t.Fatalf("%s: code=%q want %s", tc.name, code, CodeConfirmationRequired)
		}
		if !strings.Contains(message, "确认") || !strings.Contains(message, "confirm") {
			t.Fatalf("%s: message 应为中文确认提示: %q", tc.name, message)
		}
	}
	if fakes.inventory.calls != 0 || fakes.catalog.calls != 0 || fakes.orders.calls != 0 || fakes.payment.calls != 0 {
		t.Fatalf("未确认的写工具不得触达服务层: inventory=%d catalog=%d orders=%d payment=%d",
			fakes.inventory.calls, fakes.catalog.calls, fakes.orders.calls, fakes.payment.calls)
	}
}

// spec: UC-ADMIN-008, UC-ADMIN-009
func TestAdminMCPMethodNotAllowedRoutes(t *testing.T) {
	h, _ := newHandlerForTest()
	r := chi.NewRouter()
	requireAdmin := func(perm string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Header.Get("Authorization") != "Bearer ok" {
					http.Error(w, `{"code":"AUTH_UNAUTHENTICATED"}`, http.StatusUnauthorized)
					return
				}
				next.ServeHTTP(w, req)
			})
		}
	}
	h.RegisterRoutes(r, requireAdmin)

	// GET/DELETE 不要求鉴权：405 + Allow: POST + JSON 错误体。
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		req := httptest.NewRequest(method, Endpoint, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
			t.Fatalf("%s 路由应返回 405 Allow: POST: status=%d allow=%q", method, rec.Code, rec.Header().Get("Allow"))
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["code"] != "VALIDATION_FAILED" {
			t.Fatalf("%s 应返回统一 JSON 错误包: %s", method, rec.Body.String())
		}
	}
	// POST 未认证 → 中间件 401（不走 JSON-RPC）。
	req := httptest.NewRequest(http.MethodPost, Endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST 未认证应返回 401: %d", rec.Code)
	}
	// POST 已认证 → JSON-RPC 200。
	req = httptest.NewRequest(http.MethodPost, Endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer ok")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"jsonrpc":"2.0"`) {
		t.Fatalf("POST 已认证应返回 JSON-RPC 200: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// ---------- UC-ADMIN-009：写工具成功路径与幂等 ----------

// spec: UC-ADMIN-009
func TestAdminMCPWriteToolsSuccessAndIdempotency(t *testing.T) {
	h, fakes := newHandlerForTest()
	ctx := superAdminCtx()
	var recs []idemRecord
	h.runIdem = stubIdem(&recs)

	// adjust_inventory：显式 idempotency_key 透传；scope/fingerprint 稳定；actor/request/IP 透传。
	_, env := postRPC(t, h, ctx, http.MethodPost, toolCallBody("adjust_inventory", map[string]any{
		"sku_id": testSKUID, "delta_on_hand": -5, "reason": "盘点差异", "confirm": true, "idempotency_key": "adjust-key-000001",
	}))
	isError, text := parseToolResult(t, env)
	if isError {
		t.Fatalf("adjust_inventory confirm=true 应成功: %s", text)
	}
	if len(recs) != 1 || recs[0].scope != "mcp.admin.adjust_inventory" || recs[0].key != "adjust-key-000001" || recs[0].fingerprint == "" {
		t.Fatalf("adjust_inventory 幂等参数不符: %+v", recs)
	}
	if fakes.inventory.lastSKU != testSKUID || fakes.inventory.lastAdjust.DeltaOnHand != -5 || fakes.inventory.lastAdjust.Reason != "盘点差异" || fakes.inventory.lastAdjust.ActorID != testAdminID {
		t.Fatalf("adjust_inventory 服务入参不符: %q %+v", fakes.inventory.lastSKU, fakes.inventory.lastAdjust)
	}
	var level adm.InventoryLevel
	if err := json.Unmarshal([]byte(text), &level); err != nil || level.OnHand != 15 || level.Reserved != 3 || level.Available != 12 || level.SkuId.String() != testSKUID {
		t.Fatalf("adjust_inventory 成功文本应为 InventoryLevel JSON: %s", text)
	}
	fpAdjust := recs[0].fingerprint
	// 同参数同指纹；不同参数不同指纹。
	recs = nil
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("adjust_inventory", map[string]any{
		"sku_id": testSKUID, "delta_on_hand": -5, "reason": "盘点差异", "confirm": true, "idempotency_key": "adjust-key-000002",
	}))
	if isError, text = parseToolResult(t, env); isError {
		t.Fatalf("adjust_inventory 第二次应成功: %s", text)
	}
	if len(recs) != 1 || recs[0].fingerprint != fpAdjust {
		t.Fatalf("同参数应得同指纹: %q vs %q", recs[0].fingerprint, fpAdjust)
	}
	recs = nil
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("adjust_inventory", map[string]any{
		"sku_id": testSKUID, "delta_on_hand": 5, "reason": "盘点差异", "confirm": true,
	}))
	if isError, text = parseToolResult(t, env); isError {
		t.Fatalf("adjust_inventory 第三次应成功: %s", text)
	}
	if len(recs) != 1 || recs[0].fingerprint == fpAdjust {
		t.Fatalf("不同参数应得不同指纹: %q vs %q", recs[0].fingerprint, fpAdjust)
	}
	// 未提供 idempotency_key → 每次生成新的 UUIDv7 幂等键（36 字符，不重复）。
	if !ids.Valid(recs[0].key) || len(recs[0].key) != 36 {
		t.Fatalf("未提供 idempotency_key 应生成 UUIDv7: %q", recs[0].key)
	}
	genKey1 := recs[0].key
	recs = nil
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("adjust_inventory", map[string]any{
		"sku_id": testSKUID, "delta_on_hand": 5, "reason": "盘点差异", "confirm": true,
	}))
	_, _ = parseToolResult(t, env)
	if len(recs) != 1 || recs[0].key == genKey1 || !ids.Valid(recs[0].key) {
		t.Fatalf("未提供 idempotency_key 每次应生成新键: %q vs %q", recs[0].key, genKey1)
	}

	// publish_product / unpublish_product：契约未声明 idempotency_key → 生成新键；服务返回 AdminProduct。
	for _, tc := range []struct {
		tool   string
		scope  string
		status string
	}{
		{"publish_product", "mcp.admin.publish_product", "published"},
		{"unpublish_product", "mcp.admin.unpublish_product", "unpublished"},
	} {
		recs = nil
		_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody(tc.tool, map[string]any{"product_id": testProductID, "confirm": true}))
		isError, text = parseToolResult(t, env)
		if isError {
			t.Fatalf("%s confirm=true 应成功: %s", tc.tool, text)
		}
		if len(recs) != 1 || recs[0].scope != tc.scope || !ids.Valid(recs[0].key) {
			t.Fatalf("%s 幂等参数不符: %+v", tc.tool, recs)
		}
		if fakes.catalog.lastProductID != testProductID {
			t.Fatalf("%s 应透传 product_id: %q", tc.tool, fakes.catalog.lastProductID)
		}
		var prod adm.AdminProduct
		if err := json.Unmarshal([]byte(text), &prod); err != nil || string(prod.Status) != tc.status || prod.Id.String() != testProductID {
			t.Fatalf("%s 成功文本应为 AdminProduct JSON: %s", tc.tool, text)
		}
	}

	// cancel_order：ActorKind=admin、ActorID 为管理员 ID。
	recs = nil
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("cancel_order", map[string]any{"order_id": testOrderID, "reason": "买家取消", "confirm": true}))
	isError, text = parseToolResult(t, env)
	if isError {
		t.Fatalf("cancel_order confirm=true 应成功: %s", text)
	}
	if len(recs) != 1 || recs[0].scope != "mcp.admin.cancel_order" || !ids.Valid(recs[0].key) {
		t.Fatalf("cancel_order 幂等参数不符: %+v", recs)
	}
	if fakes.orders.lastCancel.OrderID != testOrderID || fakes.orders.lastCancel.Reason != "买家取消" || fakes.orders.lastCancel.ActorKind != "admin" || fakes.orders.lastCancel.ActorID != testAdminID {
		t.Fatalf("cancel_order 服务入参不符: %+v", fakes.orders.lastCancel)
	}
	var cancelled adm.AdminOrder
	if err := json.Unmarshal([]byte(text), &cancelled); err != nil || cancelled.Status != "cancelled" {
		t.Fatalf("cancel_order 成功文本应为 AdminOrder JSON: %s", text)
	}

	// ship_order：省略 order_item_ids 表示整单发货（ItemIDs 为空）；提供时透传规范化 UUID。
	recs = nil
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("ship_order", map[string]any{"order_id": testOrderID, "carrier": "UPS", "tracking_number": "1Z999", "confirm": true}))
	isError, text = parseToolResult(t, env)
	if isError {
		t.Fatalf("ship_order confirm=true 应成功: %s", text)
	}
	if len(recs) != 1 || recs[0].scope != "mcp.admin.ship_order" || !ids.Valid(recs[0].key) {
		t.Fatalf("ship_order 幂等参数不符: %+v", recs)
	}
	if fakes.orders.lastShip.OrderID != testOrderID || fakes.orders.lastShip.Carrier != "UPS" || fakes.orders.lastShip.TrackingNumber != "1Z999" || len(fakes.orders.lastShip.ItemIDs) != 0 || fakes.orders.lastShip.ActorID != testAdminID {
		t.Fatalf("ship_order 整单发货入参不符: %+v", fakes.orders.lastShip)
	}
	itemID := "01900000-0000-7000-8000-000000000111"
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("ship_order", map[string]any{
		"order_id": testOrderID, "carrier": "UPS", "tracking_number": "1Z999", "order_item_ids": []string{strings.ToUpper(itemID)}, "confirm": true,
	}))
	if isError, text = parseToolResult(t, env); isError {
		t.Fatalf("ship_order 部分发货应成功: %s", text)
	}
	if len(fakes.orders.lastShip.ItemIDs) != 1 || fakes.orders.lastShip.ItemIDs[0] != itemID {
		t.Fatalf("ship_order order_item_ids 应规范化为小写 UUID: %+v", fakes.orders.lastShip.ItemIDs)
	}

	// refund_order：显式 idempotency_key 同时作为幂等键与 CreateRefundInput.IdempotencyKey；restock 缺省 false。
	recs = nil
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("refund_order", map[string]any{
		"order_id": testOrderID, "amount_minor": 2499, "currency": "USD", "reason": "customer_return",
		"confirm": true, "idempotency_key": "refund-key-000001",
	}))
	isError, text = parseToolResult(t, env)
	if isError {
		t.Fatalf("refund_order confirm=true 应成功: %s", text)
	}
	if len(recs) != 1 || recs[0].scope != "mcp.admin.refund_order" || recs[0].key != "refund-key-000001" {
		t.Fatalf("refund_order 幂等参数不符: %+v", recs)
	}
	in := fakes.payment.lastIn
	if in.OrderID != testOrderID || in.AmountMinor != 2499 || in.Currency != "USD" || in.Reason != "customer_return" || in.Restock || in.IdempotencyKey != "refund-key-000001" || in.ActorID != testAdminID {
		t.Fatalf("refund_order 服务入参不符: %+v", in)
	}
	var refund adm.Refund
	if err := json.Unmarshal([]byte(text), &refund); err != nil || refund.RefundNumber != "RFD-20270102-ABCD" || refund.Amount.AmountMinor != 2499 || refund.Status != "succeeded" {
		t.Fatalf("refund_order 成功文本应为 Refund JSON: %s", text)
	}
	// restock=true 透传；未提供 idempotency_key → 生成 UUIDv7 并透传。
	recs = nil
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("refund_order", map[string]any{
		"order_id": testOrderID, "amount_minor": 100, "currency": "USD", "reason": "partial", "restock": true, "confirm": true,
	}))
	if isError, text = parseToolResult(t, env); isError {
		t.Fatalf("refund_order restock=true 应成功: %s", text)
	}
	if len(recs) != 1 || !ids.Valid(recs[0].key) || !fakes.payment.lastIn.Restock || fakes.payment.lastIn.IdempotencyKey != recs[0].key {
		t.Fatalf("refund_order 生成幂等键/restock 透传失败: recs=%+v in=%+v", recs, fakes.payment.lastIn)
	}
	// 空白 reason → VALIDATION_FAILED（工具级 isError，不触达服务层）。
	beforePay := fakes.payment.calls
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("refund_order", map[string]any{
		"order_id": testOrderID, "amount_minor": 100, "currency": "USD", "reason": "   ", "confirm": true,
	}))
	isError, text = parseToolResult(t, env)
	if code, _ := toolErrorCode(t, text); !isError || code != "VALIDATION_FAILED" || fakes.payment.calls != beforePay {
		t.Fatalf("空白 reason 应返回 VALIDATION_FAILED 且不触达服务层: isError=%v code=%q calls=%d→%d", isError, code, beforePay, fakes.payment.calls)
	}
}

// spec: UC-ADMIN-009
func TestAdminMCPWriteToolServiceErrors(t *testing.T) {
	h, fakes := newHandlerForTest()
	ctx := superAdminCtx()
	var recs []idemRecord
	h.runIdem = stubIdem(&recs)

	// 业务错误映射：NOT_FOUND / CONFLICT_STATE / VALIDATION_FAILED / CONFLICT_IDEMPOTENCY。
	cases := []struct {
		err  error
		code string
	}{
		{apperr.New(apperr.CodeNotFound, "order not found"), "NOT_FOUND"},
		{apperr.New(apperr.CodeConflictState, "order cannot be cancelled in status paid"), "CONFLICT_STATE"},
		{apperr.New(apperr.CodeOutOfRange, "adjustment would make stock negative"), "VALIDATION_FAILED"},
		{apperr.New(apperr.CodeConflictIdempotent, "Idempotency-Key reused with a different request"), "CONFLICT_IDEMPOTENCY"},
	}
	for _, tc := range cases {
		fakes.orders.err = tc.err
		_, env := postRPC(t, h, ctx, http.MethodPost, toolCallBody("cancel_order", map[string]any{"order_id": testOrderID, "reason": "x", "confirm": true}))
		isError, text := parseToolResult(t, env)
		if code, _ := toolErrorCode(t, text); !isError || code != tc.code {
			t.Fatalf("写工具错误映射 %v: isError=%v code=%q want %q", tc.err, isError, code, tc.code)
		}
	}
	fakes.orders.err = nil
	// adjust_inventory：SKU 不存在（服务层 NOT_FOUND）；调整后无库存行 → NOT_FOUND。
	fakes.inventory.err = apperr.New(apperr.CodeNotFound, "sku not found")
	_, env := postRPC(t, h, ctx, http.MethodPost, toolCallBody("adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": 1, "reason": "x", "confirm": true}))
	isError, text := parseToolResult(t, env)
	if code, _ := toolErrorCode(t, text); !isError || code != "NOT_FOUND" {
		t.Fatalf("adjust_inventory NOT_FOUND 映射失败: isError=%v code=%q", isError, code)
	}
	fakes.inventory.err = nil
	fakes.inventory.levelRow = nil
	_, env = postRPC(t, h, ctx, http.MethodPost, toolCallBody("adjust_inventory", map[string]any{"sku_id": testSKUID, "delta_on_hand": 1, "reason": "x", "confirm": true}))
	isError, text = parseToolResult(t, env)
	if code, _ := toolErrorCode(t, text); !isError || code != "NOT_FOUND" {
		t.Fatalf("adjust_inventory 缺少库存行应返回 NOT_FOUND: isError=%v code=%q", isError, code)
	}
}
