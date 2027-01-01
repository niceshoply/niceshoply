//go:build integration

// spec: UC-ADMIN-008, UC-ADMIN-009
package integration

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"niceshoply/api/internal/platform/ids"
)

// 管理后台 MCP 网关（POST /api/admin/v1/mcp，RFC-2027-012 §4.2.2 / 契约 niceshoply-admin-mcp-v1.yaml）集成测试：
// 鉴权（401/403）与 405 Allow: POST、initialize/tools/list、只读工具、权限点逐工具校验（FORBIDDEN）、
// 写工具 confirm 守卫（CONFIRMATION_REQUIRED）、幂等键重放/冲突、6 个写工具成功路径与既有审计。

const mcpEndpoint = "/api/admin/v1/mcp"

// mcpRaw 发送 MCP 端点请求并返回状态码、原始响应体与响应头。
func mcpRaw(t *testing.T, method string, hdr map[string]string, body []byte) (int, []byte, http.Header) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, env.ts.URL+mcpEndpoint, rd)
	if err != nil {
		t.Fatalf("new mcp request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, mcpEndpoint, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, resp.Header
}

// mcpRPC 发送 JSON-RPC 请求（id=1）并返回 HTTP 状态码与解析后的信封。
func mcpRPC(t *testing.T, hdr map[string]string, method string, params any) (int, map[string]any) {
	t.Helper()
	payload := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		payload["params"] = params
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal rpc: %v", err)
	}
	st, body, _ := mcpRaw(t, http.MethodPost, hdr, b)
	var out map[string]any
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("mcp %s: 响应不是 JSON: %v (%s)", method, err, body)
		}
	}
	return st, out
}

// mcpToolCall 调用 tools/call 并解析工具结果（isError + content[0].text）；JSON-RPC error 直接失败。
func mcpToolCall(t *testing.T, hdr map[string]string, tool string, args map[string]any) (bool, string, map[string]any) {
	t.Helper()
	st, env := mcpRPC(t, hdr, "tools/call", map[string]any{"name": tool, "arguments": args})
	if st != http.StatusOK {
		t.Fatalf("tools/call %s: HTTP %d body=%v", tool, st, env)
	}
	if e, has := env["error"]; has && e != nil {
		t.Fatalf("tools/call %s: 意外 JSON-RPC error: %v", tool, e)
	}
	res := m(env["result"])
	content := list(res["content"])
	if len(content) != 1 || s(m(content[0])["type"]) != "text" {
		t.Fatalf("tools/call %s: content 不符: %v", tool, res)
	}
	isError, _ := res["isError"].(bool)
	return isError, s(m(content[0])["text"]), env
}

// mcpRPCError 返回 JSON-RPC error 的 code 与 message（断言存在）。
func mcpRPCError(t *testing.T, env map[string]any) (int64, string) {
	t.Helper()
	e := m(env["error"])
	if e == nil || e["code"] == nil {
		t.Fatalf("期望 JSON-RPC error，实际: %v", env)
	}
	return n(e["code"]), s(e["message"])
}

// mcpToolErr 解析 isError 工具结果文本中的 {"error":{"code","message"}}。
func mcpToolErr(t *testing.T, text string) (code, message string) {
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

// loginLimitedAdmin 创建一个仅拥有指定权限点的管理员并返回其认证头。
func loginLimitedAdmin(t *testing.T, role string, perms []string) map[string]string {
	t.Helper()
	email := strings.ReplaceAll(ids.New(), "-", "")[:12] + "@admin.example.test"
	createLimitedAdmin(t, email, "limited-pass-123", role, perms)
	st, login := api(t, http.MethodPost, "/api/admin/v1/auth/login", map[string]any{"email": email, "password": "limited-pass-123"}, nil)
	wantStatus(t, st, 200, login, "limited admin login")
	return bearer(s(login["access_token"]))
}

// auditCount 统计指定条件的审计日志条数。
func auditCount(t *testing.T, action, resourceID string) int64 {
	t.Helper()
	return sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = $2 AND resource_id = $3`, tid(), action, resourceID)
}

// UC-ADMIN-008：管理员登录 → initialize → notifications 202 → tools/list 12 工具 → list_orders →
// adjust_inventory 无 confirm 不改库存 → confirm 后改库存并写审计（RFC-2027-012 §8 主链路）。
func TestAdminMCPGateway(t *testing.T) {
	adminHdr := adminAuth(t)

	// initialize：协议版本协商与 serverInfo。
	st, env := mcpRPC(t, adminHdr, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	wantStatus(t, st, 200, env, "initialize")
	initRes := m(env["result"])
	if s(initRes["protocolVersion"]) != "2025-06-18" {
		t.Fatalf("initialize 应回显受支持版本 2025-06-18: %v", initRes)
	}
	si := m(initRes["serverInfo"])
	if s(si["name"]) != "niceshoply-admin" || s(si["version"]) == "" {
		t.Fatalf("serverInfo 不符: %v", si)
	}
	if m(m(initRes["capabilities"])["tools"]) == nil || s(initRes["instructions"]) == "" {
		t.Fatalf("capabilities/instructions 缺失: %v", initRes)
	}
	// 不受支持版本 → 2025-11-25。
	_, env = mcpRPC(t, adminHdr, "initialize", map[string]any{"protocolVersion": "2025-01-01"})
	if s(m(env["result"])["protocolVersion"]) != "2025-11-25" {
		t.Fatalf("不受支持版本应回退 2025-11-25: %v", env["result"])
	}
	// notifications/initialized（无 id）→ HTTP 202 空体。
	st, body, _ := mcpRaw(t, http.MethodPost, adminHdr, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	if st != http.StatusAccepted || len(bytes.TrimSpace(body)) != 0 {
		t.Fatalf("通知应返回 202 空体: status=%d body=%q", st, body)
	}

	// tools/list：12 个工具（6 只读 + 6 写）。
	_, env = mcpRPC(t, adminHdr, "tools/list", nil)
	if env["error"] != nil {
		t.Fatalf("tools/list 失败: %v", env)
	}
	tools := list(m(env["result"])["tools"])
	wantTools := []string{
		"list_orders", "get_order", "list_inventory", "list_products", "get_product", "list_audit_logs",
		"adjust_inventory", "publish_product", "unpublish_product", "cancel_order", "ship_order", "refund_order",
	}
	if len(tools) != len(wantTools) {
		t.Fatalf("tools/list 应返回 %d 个工具，实际 %d", len(wantTools), len(tools))
	}
	for i, name := range wantTools {
		if s(m(tools[i])["name"]) != name {
			t.Fatalf("tools[%d] 应为 %s，实际 %v", i, name, m(tools[i])["name"])
		}
	}

	// 种子：商品（初始库存 10）+ 订单。
	handle := "mcp-gw-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "MCP Tee", "MCP 商品", 1999, 10, "USD")
	sku := p.SKUs[0]
	c := registerCustomer(t, "mcp-gw")
	order := placeOrder(t, p, sku.Code, 1, "", &c)
	oid := s(order["id"])
	onHandBefore, reservedBefore := invRow(t, sku.ID)

	// list_orders：按订单号查询包含新订单。
	isError, text, _ := mcpToolCall(t, adminHdr, "list_orders", map[string]any{"query": s(order["order_number"]), "limit": 10})
	if isError {
		t.Fatalf("list_orders 失败: %s", text)
	}
	var orderList struct {
		Items []struct {
			ID          string `json:"id"`
			OrderNumber string `json:"order_number"`
			Status      string `json:"status"`
		} `json:"items"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal([]byte(text), &orderList); err != nil {
		t.Fatalf("list_orders 输出不是 JSON: %v (%s)", err, text)
	}
	foundOrder := false
	for _, it := range orderList.Items {
		if it.ID == oid && it.OrderNumber == s(order["order_number"]) && it.Status == "pending_payment" {
			foundOrder = true
		}
	}
	if !foundOrder {
		t.Fatalf("list_orders 未包含新订单 %s: %s", oid, text)
	}

	// adjust_inventory 无 confirm → CONFIRMATION_REQUIRED，库存不变。
	isError, text, _ = mcpToolCall(t, adminHdr, "adjust_inventory", map[string]any{"sku_id": sku.ID, "delta_on_hand": 5, "reason": "mcp 盘点"})
	if !isError {
		t.Fatalf("adjust_inventory 无 confirm 应返回 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "CONFIRMATION_REQUIRED" {
		t.Fatalf("adjust_inventory 无 confirm code=%q want CONFIRMATION_REQUIRED", code)
	}
	if oh, rs := invRow(t, sku.ID); oh != onHandBefore || rs != reservedBefore {
		t.Fatalf("未确认的 adjust_inventory 不得修改库存: %d/%d → %d/%d", onHandBefore, reservedBefore, oh, rs)
	}
	// confirm=true → 库存变化且写审计（actor 为当前管理员）。
	isError, text, _ = mcpToolCall(t, adminHdr, "adjust_inventory", map[string]any{
		"sku_id": sku.ID, "delta_on_hand": 5, "reason": "mcp 盘点", "confirm": true, "idempotency_key": "mcp-gw-adjust-0001",
	})
	if isError {
		t.Fatalf("adjust_inventory confirm=true 失败: %s", text)
	}
	var level struct {
		SkuID    string `json:"sku_id"`
		OnHand   int64  `json:"on_hand"`
		Reserved int64  `json:"reserved"`
	}
	if err := json.Unmarshal([]byte(text), &level); err != nil || level.SkuID != sku.ID || level.OnHand != onHandBefore+5 || level.Reserved != reservedBefore {
		t.Fatalf("adjust_inventory 输出不符: %s", text)
	}
	if oh, _ := invRow(t, sku.ID); oh != onHandBefore+5 {
		t.Fatalf("adjust_inventory confirm=true 未修改库存: on_hand=%d want %d", oh, onHandBefore+5)
	}
	if got := auditCount(t, "inventory.adjusted", sku.ID); got < 1 {
		t.Fatalf("adjust_inventory 未写入既有审计日志: %d", got)
	}
	// 审计 actor 为当前管理员（super_admin）。
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'inventory.adjusted' AND resource_id = $2 AND actor_type = 'admin' AND actor_id IS NOT NULL AND request_id IS NOT NULL`, tid(), sku.ID); got < 1 {
		t.Fatalf("inventory.adjusted 审计缺少 admin actor/request_id: %d", got)
	}
}

// UC-ADMIN-008：无有效凭据 → HTTP 401；会员令牌 → 403；GET/DELETE → 405 Allow: POST（不要求鉴权）；
// 非法 JSON/批量数组/未知方法/未知工具的 JSON-RPC 错误码。
func TestAdminMCPAuthAndMethods(t *testing.T) {
	// 未带令牌 → 401 AUTH_UNAUTHENTICATED（既有 HTTP 错误包，不走 JSON-RPC）。
	st, body, _ := mcpRaw(t, http.MethodPost, nil, []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	wantStatus(t, st, 401, nil, "mcp no token")
	var errBody map[string]any
	_ = json.Unmarshal(body, &errBody)
	if s(errBody["code"]) != "AUTH_UNAUTHENTICATED" || errBody["jsonrpc"] != nil {
		t.Fatalf("未认证应返回既有 HTTP 401 错误包: %s", body)
	}
	// 无效令牌 → 401。
	st, body, _ = mcpRaw(t, http.MethodPost, bearer("invalid.token.here"), []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	wantStatus(t, st, 401, nil, "mcp invalid token")
	_ = json.Unmarshal(body, &errBody)
	if s(errBody["code"]) != "AUTH_UNAUTHENTICATED" {
		t.Fatalf("无效令牌应返回 AUTH_UNAUTHENTICATED: %s", body)
	}
	// 会员令牌 → 403 AUTH_FORBIDDEN（管理员身份校验在 JSON-RPC 之前）。
	c := registerCustomer(t, "mcp-cust")
	st, body, _ = mcpRaw(t, http.MethodPost, c.Hdr, []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	wantStatus(t, st, 403, nil, "mcp customer token")
	_ = json.Unmarshal(body, &errBody)
	if s(errBody["code"]) != "AUTH_FORBIDDEN" {
		t.Fatalf("会员令牌应返回 AUTH_FORBIDDEN: %s", body)
	}
	// GET / DELETE → 405 + Allow: POST + JSON 错误体（不要求鉴权）。
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		st, body, hdr := mcpRaw(t, method, nil, nil)
		if st != http.StatusMethodNotAllowed || hdr.Get("Allow") != "POST" {
			t.Fatalf("%s 应返回 405 Allow: POST: status=%d allow=%q", method, st, hdr.Get("Allow"))
		}
		var b map[string]any
		if err := json.Unmarshal(body, &b); err != nil || s(b["code"]) != "VALIDATION_FAILED" {
			t.Fatalf("%s 应返回统一 JSON 错误包: %s", method, body)
		}
	}

	adminHdr := adminAuth(t)
	// 非法 JSON / 空体 → -32700；批量数组 → -32600；未知方法 → -32601；未知工具 → -32602。
	st, body, _ = mcpRaw(t, http.MethodPost, adminHdr, []byte(`{"jsonrpc":`))
	if st != 200 {
		t.Fatalf("非法 JSON 应 HTTP 200: %d", st)
	}
	var env map[string]any
	_ = json.Unmarshal(body, &env)
	if code, _ := mcpRPCError(t, env); code != -32700 {
		t.Fatalf("非法 JSON 应返回 -32700，实际 %d", code)
	}
	_, env = mcpRPC(t, adminHdr, "resources/list", nil)
	if code, _ := mcpRPCError(t, env); code != -32601 {
		t.Fatalf("未知方法应返回 -32601，实际 %d", code)
	}
	_, env = mcpRPC(t, adminHdr, "tools/call", map[string]any{"name": "delete_product", "arguments": map[string]any{}})
	if code, _ := mcpRPCError(t, env); code != -32602 {
		t.Fatalf("未知工具应返回 -32602，实际 %d", code)
	}
	st, body, _ = mcpRaw(t, http.MethodPost, adminHdr, []byte(`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`))
	if st != 200 {
		t.Fatalf("批量数组应 HTTP 200: %d", st)
	}
	env = map[string]any{}
	_ = json.Unmarshal(body, &env)
	if code, _ := mcpRPCError(t, env); code != -32600 {
		t.Fatalf("批量数组应返回 -32600，实际 %d", code)
	}
	// 超大请求体（> 64 KiB）→ -32700。
	big := []byte(`{"jsonrpc":"2.0","id":1,"method":"ping","params":{"x":"` + strings.Repeat("a", 70<<10) + `"}}`)
	st, body, _ = mcpRaw(t, http.MethodPost, adminHdr, big)
	if st != 200 {
		t.Fatalf("超大请求体应 HTTP 200: %d", st)
	}
	env = map[string]any{}
	_ = json.Unmarshal(body, &env)
	if code, _ := mcpRPCError(t, env); code != -32700 {
		t.Fatalf("超大请求体应返回 -32700，实际 %d", code)
	}
}

// UC-ADMIN-008：只读工具（list_orders / get_order / list_products / get_product / list_inventory / list_audit_logs）
// 返回结果与既有管理端 REST 响应字段一致，并校验分页游标与错误码。
func TestAdminMCPReadTools(t *testing.T) {
	adminHdr := adminAuth(t)
	suffix := strings.ReplaceAll(ids.New(), "-", "")[:8]
	handle := "mcp-read-" + suffix
	displayName := "MCPReadTee " + suffix
	p := createProduct(t, adminHdr, handle, displayName, "MCP 只读商品", 2599, 12, "USD")
	sku := p.SKUs[0]
	c := registerCustomer(t, "mcp-read")
	order := placeOrder(t, p, sku.Code, 2, "", &c)
	oid := s(order["id"])

	// list_orders（status 过滤 + 游标 limit=1）。
	isError, text, _ := mcpToolCall(t, adminHdr, "list_orders", map[string]any{"status": "pending_payment", "query": s(order["order_number"]), "limit": 1})
	if isError {
		t.Fatalf("list_orders 失败: %s", text)
	}
	var orderList struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &orderList); err != nil || len(orderList.Items) != 1 {
		t.Fatalf("list_orders 应返回 1 条订单: %s", text)
	}
	if s(orderList.Items[0]["id"]) != oid || s(orderList.Items[0]["email"]) != c.Email {
		t.Fatalf("list_orders 订单字段不符: %v", orderList.Items[0])
	}
	// get_order：字段与 REST 管理端订单一致（含 items/payments/status_history）。
	isError, text, _ = mcpToolCall(t, adminHdr, "get_order", map[string]any{"order_id": oid})
	if isError {
		t.Fatalf("get_order 失败: %s", text)
	}
	var orderOut map[string]any
	if err := json.Unmarshal([]byte(text), &orderOut); err != nil || s(orderOut["id"]) != oid || s(orderOut["order_number"]) != s(order["order_number"]) || len(list(orderOut["items"])) != 1 {
		t.Fatalf("get_order 输出不符: %s", text)
	}
	// 与 REST GET /api/admin/v1/orders/{id} 的关键字段一致。
	st, restOrder := api(t, http.MethodGet, "/api/admin/v1/orders/"+oid, nil, adminHdr)
	wantStatus(t, st, 200, restOrder, "rest admin order")
	for _, k := range []string{"order_number", "status", "payment_status", "fulfillment_status", "refund_status", "currency", "version"} {
		if s(orderOut[k]) != s(restOrder[k]) {
			t.Fatalf("get_order 字段 %s 与 REST 不一致: %v vs %v", k, orderOut[k], restOrder[k])
		}
	}
	// get_order 未知 UUID → NOT_FOUND。
	isError, text, _ = mcpToolCall(t, adminHdr, "get_order", map[string]any{"order_id": ids.New()})
	if !isError {
		t.Fatalf("get_order 未知订单应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "NOT_FOUND" {
		t.Fatalf("get_order 未知订单 code=%q want NOT_FOUND", code)
	}

	// list_products（status + query 过滤；query 按商品多语言名称匹配）。
	isError, text, _ = mcpToolCall(t, adminHdr, "list_products", map[string]any{"status": "published", "query": displayName})
	if isError {
		t.Fatalf("list_products 失败: %s", text)
	}
	var prodList struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &prodList); err != nil || len(prodList.Items) != 1 || s(prodList.Items[0]["id"]) != p.ID || s(prodList.Items[0]["handle"]) != handle {
		t.Fatalf("list_products 应返回新建商品: %s", text)
	}
	// get_product：含 2 个 SKU 且 available=true（库存 12）。
	isError, text, _ = mcpToolCall(t, adminHdr, "get_product", map[string]any{"product_id": p.ID})
	if isError {
		t.Fatalf("get_product 失败: %s", text)
	}
	var prodOut map[string]any
	if err := json.Unmarshal([]byte(text), &prodOut); err != nil || s(prodOut["id"]) != p.ID || s(prodOut["handle"]) != handle || s(prodOut["status"]) != "published" || len(list(prodOut["skus"])) != 2 {
		t.Fatalf("get_product 输出不符: %s", text)
	}
	if s(m(list(prodOut["skus"])[0])["sku_code"]) == "" || m(list(prodOut["skus"])[0])["available"] != true {
		t.Fatalf("get_product SKU 字段不符: %v", list(prodOut["skus"])[0])
	}
	// get_product 未知 UUID → NOT_FOUND。
	isError, text, _ = mcpToolCall(t, adminHdr, "get_product", map[string]any{"product_id": ids.New()})
	if !isError {
		t.Fatalf("get_product 未知商品应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "NOT_FOUND" {
		t.Fatalf("get_product 未知商品 code=%q want NOT_FOUND", code)
	}

	// list_inventory：按游标翻页查找新商品 SKU 的库存行（on_hand=12，订单预占 2，available=10）。
	// （全量集成测试同库已有较多 SKU，按 sku_id 升序排列时新建 SKU 可能在后续页，需翻页直到命中或结束。）
	type invItem struct {
		SkuID     string `json:"sku_id"`
		SkuCode   string `json:"sku_code"`
		OnHand    int64  `json:"on_hand"`
		Reserved  int64  `json:"reserved"`
		Available int64  `json:"available"`
	}
	foundInv := false
	invCursor := ""
	for page := 0; page < 500 && !foundInv; page++ {
		args := map[string]any{"limit": 50}
		if invCursor != "" {
			args["cursor"] = invCursor
		}
		isError, text, _ = mcpToolCall(t, adminHdr, "list_inventory", args)
		if isError {
			t.Fatalf("list_inventory 失败: %s", text)
		}
		var invList struct {
			Items      []invItem `json:"items"`
			NextCursor string    `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(text), &invList); err != nil {
			t.Fatalf("list_inventory 输出不是 JSON: %v (%s)", err, text)
		}
		for _, it := range invList.Items {
			if it.SkuID == sku.ID && it.SkuCode == sku.Code && it.OnHand == 12 && it.Reserved == 2 && it.Available == 10 {
				foundInv = true
			}
		}
		if invList.NextCursor == "" {
			break
		}
		invCursor = invList.NextCursor
	}
	if !foundInv {
		t.Fatalf("list_inventory 未包含 SKU %s 库存行", sku.ID)
	}

	// list_audit_logs：按资源类型/动作过滤（product + catalog.product.published）。
	isError, text, _ = mcpToolCall(t, adminHdr, "list_audit_logs", map[string]any{"resource_type": "product", "action": "catalog.product.published", "limit": 50})
	if isError {
		t.Fatalf("list_audit_logs 失败: %s", text)
	}
	var auditList struct {
		Items []struct {
			ID           string `json:"id"`
			Action       string `json:"action"`
			ResourceType string `json:"resource_type"`
			ResourceID   string `json:"resource_id"`
			ActorType    string `json:"actor_type"`
		} `json:"items"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal([]byte(text), &auditList); err != nil {
		t.Fatalf("list_audit_logs 输出不是 JSON: %v (%s)", err, text)
	}
	foundAudit := false
	for _, it := range auditList.Items {
		if it.ResourceID == p.ID && it.Action == "catalog.product.published" && it.ResourceType == "product" && it.ActorType == "admin" {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatalf("list_audit_logs 未包含商品上架审计: %s", text)
	}
	// 游标分页：limit=1 返回 next_cursor，下一页不重复。
	isError, text, _ = mcpToolCall(t, adminHdr, "list_audit_logs", map[string]any{"resource_type": "product", "action": "catalog.product.published", "limit": 1})
	if isError {
		t.Fatalf("list_audit_logs limit=1 失败: %s", text)
	}
	page1 := struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		NextCursor string `json:"next_cursor"`
	}{}
	if err := json.Unmarshal([]byte(text), &page1); err != nil || len(page1.Items) != 1 || page1.NextCursor == "" {
		t.Fatalf("list_audit_logs 分页第 1 页不符: %s", text)
	}
	isError, text, _ = mcpToolCall(t, adminHdr, "list_audit_logs", map[string]any{"resource_type": "product", "action": "catalog.product.published", "limit": 1, "cursor": page1.NextCursor})
	if isError {
		t.Fatalf("list_audit_logs 第 2 页失败: %s", text)
	}
	var page2 struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &page2); err != nil || len(page2.Items) != 1 || page2.Items[0].ID == page1.Items[0].ID {
		t.Fatalf("list_audit_logs 第 2 页应返回不同记录: %s", text)
	}
	// 非法游标 → VALIDATION_FAILED。
	isError, text, _ = mcpToolCall(t, adminHdr, "list_audit_logs", map[string]any{"cursor": "not-a-cursor"})
	if !isError {
		t.Fatalf("list_audit_logs 非法游标应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "VALIDATION_FAILED" {
		t.Fatalf("list_audit_logs 非法游标 code=%q want VALIDATION_FAILED", code)
	}
}

// UC-ADMIN-008：无权限管理员调用工具 → isError FORBIDDEN、不触达服务层、不产生写操作；写安全审计。
// UC-ADMIN-009：写工具 confirm 缺失/false → CONFIRMATION_REQUIRED 且库存不变；confirm=true 成功并写审计。
func TestAdminMCPForbiddenAndConfirm(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "mcp-perm-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "MCP Perm Tee", "MCP 权限商品", 1899, 10, "USD")
	sku := p.SKUs[0]
	oh0, rs0 := invRow(t, sku.ID)

	// 仅 order:read 权限的管理员：订单只读可用，其余工具 FORBIDDEN。
	limited := loginLimitedAdmin(t, "mcp_order_reader", []string{"order:read"})
	isError, text, _ := mcpToolCall(t, limited, "list_orders", map[string]any{"limit": 1})
	if isError {
		t.Fatalf("order:read 管理员应可调用 list_orders: %s", text)
	}
	denied := []struct {
		tool string
		args map[string]any
	}{
		{"list_inventory", map[string]any{}},
		{"list_products", map[string]any{}},
		{"get_product", map[string]any{"product_id": p.ID}},
		{"list_audit_logs", map[string]any{}},
		{"adjust_inventory", map[string]any{"sku_id": sku.ID, "delta_on_hand": 5, "reason": "越权", "confirm": true}},
		{"unpublish_product", map[string]any{"product_id": p.ID, "confirm": true}},
		{"publish_product", map[string]any{"product_id": p.ID, "confirm": true}},
		{"cancel_order", map[string]any{"order_id": ids.New(), "reason": "越权", "confirm": true}},
		{"ship_order", map[string]any{"order_id": ids.New(), "carrier": "UPS", "tracking_number": "T1", "confirm": true}},
		{"refund_order", map[string]any{"order_id": ids.New(), "amount_minor": 1, "currency": "USD", "reason": "越权", "confirm": true}},
	}
	for _, tc := range denied {
		isError, text, _ := mcpToolCall(t, limited, tc.tool, tc.args)
		if !isError {
			t.Fatalf("无权限调用 %s 应返回 isError: %s", tc.tool, text)
		}
		if code, _ := mcpToolErr(t, text); code != "FORBIDDEN" {
			t.Fatalf("无权限调用 %s code=%q want FORBIDDEN", tc.tool, code)
		}
	}
	// 库存未变；商品仍为 published；写入了 security.access_denied 审计。
	if oh, rs := invRow(t, sku.ID); oh != oh0 || rs != rs0 {
		t.Fatalf("无权限调用不得修改库存: %d/%d → %d/%d", oh0, rs0, oh, rs)
	}
	if got := sqlInt(t, `SELECT count(*) FROM catalog.products WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'published'`, tid(), p.ID); got != 1 {
		t.Fatalf("无权限调用不得修改商品状态")
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'security.access_denied' AND resource_id = 'inventory:write' AND actor_type = 'admin'`, tid()); got < 1 {
		t.Fatalf("无权限调用应写入 security.access_denied 审计: %d", got)
	}

	// super_admin：写工具无 confirm / confirm=false → CONFIRMATION_REQUIRED，库存不变。
	for _, args := range []map[string]any{
		{"sku_id": sku.ID, "delta_on_hand": 5, "reason": "未确认"},
		{"sku_id": sku.ID, "delta_on_hand": 5, "reason": "未确认", "confirm": false},
	} {
		isError, text, _ := mcpToolCall(t, adminHdr, "adjust_inventory", args)
		if !isError {
			t.Fatalf("adjust_inventory 未确认应 isError: %s", text)
		}
		if code, _ := mcpToolErr(t, text); code != "CONFIRMATION_REQUIRED" {
			t.Fatalf("adjust_inventory 未确认 code=%q want CONFIRMATION_REQUIRED", code)
		}
	}
	if oh, rs := invRow(t, sku.ID); oh != oh0 || rs != rs0 {
		t.Fatalf("未确认的 adjust_inventory 不得修改库存: %d/%d → %d/%d", oh0, rs0, oh, rs)
	}
	// confirm=true 但 delta=0 → VALIDATION_FAILED（服务层校验），库存不变。
	isError, text, _ = mcpToolCall(t, adminHdr, "adjust_inventory", map[string]any{"sku_id": sku.ID, "delta_on_hand": 0, "reason": "零", "confirm": true})
	if !isError {
		t.Fatalf("delta=0 应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "VALIDATION_FAILED" {
		t.Fatalf("delta=0 code=%q want VALIDATION_FAILED", code)
	}
	// confirm=true 负向超量 → VALIDATION_FAILED（不可使 on_hand < reserved 或 < 0），库存不变。
	isError, text, _ = mcpToolCall(t, adminHdr, "adjust_inventory", map[string]any{"sku_id": sku.ID, "delta_on_hand": -1000, "reason": "超扣", "confirm": true})
	if !isError {
		t.Fatalf("负向超量应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "VALIDATION_FAILED" {
		t.Fatalf("负向超量 code=%q want VALIDATION_FAILED", code)
	}
	if oh, rs := invRow(t, sku.ID); oh != oh0 || rs != rs0 {
		t.Fatalf("失败的 adjust_inventory 不得修改库存: %d/%d → %d/%d", oh0, rs0, oh, rs)
	}
	// 未知 SKU → NOT_FOUND。
	isError, text, _ = mcpToolCall(t, adminHdr, "adjust_inventory", map[string]any{"sku_id": ids.New(), "delta_on_hand": 1, "reason": "x", "confirm": true})
	if !isError {
		t.Fatalf("未知 SKU 应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "NOT_FOUND" {
		t.Fatalf("未知 SKU code=%q want NOT_FOUND", code)
	}
}

// UC-ADMIN-009：adjust_inventory 幂等键语义——同键同请求回放首次结果不重复扣减；同键不同参数 → CONFLICT_IDEMPOTENCY；
// 未提供 idempotency_key 时每次调用生成新幂等键（不跨调用去重）；idempotency_key 长度非法 → -32602。
func TestAdminMCPAdjustInventoryIdempotency(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "mcp-idem-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "MCP Idem Tee", "MCP 幂等商品", 1399, 10, "USD")
	sku := p.SKUs[0]
	oh0, _ := invRow(t, sku.ID)

	key := "mcp-adjust-idem-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	args := map[string]any{"sku_id": sku.ID, "delta_on_hand": -3, "reason": "盘点扣减", "confirm": true, "idempotency_key": key}
	isError, text1, _ := mcpToolCall(t, adminHdr, "adjust_inventory", args)
	if isError {
		t.Fatalf("adjust_inventory 首次失败: %s", text1)
	}
	if oh, _ := invRow(t, sku.ID); oh != oh0-3 {
		t.Fatalf("首次 adjust_inventory 应扣减 3: %d → %d", oh0, oh)
	}
	auditsAfterFirst := auditCount(t, "inventory.adjusted", sku.ID)

	// 同键同参数重放：返回首次结果文本，不重复扣减、不新增审计。
	isError, text2, _ := mcpToolCall(t, adminHdr, "adjust_inventory", args)
	if isError {
		t.Fatalf("adjust_inventory 重放失败: %s", text2)
	}
	if text2 != text1 {
		t.Fatalf("同键同请求应回放首次结果:\n%s\n%s", text1, text2)
	}
	if oh, _ := invRow(t, sku.ID); oh != oh0-3 {
		t.Fatalf("重放不得重复扣减: on_hand=%d want %d", oh, oh0-3)
	}
	if got := auditCount(t, "inventory.adjusted", sku.ID); got != auditsAfterFirst {
		t.Fatalf("重放不得新增审计: %d → %d", auditsAfterFirst, got)
	}

	// 同键不同参数 → CONFLICT_IDEMPOTENCY，库存不变。
	isError, text, _ := mcpToolCall(t, adminHdr, "adjust_inventory", map[string]any{
		"sku_id": sku.ID, "delta_on_hand": -4, "reason": "盘点扣减", "confirm": true, "idempotency_key": key,
	})
	if !isError {
		t.Fatalf("同键不同参数应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "CONFLICT_IDEMPOTENCY" {
		t.Fatalf("同键不同参数 code=%q want CONFLICT_IDEMPOTENCY", code)
	}
	if oh, _ := invRow(t, sku.ID); oh != oh0-3 {
		t.Fatalf("同键不同参数不得修改库存: on_hand=%d want %d", oh, oh0-3)
	}

	// idempotency_key 过短 → JSON-RPC -32602（参数非法），不触达服务层。
	_, env := mcpRPC(t, adminHdr, "tools/call", map[string]any{"name": "adjust_inventory", "arguments": map[string]any{
		"sku_id": sku.ID, "delta_on_hand": 1, "reason": "x", "confirm": true, "idempotency_key": "short",
	}})
	if code, _ := mcpRPCError(t, env); code != -32602 {
		t.Fatalf("idempotency_key 过短应返回 -32602，实际 %d", code)
	}
	if oh, _ := invRow(t, sku.ID); oh != oh0-3 {
		t.Fatalf("参数非法不得修改库存: on_hand=%d want %d", oh, oh0-3)
	}

	// 未提供 idempotency_key：每次调用生成新幂等键（不跨调用去重）——两次相同调用各扣减一次。
	for i := 0; i < 2; i++ {
		isError, text, _ := mcpToolCall(t, adminHdr, "adjust_inventory", map[string]any{"sku_id": sku.ID, "delta_on_hand": -1, "reason": "无键扣减", "confirm": true})
		if isError {
			t.Fatalf("未提供 idempotency_key 第 %d 次失败: %s", i+1, text)
		}
	}
	if oh, _ := invRow(t, sku.ID); oh != oh0-5 {
		t.Fatalf("未提供 idempotency_key 每次应独立执行: on_hand=%d want %d", oh, oh0-5)
	}
}

// UC-ADMIN-009：publish_product / unpublish_product 写工具（confirm 守卫、状态变更与既有审计）。
func TestAdminMCPProductPublishUnpublish(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "mcp-pub-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "MCP Pub Tee", "MCP 上下架商品", 1499, 5, "USD")

	// 无 confirm → CONFIRMATION_REQUIRED，状态不变。
	isError, text, _ := mcpToolCall(t, adminHdr, "unpublish_product", map[string]any{"product_id": p.ID})
	if !isError {
		t.Fatalf("unpublish_product 无 confirm 应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "CONFIRMATION_REQUIRED" {
		t.Fatalf("unpublish_product 无 confirm code=%q want CONFIRMATION_REQUIRED", code)
	}
	if got := sqlInt(t, `SELECT count(*) FROM catalog.products WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'published'`, tid(), p.ID); got != 1 {
		t.Fatalf("未确认的 unpublish_product 不得修改状态")
	}
	// confirm=true → 下架成功 + 审计 catalog.product.unpublished。
	isError, text, _ = mcpToolCall(t, adminHdr, "unpublish_product", map[string]any{"product_id": p.ID, "confirm": true})
	if isError {
		t.Fatalf("unpublish_product confirm=true 失败: %s", text)
	}
	var prod map[string]any
	if err := json.Unmarshal([]byte(text), &prod); err != nil || s(prod["id"]) != p.ID || s(prod["status"]) != "unpublished" {
		t.Fatalf("unpublish_product 输出不符: %s", text)
	}
	if got := auditCount(t, "catalog.product.unpublished", p.ID); got < 1 {
		t.Fatalf("unpublish_product 未写入审计: %d", got)
	}
	// 公开目录不再可读已下架商品（既有服务层语义原样生效）。
	st, pub := api(t, http.MethodGet, "/api/v1/catalog/products/"+p.ID, nil, nil)
	if st == 200 {
		t.Fatalf("下架商品不应在公开目录可读: %v", pub)
	}
	// confirm=true → 上架成功 + 审计 catalog.product.published。
	isError, text, _ = mcpToolCall(t, adminHdr, "publish_product", map[string]any{"product_id": p.ID, "confirm": true})
	if isError {
		t.Fatalf("publish_product confirm=true 失败: %s", text)
	}
	prod = map[string]any{}
	if err := json.Unmarshal([]byte(text), &prod); err != nil || s(prod["status"]) != "published" {
		t.Fatalf("publish_product 输出不符: %s", text)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'catalog.product.published' AND resource_id = $2 AND actor_type = 'admin' AND actor_id IS NOT NULL`, tid(), p.ID); got < 2 {
		t.Fatalf("publish_product 审计缺失（创建上架 + MCP 重新上架应至少 2 条）: %d", got)
	}
	// 未知商品 → NOT_FOUND。
	isError, text, _ = mcpToolCall(t, adminHdr, "publish_product", map[string]any{"product_id": ids.New(), "confirm": true})
	if !isError {
		t.Fatalf("publish_product 未知商品应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "NOT_FOUND" {
		t.Fatalf("publish_product 未知商品 code=%q want NOT_FOUND", code)
	}
}

// UC-ADMIN-009：订单写工具 cancel_order / ship_order / refund_order（confirm 守卫、状态变更、既有审计与幂等）。
func TestAdminMCPOrderWrites(t *testing.T) {
	adminHdr := adminAuth(t)
	handle := "mcp-ord-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	p := createProduct(t, adminHdr, handle, "MCP Order Tee", "MCP 订单商品", 2199, 10, "USD")
	sku := p.SKUs[0]

	// ---------- cancel_order（待支付订单） ----------
	c1 := registerCustomer(t, "mcp-cancel")
	order1 := placeOrder(t, p, sku.Code, 2, "", &c1)
	oid1 := s(order1["id"])
	_, reservedAfterOrder := invRow(t, sku.ID)
	// 无 confirm → CONFIRMATION_REQUIRED，订单仍待支付、预占未释放。
	isError, text, _ := mcpToolCall(t, adminHdr, "cancel_order", map[string]any{"order_id": oid1, "reason": "买家取消"})
	if !isError {
		t.Fatalf("cancel_order 无 confirm 应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "CONFIRMATION_REQUIRED" {
		t.Fatalf("cancel_order 无 confirm code=%q want CONFIRMATION_REQUIRED", code)
	}
	if got := sqlInt(t, `SELECT count(*) FROM orders.orders WHERE tenant_id = $1::uuid AND id = $2::uuid AND status = 'pending_payment'`, tid(), oid1); got != 1 {
		t.Fatalf("未确认的 cancel_order 不得修改订单状态")
	}
	if _, rs := invRow(t, sku.ID); rs != reservedAfterOrder {
		t.Fatalf("未确认的 cancel_order 不得释放预占: %d → %d", reservedAfterOrder, rs)
	}
	// confirm=true → 取消成功、释放预占、写审计（actor 为管理员）。
	isError, text, _ = mcpToolCall(t, adminHdr, "cancel_order", map[string]any{"order_id": oid1, "reason": "买家取消", "confirm": true})
	if isError {
		t.Fatalf("cancel_order confirm=true 失败: %s", text)
	}
	var cancelled map[string]any
	if err := json.Unmarshal([]byte(text), &cancelled); err != nil || s(cancelled["status"]) != "cancelled" {
		t.Fatalf("cancel_order 输出不符: %s", text)
	}
	if _, rs := invRow(t, sku.ID); rs != reservedAfterOrder-2 {
		t.Fatalf("cancel_order 应释放预占 2: %d → %d", reservedAfterOrder, rs)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'order.cancelled' AND resource_id = $2 AND actor_type = 'admin' AND actor_id IS NOT NULL`, tid(), oid1); got != 1 {
		t.Fatalf("cancel_order 审计缺失: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM orders.status_history WHERE tenant_id = $1::uuid AND order_id = $2::uuid AND to_value = 'cancelled' AND changed_by LIKE 'admin:%'`, tid(), oid1); got != 1 {
		t.Fatalf("cancel_order 状态历史应为 admin actor: %d", got)
	}
	// 再次取消（已取消）→ CONFLICT_STATE。
	isError, text, _ = mcpToolCall(t, adminHdr, "cancel_order", map[string]any{"order_id": oid1, "reason": "重复", "confirm": true})
	if !isError {
		t.Fatalf("已取消订单再次 cancel_order 应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "CONFLICT_STATE" {
		t.Fatalf("重复取消 code=%q want CONFLICT_STATE", code)
	}

	// ---------- ship_order + refund_order（已支付订单） ----------
	c2 := registerCustomer(t, "mcp-ship")
	order2 := placeOrder(t, p, sku.Code, 1, "", &c2)
	oid2 := s(order2["id"])
	payOrder(t, c2.Hdr, order2)
	// 无 confirm → CONFIRMATION_REQUIRED，未发货。
	isError, text, _ = mcpToolCall(t, adminHdr, "ship_order", map[string]any{"order_id": oid2, "carrier": "UPS", "tracking_number": "1Z-MCP-0001"})
	if !isError {
		t.Fatalf("ship_order 无 confirm 应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "CONFIRMATION_REQUIRED" {
		t.Fatalf("ship_order 无 confirm code=%q want CONFIRMATION_REQUIRED", code)
	}
	if got := sqlInt(t, `SELECT count(*) FROM orders.shipments WHERE tenant_id = $1::uuid AND order_id = $2::uuid`, tid(), oid2); got != 0 {
		t.Fatalf("未确认的 ship_order 不得创建发货单: %d", got)
	}
	// confirm=true → 整单发货（省略 order_item_ids），订单 fulfilled。
	isError, text, _ = mcpToolCall(t, adminHdr, "ship_order", map[string]any{"order_id": oid2, "carrier": "UPS", "tracking_number": "1Z-MCP-0001", "confirm": true})
	if isError {
		t.Fatalf("ship_order confirm=true 失败: %s", text)
	}
	var shipped map[string]any
	if err := json.Unmarshal([]byte(text), &shipped); err != nil || s(shipped["status"]) != "fulfilled" || s(shipped["fulfillment_status"]) != "fulfilled" {
		t.Fatalf("ship_order 输出不符: %s", text)
	}
	if len(list(shipped["shipments"])) != 1 || s(m(list(shipped["shipments"])[0])["tracking_number"]) != "1Z-MCP-0001" {
		t.Fatalf("ship_order 发货单缺失: %s", text)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'order.shipment.created' AND resource_id = $2 AND actor_type = 'admin' AND actor_id IS NOT NULL`, tid(), oid2); got != 1 {
		t.Fatalf("ship_order 审计缺失: %d", got)
	}

	// refund_order：无 confirm → CONFIRMATION_REQUIRED，不产生退款单。
	amount := n(m(order2["grand_total"])["amount_minor"])
	refundArgs := map[string]any{"order_id": oid2, "amount_minor": amount, "currency": "USD", "reason": "customer_return", "confirm": true}
	noConfirm := map[string]any{"order_id": oid2, "amount_minor": amount, "currency": "USD", "reason": "customer_return"}
	isError, text, _ = mcpToolCall(t, adminHdr, "refund_order", noConfirm)
	if !isError {
		t.Fatalf("refund_order 无 confirm 应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "CONFIRMATION_REQUIRED" {
		t.Fatalf("refund_order 无 confirm code=%q want CONFIRMATION_REQUIRED", code)
	}
	if got := sqlInt(t, `SELECT count(*) FROM payment.refunds WHERE tenant_id = $1::uuid AND order_id = $2::uuid`, tid(), oid2); got != 0 {
		t.Fatalf("未确认的 refund_order 不得创建退款单: %d", got)
	}
	// confirm=true → 全额退款成功，写审计 refund.succeeded（actor 为管理员），幂等键透传到底层退款单。
	refundKey := "mcp-refund-key-" + strings.ReplaceAll(ids.New(), "-", "")[:8]
	refundArgs["idempotency_key"] = refundKey
	isError, text, _ = mcpToolCall(t, adminHdr, "refund_order", refundArgs)
	if isError {
		t.Fatalf("refund_order confirm=true 失败: %s", text)
	}
	var refund map[string]any
	if err := json.Unmarshal([]byte(text), &refund); err != nil || s(refund["status"]) != "succeeded" || n(m(refund["amount"])["amount_minor"]) != amount {
		t.Fatalf("refund_order 输出不符: %s", text)
	}
	refundID := s(refund["id"])
	if got := sqlInt(t, `SELECT count(*) FROM payment.refunds WHERE tenant_id = $1::uuid AND order_id = $2::uuid AND idempotency_key = $3`, tid(), oid2, refundKey); got != 1 {
		t.Fatalf("refund_order 幂等键未透传到底层退款单: %d", got)
	}
	if got := sqlInt(t, `SELECT count(*) FROM platform.audit_logs WHERE tenant_id = $1::uuid AND action = 'refund.succeeded' AND resource_id = $2 AND actor_type = 'admin' AND actor_id IS NOT NULL`, tid(), refundID); got != 1 {
		t.Fatalf("refund_order 审计缺失: %d", got)
	}
	// 同键同参数重放：返回同一退款单，不重复退款。
	isError, text2, _ := mcpToolCall(t, adminHdr, "refund_order", refundArgs)
	if isError {
		t.Fatalf("refund_order 重放失败: %s", text2)
	}
	if text2 != text {
		t.Fatalf("refund_order 同键同请求应回放首次结果:\n%s\n%s", text, text2)
	}
	if got := sqlInt(t, `SELECT count(*) FROM payment.refunds WHERE tenant_id = $1::uuid AND order_id = $2::uuid`, tid(), oid2); got != 1 {
		t.Fatalf("refund_order 重放不得重复创建退款单: %d", got)
	}
	// 同键不同参数 → CONFLICT_IDEMPOTENCY。
	diffArgs := map[string]any{"order_id": oid2, "amount_minor": amount - 1, "currency": "USD", "reason": "customer_return", "confirm": true, "idempotency_key": refundKey}
	isError, text, _ = mcpToolCall(t, adminHdr, "refund_order", diffArgs)
	if !isError {
		t.Fatalf("refund_order 同键不同参数应 isError: %s", text)
	}
	if code, _ := mcpToolErr(t, text); code != "CONFLICT_IDEMPOTENCY" {
		t.Fatalf("refund_order 同键不同参数 code=%q want CONFLICT_IDEMPOTENCY", code)
	}
	if got := sqlInt(t, `SELECT count(*) FROM payment.refunds WHERE tenant_id = $1::uuid AND order_id = $2::uuid`, tid(), oid2); got != 1 {
		t.Fatalf("refund_order 冲突不得创建退款单: %d", got)
	}
}
