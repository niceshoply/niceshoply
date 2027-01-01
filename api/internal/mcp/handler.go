// Package mcp 实现 NiceShoply 主商城管理后台 MCP 网关（RFC-2027-012 §4.2.2，契约
// ../niceshoply-shared/contracts/mcp/niceshoply-admin-mcp-v1.yaml）。
//
// 无状态 Streamable HTTP（JSON-RPC 2.0，请求/响应均为 application/json）：
//   - POST /api/admin/v1/mcp：经既有管理端 RequireAdmin("") 鉴权（仅要求管理员登录；权限按工具逐个校验）；
//   - GET/DELETE /api/admin/v1/mcp → HTTP 405 且 Allow: POST（不要求鉴权，在鉴权中间件之外注册）；
//   - 不签发 Mcp-Session-Id；请求体上限 64 KiB；notifications/*（无 id）返回 HTTP 202 空体；
//   - 方法：initialize、notifications/*、ping、tools/list、tools/call；
//   - 批量数组 → -32600；解析失败/空体/超 64 KiB → -32700；未知方法 → -32601；
//     未知工具/参数非法（严格解码：拒绝未知字段、缺必填、类型/枚举/范围错）→ -32602；内部错误 → -32603；
//   - 协议版本：2025-03-26 / 2025-06-18 / 2025-11-25；initialize 回显受支持的请求版本，否则返回 2025-11-25；
//   - 工具：12 个（6 只读 + 6 写）；每个工具声明所需权限点并逐工具校验（无权限 → isError=true, code=FORBIDDEN，
//     不触达服务层，并写入 security.access_denied 审计）；
//   - 工具结果：result = {content:[{type:"text",text:"<JSON>"}], isError?}；业务错误 isError=true 且
//     text = {"error":{"code":"...","message":"..."}}（复用既有 API 错误码并映射到契约工具错误码集合）；
//   - 写工具（readOnlyHint=false）强制 confirm=true：缺失/false → 不触达服务层，直接 CONFIRMATION_REQUIRED；
//   - 写工具幂等复用 platform.idempotency_keys（httpx.RunIdempotent / idem）：可选 idempotency_key（16..255 字符），
//     未提供时每次调用生成新的 UUIDv7 幂等键（不跨调用去重）；同键同请求回放首次结果，同键不同请求返回
//     CONFLICT_IDEMPOTENCY；业务写与幂等记录同事务提交；
//   - 鉴权由路由层的既有 RequireAdmin("") 中间件在进入本处理器之前完成（缺失/无效凭据 → HTTP 401/403 错误包，
//     不走 JSON-RPC）。
//
// 模块边界：本包只导入各模块的 app 包与 platform/*、gen/*（不导入任何模块的 http/domain 包）；工具输出直接使用
// 生成契约模型 gen/contracts/adminapi（与既有管理端 REST 响应 JSON 逐字段一致），转换函数在 convert.go 中自行实现。
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	catalogapp "niceshoply/api/internal/catalog/app"
	adm "niceshoply/api/internal/gen/contracts/adminapi"
	inventoryapp "niceshoply/api/internal/inventory/app"
	ordersapp "niceshoply/api/internal/orders/app"
	paymentapp "niceshoply/api/internal/payment/app"
	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/audit"
	"niceshoply/api/internal/platform/authctx"
	"niceshoply/api/internal/platform/db"
	"niceshoply/api/internal/platform/httpx"
	"niceshoply/api/internal/platform/tenant"
)

// 协议与信封常量。
const (
	// JSONRPCVersion JSON-RPC 2.0 固定版本串。
	JSONRPCVersion = "2.0"
	// ProtocolVersion20250326 / ProtocolVersion20250618 / ProtocolVersion20251125 支持的 MCP 协议版本。
	ProtocolVersion20250326 = "2025-03-26"
	ProtocolVersion20250618 = "2025-06-18"
	ProtocolVersion20251125 = "2025-11-25"
	// DefaultProtocolVersion 请求版本缺失或不受支持时返回的服务端最新支持版本。
	DefaultProtocolVersion = ProtocolVersion20251125
	// MaxRequestBodyBytes MCP 请求体上限（64 KiB）；空体、解析失败或超限均返回 -32700。
	MaxRequestBodyBytes = 64 << 10
	// ServerName serverInfo.name（与契约 server.name 一致）。
	ServerName = "niceshoply-admin"
	// ServerVersion serverInfo.version（与仓库 VERSION 文件一致）。
	ServerVersion = "0.1.0"
	// AllowHeaderValue 405 响应的 Allow 头值。
	AllowHeaderValue = http.MethodPost
	// Endpoint 管理后台 MCP 端点路径（契约 server.endpoint）。
	Endpoint = "/api/admin/v1/mcp"
)

// JSON-RPC 2.0 标准错误码。
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

// 工具级业务错误码（契约 errors.tool）。
const (
	// CodeConfirmationRequired 写工具未携带 confirm=true 时的业务错误码（isError=true）。
	CodeConfirmationRequired = "CONFIRMATION_REQUIRED"
	// CodeForbidden 管理员缺少工具声明的权限点时的业务错误码（isError=true）。
	CodeForbidden = "FORBIDDEN"
)

// supportedProtocolVersions 为 initialize 支持的协议版本集合。
var supportedProtocolVersions = map[string]struct{}{
	ProtocolVersion20250326: {},
	ProtocolVersion20250618: {},
	ProtocolVersion20251125: {},
}

// OrderService 为订单类 MCP 工具依赖的订单应用服务子集（由 *ordersapp.Service 实现）。
// 工具与既有管理端 HTTP 处理器走同一服务层路径，不复制业务逻辑。
type OrderService interface {
	ListAdmin(ctx context.Context, status, query string, limit int, cursor string) ([]ordersapp.Order, string, error)
	GetAdminOrder(ctx context.Context, orderID string) (*ordersapp.Order, error)
	CancelOrder(ctx context.Context, in ordersapp.CancelInput) (*ordersapp.Order, error)
	Ship(ctx context.Context, in ordersapp.ShipInput) (*ordersapp.Order, error)
}

// PaymentService 为退款类 MCP 工具依赖的支付应用服务子集（由 *paymentapp.Service 实现）。
type PaymentService interface {
	CreateRefund(ctx context.Context, in paymentapp.CreateRefundInput) (*paymentapp.Refund, error)
}

// CatalogService 为商品类 MCP 工具依赖的商品目录应用服务子集（由 *catalogapp.Service 实现）。
// catalogapp.Product / catalogapp.SKU 为 catalog/app 暴露的类型别名（避免跨模块导入 catalog/domain）。
type CatalogService interface {
	ListProductsAdmin(ctx context.Context, status, query string, limit int, cursor string) ([]catalogapp.Product, string, error)
	GetProductAdmin(ctx context.Context, id string) (*catalogapp.Product, error)
	PublishProduct(ctx context.Context, id string) (*catalogapp.Product, error)
	UnpublishProduct(ctx context.Context, id string) (*catalogapp.Product, error)
	SKUAvailability(ctx context.Context, skus []catalogapp.SKU) (map[string]int64, error)
}

// InventoryService 为库存类 MCP 工具依赖的库存应用服务子集（由 *inventoryapp.Service 实现）。
type InventoryService interface {
	List(ctx context.Context, limit int, afterSkuID string) ([]inventoryapp.LevelRow, string, error)
	Adjust(ctx context.Context, skuID string, in inventoryapp.AdjustInput) (int64, int64, error)
	GetLevelRow(ctx context.Context, skuID string) (*inventoryapp.LevelRow, error)
}

// ToolAnnotations 对应 MCP 工具注解（契约要求 title + 4 个布尔提示）。
type ToolAnnotations struct {
	Title           string `json:"title"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	IdempotentHint  bool   `json:"idempotentHint"`
	OpenWorldHint   bool   `json:"openWorldHint"`
}

// Tool 对应 MCP tools/list 返回的工具定义（与契约 YAML 逐字段一致）。
type Tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Annotations ToolAnnotations `json:"annotations"`
	InputSchema map[string]any  `json:"inputSchema"`
}

// toolDef 为内部工具定义：公开 Tool + 权限点 + 写工具标记 + 调用实现。
type toolDef struct {
	Tool
	// permission 为调用本工具所需的管理员权限点（super_admin 拥有全部权限）。
	permission string
	// write 为 true 表示写工具（readOnlyHint=false），强制 confirm: true。
	write bool
	call  func(h *Handler, ctx context.Context, p authctx.Principal, obj *argObject) (json.RawMessage, error)
}

// idemRunner 为写工具幂等事务执行器（默认复用 httpx.RunIdempotent；单元测试可替换以隔离数据库）。
type idemRunner func(ctx context.Context, d *db.DB, scope, key, fingerprint string, fn func(ctx context.Context) (int, any, error)) (json.RawMessage, error)

// auditLogLister 查询后台审计日志（默认直接查询 platform.audit_logs；单元测试可替换）。
type auditLogLister func(ctx context.Context, d *db.DB, q auditLogQuery) (*adm.AuditLogList, error)

// Handler 是管理后台 MCP 端点的 HTTP 处理器（由路由层的 RequireAdmin("") 中间件包裹）。
type Handler struct {
	logger    *slog.Logger
	orders    OrderService
	payment   PaymentService
	catalog   CatalogService
	inventory InventoryService
	db        *db.DB

	tools []*toolDef
	index map[string]*toolDef

	runIdem   idemRunner
	listAudit auditLogLister
}

// New 创建管理后台 MCP 处理器（12 个工具：6 只读 + 6 写）。
// 服务参数均为各模块 app 服务子集接口（由组合根 server 注入具体服务；单测可注入 fake 替身）。
func New(orders OrderService, payment PaymentService, catalog CatalogService, inventory InventoryService, d *db.DB, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	h := &Handler{
		logger:    logger,
		orders:    orders,
		payment:   payment,
		catalog:   catalog,
		inventory: inventory,
		db:        d,
		runIdem:   runIdempotent,
		listAudit: queryAuditLogs,
	}
	h.tools = adminTools()
	h.index = indexTools(h.tools)
	return h
}

// RegisterRoutes 注册管理后台 MCP 路由：
//   - GET/DELETE /api/admin/v1/mcp：在鉴权中间件之外注册，统一返回 405 + Allow: POST（无状态，无服务端推送/会话）；
//   - POST /api/admin/v1/mcp：经 requireAdmin("")（仅要求管理员登录，缺失/无效凭据返回既有 401/403 错误包）。
func (h *Handler) RegisterRoutes(r chi.Router, requireAdmin func(perm string) func(http.Handler) http.Handler) {
	r.Get(Endpoint, h.methodNotAllowed)
	r.Delete(Endpoint, h.methodNotAllowed)
	r.With(requireAdmin("")).Post(Endpoint, h.ServeHTTP)
}

func indexTools(defs []*toolDef) map[string]*toolDef {
	idx := make(map[string]*toolDef, len(defs))
	for _, d := range defs {
		idx[d.Name] = d
	}
	return idx
}

// Tools 返回本端点暴露的工具定义（按契约顺序；供测试与文档核对）。
func (h *Handler) Tools() []Tool {
	out := make([]Tool, 0, len(h.tools))
	for _, d := range h.tools {
		out = append(out, d.Tool)
	}
	return out
}

// rpcRequest 为 JSON-RPC 2.0 请求信封；ID 缺失表示通知（HTTP 202 空体）。
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// rpcError 为 JSON-RPC 2.0 错误对象。
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// rpcResponse 为 JSON-RPC 2.0 响应信封。
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

func okResponse(id json.RawMessage, result any) rpcResponse {
	return rpcResponse{JSONRPC: JSONRPCVersion, ID: id, Result: result}
}

func errResponse(id json.RawMessage, code int, message string) rpcResponse {
	if len(bytes.TrimSpace(id)) == 0 {
		id = json.RawMessage("null")
	}
	return rpcResponse{JSONRPC: JSONRPCVersion, ID: id, Error: &rpcError{Code: code, Message: message}}
}

// writeRPC 以 HTTP 200 + application/json 写出 JSON-RPC 响应（错误也走 HTTP 200 的 JSON-RPC error）。
func writeRPC(w http.ResponseWriter, resp rpcResponse) {
	body, err := marshalJSON(resp)
	if err != nil {
		body = []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32603,"message":"内部错误"}}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// methodNotAllowed 输出 HTTP 405 + Allow: POST 的统一错误包（GET/DELETE 端点与处理器兜底共用）。
func (h *Handler) methodNotAllowed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Allow", AllowHeaderValue)
	e := apperr.New(apperr.CodeValidationFailed, "method not allowed")
	e.Status = http.StatusMethodNotAllowed
	httpx.WriteError(w, r, e)
}

// marshalJSON 序列化 JSON（不转义 HTML 字符，去除末尾换行，与 httpx.WriteJSON 保持一致）。
func marshalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// ServeHTTP 处理 MCP 端点请求：仅 POST；其余方法一律 405 + Allow: POST。
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.methodNotAllowed(w, r)
		return
	}
	// 兜底：工具实现内出现 panic 时返回 JSON-RPC 内部错误（-32603），不泄露内部细节。
	defer func() {
		if rec := recover(); rec != nil {
			h.logger.Error("mcp handler panic recovered", "panic", rec, "request_id", httpx.RequestIDFrom(r.Context()))
			writeRPC(w, errResponse(nil, CodeInternalError, "内部错误"))
		}
	}()

	var raw []byte
	if r.Body != nil {
		limited := http.MaxBytesReader(w, r.Body, MaxRequestBodyBytes)
		data, err := io.ReadAll(limited)
		if err != nil {
			// 超 64 KiB 上限或读取失败 → -32700 Parse error。
			writeRPC(w, errResponse(nil, CodeParseError, "请求体无法解析（为空或超过 64 KiB 上限）"))
			return
		}
		raw = data
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		writeRPC(w, errResponse(nil, CodeParseError, "请求体为空"))
		return
	}
	if !json.Valid(trimmed) {
		writeRPC(w, errResponse(nil, CodeParseError, "JSON 解析失败"))
		return
	}
	if trimmed[0] == '[' {
		// 不支持 JSON-RPC 批量请求。
		writeRPC(w, errResponse(nil, CodeInvalidRequest, "不支持批量请求"))
		return
	}
	if trimmed[0] != '{' {
		writeRPC(w, errResponse(nil, CodeInvalidRequest, "非法 JSON-RPC 2.0 请求"))
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		writeRPC(w, errResponse(nil, CodeInvalidRequest, "非法 JSON-RPC 2.0 请求"))
		return
	}
	if req.JSONRPC != JSONRPCVersion || req.Method == "" {
		writeRPC(w, errResponse(req.ID, CodeInvalidRequest, "非法 JSON-RPC 2.0 请求"))
		return
	}
	// 通知（无 id）：无需响应，返回 HTTP 202 空体。
	if len(bytes.TrimSpace(req.ID)) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !validRPCID(req.ID) {
		writeRPC(w, errResponse(nil, CodeInvalidRequest, "非法 JSON-RPC 2.0 请求 id"))
		return
	}
	writeRPC(w, h.dispatch(r, req))
}

// validRPCID 校验 JSON-RPC 请求 id 只能为字符串、数字或 null。
func validRPCID(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 {
		return false
	}
	switch t[0] {
	case '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return true
	case 'n':
		return bytes.Equal(t, []byte("null"))
	default:
		return false
	}
}

func (h *Handler) dispatch(r *http.Request, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return h.handleInitialize(req)
	case "ping":
		return okResponse(req.ID, map[string]any{})
	case "tools/list":
		return okResponse(req.ID, map[string]any{"tools": h.Tools()})
	case "tools/call":
		return h.handleToolsCall(r, req)
	default:
		if strings.HasPrefix(req.Method, "notifications/") {
			return okResponse(req.ID, map[string]any{})
		}
		return errResponse(req.ID, CodeMethodNotFound, "未知方法: "+req.Method)
	}
}

// handleInitialize 协商协议版本：回显受支持的请求版本，否则返回 2025-11-25。
func (h *Handler) handleInitialize(req rpcRequest) rpcResponse {
	version := DefaultProtocolVersion
	params := bytes.TrimSpace(req.Params)
	if len(params) > 0 && !bytes.Equal(params, []byte("null")) {
		if params[0] != '{' {
			return errResponse(req.ID, CodeInvalidParams, "initialize 参数非法：params 必须是对象")
		}
		var p struct {
			ProtocolVersion json.RawMessage `json:"protocolVersion"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return errResponse(req.ID, CodeInvalidParams, "initialize 参数非法")
		}
		pvRaw := bytes.TrimSpace(p.ProtocolVersion)
		if len(pvRaw) > 0 && !bytes.Equal(pvRaw, []byte("null")) {
			var pv string
			if err := json.Unmarshal(pvRaw, &pv); err != nil {
				return errResponse(req.ID, CodeInvalidParams, "initialize 参数非法：protocolVersion 必须是字符串")
			}
			if _, ok := supportedProtocolVersions[pv]; ok {
				version = pv
			}
		}
	}
	return okResponse(req.ID, map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
		"serverInfo":      map[string]any{"name": ServerName, "version": ServerVersion},
		"instructions":    ServerInstructions,
	})
}

// ServerInstructions initialize.instructions：中文使用说明（只读/写工具、权限、confirm 与幂等约定）。
const ServerInstructions = "NiceShoply 管理后台 MCP 网关：面向商家侧 AI 运营助手，复用管理员 access token 与既有权限点/审计/幂等。" +
	"只读工具：list_orders、get_order（order:read）、list_inventory（inventory:write）、list_products、get_product（catalog:product.write）、list_audit_logs（audit:read）；" +
	"写工具：adjust_inventory（inventory:write）、publish_product、unpublish_product（catalog:product.write）、cancel_order、ship_order（order:write）、refund_order（order:refund）。" +
	"所有写工具必须显式传入 confirm=true 才会执行，未确认时返回 CONFIRMATION_REQUIRED 且不修改任何数据；" +
	"写工具可选 idempotency_key（16..255 字符）用于重放首次结果，同键不同请求返回 CONFLICT_IDEMPOTENCY；每个工具按声明的权限点校验，无权限返回 FORBIDDEN。" +
	"工具输出为 JSON 文本，字段与既有管理端 REST 响应一致。"

// toolsCallParams 为 tools/call 的 params（允许 MCP 标准 _meta 字段，其余未知字段拒绝）。
type toolsCallParams struct {
	Name      *string         `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Meta      json.RawMessage `json:"_meta"`
}

// handleToolsCall 处理 tools/call：未知工具/参数非法 → -32602；业务错误 → isError 工具结果。
func (h *Handler) handleToolsCall(r *http.Request, req rpcRequest) rpcResponse {
	paramsRaw := bytes.TrimSpace(req.Params)
	if len(paramsRaw) == 0 || bytes.Equal(paramsRaw, []byte("null")) || paramsRaw[0] != '{' {
		return errResponse(req.ID, CodeInvalidParams, "tools/call 参数非法：需要 name 与 arguments")
	}
	dec := json.NewDecoder(bytes.NewReader(paramsRaw))
	dec.DisallowUnknownFields()
	var params toolsCallParams
	if err := dec.Decode(&params); err != nil {
		return errResponse(req.ID, CodeInvalidParams, "tools/call 参数非法: "+err.Error())
	}
	if params.Name == nil || strings.TrimSpace(*params.Name) == "" {
		return errResponse(req.ID, CodeInvalidParams, "tools/call 参数非法：缺少工具名 name")
	}
	def, ok := h.index[*params.Name]
	if !ok {
		return errResponse(req.ID, CodeInvalidParams, "未知工具: "+*params.Name)
	}
	text, err := h.callTool(r, def, params.Arguments)
	if err != nil {
		var pe *paramError
		if errors.As(err, &pe) {
			return errResponse(req.ID, CodeInvalidParams, pe.msg)
		}
		var ae *apperr.Error
		if errors.As(err, &ae) {
			return okResponse(req.ID, errorToolResult(mapToolErrorCode(ae.Code), toolErrorMessage(ae)))
		}
		h.logger.Error("mcp tool call failed", "tool", def.Name, "error", err, "request_id", httpx.RequestIDFrom(r.Context()))
		return errResponse(req.ID, CodeInternalError, "内部错误")
	}
	return okResponse(req.ID, successToolResult(text))
}

// callTool 执行工具：
//  1. 严格解析 arguments 形状（对象、拒绝未知字段 → -32602）；
//  2. 校验管理员主体与工具声明的权限点（无权限 → FORBIDDEN，不触达服务层；并写 security.access_denied 审计）；
//  3. 写工具检查 confirm：缺失/false → CONFIRMATION_REQUIRED（不触达服务层）；非布尔 → -32602；
//  4. 解析其余字段并调用既有应用服务（字段非法 → -32602；服务层业务错误 → 工具级 isError）。
func (h *Handler) callTool(r *http.Request, def *toolDef, args json.RawMessage) (json.RawMessage, error) {
	obj, err := parseArgs(args, schemaKeys(def.InputSchema)...)
	if err != nil {
		return nil, err
	}
	p, ok := authctx.FromContext(r.Context())
	if !ok || p.Kind != authctx.KindAdmin {
		return nil, apperr.New(CodeForbidden, "admin authentication required")
	}
	if !p.HasPermission(def.permission) {
		h.recordDenied(r, p, def)
		return nil, apperr.New(CodeForbidden, "permission denied: "+def.permission)
	}
	if def.write {
		confirmed, err := obj.confirmFlag()
		if err != nil {
			return nil, err
		}
		if !confirmed {
			return nil, apperr.New(CodeConfirmationRequired, confirmationMessage(def.Name))
		}
	}
	return def.call(h, r.Context(), p, obj)
}

// recordDenied 记录权限拒绝：结构化日志 + security.access_denied 审计（语义与 identity/http 的 recordDenied 一致）。
func (h *Handler) recordDenied(r *http.Request, p authctx.Principal, def *toolDef) {
	ctx := r.Context()
	h.logger.Warn("security_denied", "actor_id", p.ID, "permission", def.permission, "tool", def.Name, "path", r.URL.Path, "request_id", httpx.RequestIDFrom(ctx))
	if h.db == nil {
		return
	}
	_ = audit.Write(ctx, h.db, audit.Entry{
		TenantID: tenant.FromContext(ctx), ActorType: audit.ActorAdmin, ActorID: p.ID,
		Action: "security.access_denied", ResourceType: "permission", ResourceID: def.permission,
		After: map[string]any{"path": r.URL.Path, "method": r.Method, "tool": def.Name}, RequestID: httpx.RequestIDFrom(ctx), IP: httpx.ClientIPFrom(ctx),
	})
}

// confirmationMessage 返回写工具未确认时的中文提示。
func confirmationMessage(toolName string) string {
	return "写操作 " + toolName + " 需要用户确认：请先向用户确认，并在参数中传入 confirm: true 后重试（本次未执行任何写操作）"
}

func successToolResult(text json.RawMessage) toolResult {
	if len(bytes.TrimSpace(text)) == 0 {
		text = json.RawMessage("{}")
	}
	return toolResult{Content: []toolContent{{Type: "text", Text: string(text)}}}
}

func errorToolResult(code, message string) toolResult {
	body, err := marshalJSON(map[string]any{"error": map[string]string{"code": code, "message": message}})
	if err != nil {
		body = []byte(`{"error":{"code":"INTERNAL_ERROR","message":"internal error"}}`)
	}
	return toolResult{Content: []toolContent{{Type: "text", Text: string(body)}}, IsError: true}
}

// mapToolErrorCode 将既有 API 错误码映射为契约允许的工具错误码集合
// （CONFIRMATION_REQUIRED、FORBIDDEN、NOT_FOUND、VALIDATION_FAILED、CONFLICT_STATE、CONFLICT_IDEMPOTENCY、
// 以及兜底 INTERNAL_ERROR）：
//   - AUTH_FORBIDDEN / AUTH_INSUFFICIENT_SCOPE → FORBIDDEN；
//   - VALIDATION_FAILED 及其细分码（REQUIRED_FIELD/INVALID_FORMAT/OUT_OF_RANGE/UNSUPPORTED_VALUE）→ VALIDATION_FAILED；
//   - CONFLICT_DUPLICATE / CONFLICT_VERSION → CONFLICT_STATE（契约工具错误码不含重复/版本冲突细分）；
//   - 其余 → INTERNAL_ERROR（不泄露内部细节）。
func mapToolErrorCode(code string) string {
	switch code {
	case CodeConfirmationRequired,
		CodeForbidden,
		apperr.CodeNotFound,
		apperr.CodeConflictState,
		apperr.CodeConflictIdempotent:
		return code
	case apperr.CodeForbidden, apperr.CodeInsufficientScope:
		return CodeForbidden
	case apperr.CodeValidationFailed,
		apperr.CodeRequiredField,
		apperr.CodeInvalidFormat,
		apperr.CodeOutOfRange,
		apperr.CodeUnsupportedValue:
		return apperr.CodeValidationFailed
	case apperr.CodeConflictDuplicate, apperr.CodeConflictVersion:
		return apperr.CodeConflictState
	default:
		return apperr.CodeInternal
	}
}

// toolErrorMessage 组合业务错误消息：有明细时输出 "field: reason"（多条以 "; " 连接），否则用 Message。
func toolErrorMessage(ae *apperr.Error) string {
	if len(ae.Details) > 0 {
		parts := make([]string, 0, len(ae.Details))
		for _, d := range ae.Details {
			if d.Field != "" {
				parts = append(parts, d.Field+": "+d.Reason)
			} else {
				parts = append(parts, d.Reason)
			}
		}
		return strings.Join(parts, "; ")
	}
	if ae.Message != "" {
		return ae.Message
	}
	return ae.Code
}

// runIdempotent 复用既有 platform.idempotency_keys 幂等语义（与 httpx.RunIdempotent 完全相同的单事务模型）：
//   - 占用幂等键（命中已完成记录则重放首次响应体；同键不同指纹 → CONFLICT_IDEMPOTENCY）；
//   - 业务写与幂等记录同事务提交；失败回滚不落幂等记录。
//
// MCP 是单 POST 内多工具调用，这里构造一个合成请求（复用原请求 context：tenant、request_id、admin 主体、client IP）
// 与内存响应写入器调用 httpx.RunIdempotent，再把响应体作为工具成功文本；错误响应体（httpx.WriteError 的统一
// 错误包）还原为 apperr，由调用方映射为工具级 isError。
func runIdempotent(ctx context.Context, d *db.DB, scope, key, fingerprint string, fn func(ctx context.Context) (int, any, error)) (json.RawMessage, error) {
	req := (&http.Request{Method: http.MethodPost, URL: &url.URL{Path: Endpoint}, Header: http.Header{}}).WithContext(ctx)
	rec := &memResponseWriter{}
	httpx.RunIdempotent(rec, req, d, scope, key, fingerprint, fn)
	if rec.status >= http.StatusBadRequest {
		var body httpx.ErrorBody
		if err := json.Unmarshal(rec.body.Bytes(), &body); err == nil && body.Code != "" {
			return nil, apperr.New(body.Code, body.Message)
		}
		return nil, apperr.New(apperr.CodeInternal, "internal server error")
	}
	b := bytes.TrimSpace(rec.body.Bytes())
	if len(b) == 0 {
		b = []byte("{}")
	}
	return canonicalJSON(b), nil
}

// canonicalJSON 将 JSON 文本规范化为「键按字典序、紧凑无空白」的确定形式：
// 首次响应（json.Marshal 结构体）与重放响应（platform.idempotency_keys.response_body 为 jsonb，键序被数据库重排）
// 经同一规范化后得到逐字节一致的工具结果文本（数字用 json.Number 保留原始精度）。
func canonicalJSON(b []byte) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return json.RawMessage(b)
	}
	out, err := marshalJSON(v)
	if err != nil {
		return json.RawMessage(b)
	}
	return json.RawMessage(out)
}

// memResponseWriter 为 httpx.RunIdempotent 的内存响应写入器（不写任何真实连接）。
type memResponseWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *memResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *memResponseWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *memResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}

// marshalResult 将底层服务返回结构序列化为工具成功文本 JSON。
func marshalResult(v any) (json.RawMessage, error) {
	b, err := marshalJSON(v)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}
