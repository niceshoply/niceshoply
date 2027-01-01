# 功能规格：管理后台 MCP 网关（admin-mcp）

- 需求 ID：`REQ-NICESHOPLY-062`（RFC-2027-012 新增：管理后台 MCP）
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：Verified
- 版本：v0.1
- 负责人/评审人：主商城后端；项目负责人
- 关联契约：`../niceshoply-shared/contracts/mcp/niceshoply-admin-mcp-v1.yaml`（v1）、`../niceshoply-shared/contracts/mcp/README.md`（统一约定）
- 关联 ADR/RFC/TASK：RFC-2027-012（§4.1 统一约定、§4.2.2 管理后台 MCP、§8 测试与验收）；REQ-X-013；UC-ADMIN-008、UC-ADMIN-009

## 1. 背景与目标

- 用户/业务问题：商家侧 AI 运营助手无法通过统一协议查询订单/库存/商品/审计或执行受控写操作；若为 MCP 单独开写通道又会绕过既有权限、审计与幂等边界。
- 本功能目标：在既有管理端 API 之上新增无状态 MCP 网关 `POST /api/admin/v1/mcp`（JSON-RPC 2.0，Streamable HTTP 无状态），暴露契约定义的 12 个工具（6 只读 + 6 写），复用既有 admin access token（Bearer JWT）、RBAC 权限点、应用服务、审计日志与幂等键（`platform.idempotency_keys`）。
- 成功度量（可观察）：UC-ADMIN-008 / UC-ADMIN-009 全部 `passing`；单测 `api/internal/mcp/handler_test.go` 与集成测试 `api/tests/integration/mcp_admin_test.go` 通过；无新增迁移、无新增配置项；`verify-arch` 无新增告警。

## 2. 非目标

- 不做 OAuth 2.1 授权服务器 / 动态客户端注册 / 交互式授权码流程（沿用管理员 JWT，RFC-2027-012 §9 登记为后续 RFC）。
- 不做 SSE 服务端推送、有状态会话（不签发 `Mcp-Session-Id`）、`sampling`、`roots`、`elicitation`、`logging`、`completions`；写工具确认以入参 `confirm: true` 表达。
- 不做批量请求（JSON 数组 → `-32600`）与批量写/删除类工具。
- 不提供商品创建/删除、插件/主题安装、Market 代理、顾客侧下单/支付/购物车 MCP（RFC-2027-012 §4.2.2 / §9）。
- 不新增数据库表/迁移/配置项；不返回 `tenant_id`，不记录凭据明文。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 未认证请求 | GET/DELETE `/api/admin/v1/mcp` 得到 405（Allow=POST） | POST 端点（返回 HTTP 401 `AUTH_UNAUTHENTICATED`，不走 JSON-RPC） |
| 会员令牌 | — | POST 端点（返回 HTTP 403 `AUTH_FORBIDDEN`） |
| 管理员（`RequireAdmin("")` 已登录） | 调 `initialize`/`ping`/`tools/list`；仅能调用其权限点覆盖的工具 | 调用无权限点的工具（工具结果 `isError=true`、`code=FORBIDDEN`，不触达服务层，写 `security.access_denied` 审计） |
| 管理员（`super_admin` 角色） | 调用全部 12 个工具 | — |

权限矩阵（逐工具校验，HTTP 层仅验证管理员身份）：

| 工具 | 权限点 | 类型 |
|---|---|---|
| `list_orders` | `order:read` | 只读 |
| `get_order` | `order:read` | 只读 |
| `list_inventory` | `inventory:write` | 只读 |
| `list_products` | `catalog:product.write` | 只读 |
| `get_product` | `catalog:product.write` | 只读 |
| `list_audit_logs` | `audit:read` | 只读 |
| `adjust_inventory` | `inventory:write` | 写（`confirm: true`） |
| `publish_product` | `catalog:product.write` | 写（`confirm: true`） |
| `unpublish_product` | `catalog:product.write` | 写（`confirm: true`） |
| `cancel_order` | `order:write` | 写（`confirm: true`） |
| `ship_order` | `order:write` | 写（`confirm: true`） |
| `refund_order` | `order:refund` | 写（`confirm: true`） |

## 4. 用户流程与交互

1. 前置条件：管理员已通过 `POST /api/admin/v1/auth/login` 获取 access token（`Authorization: Bearer <token>`）。
2. 主流程（远程服务统一时序）：
   - `POST /api/admin/v1/mcp` 经 `RequireAdmin("")` 鉴权（缺失/无效凭据 → HTTP 401/403 错误包，先于 JSON-RPC 解析）；
   - `initialize`（协商 `protocolVersion`）→ `notifications/initialized`（无 id → HTTP 202 空体）→ `tools/list` → `tools/call`；
   - 工具结果：`result.content=[{type:"text",text:"<JSON>"}]`，成功时 `isError` 缺省；业务错误 `isError=true` 且 `text={"error":{"code":"…","message":"…"}}`。
3. 写工具时序：`parseArgs`（对象形状 + 拒绝未知字段）→ 管理员主体与工具权限点校验 → `confirm` 检查（缺失/`false` → `CONFIRMATION_REQUIRED`，不触达服务层）→ 解析其余字段 → 幂等事务内调用既有应用服务。
4. 空态/错误态/无权限态：见 §8 错误码与 §9；`GET`/`DELETE` 端点（含 HEAD 经 GetHead 中间件映射）不要求鉴权，统一返回 HTTP 405 + `Allow: POST` + 统一 JSON 错误包（`VALIDATION_FAILED`）。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | 端点仅 `POST`；无状态：不签发 `Mcp-Session-Id`，无 SSE；请求体上限 64 KiB（超限/空体/非法 JSON → `-32700`） | RFC-2027-012 §4.1；契约 `server.stateless=true`、`maxRequestBodyBytes=65536` |
| R-002 | 协议版本支持 `2025-03-26`、`2025-06-18`、`2025-11-25`；`initialize` 回显受支持的请求版本，缺失/不受支持回退 `2025-11-25` | 契约 `server.protocolVersions` / `defaultProtocolVersion` |
| R-003 | 方法：`initialize`、`notifications/*`（无 id → HTTP 202 空体）、`ping`（`{}`）、`tools/list`、`tools/call`；批量数组/非对象/非法 `jsonrpc`/缺 `method`/非法 id → `-32600`；未知方法 → `-32601` | RFC-2027-012 §4.1 第 3、7 条 |
| R-004 | 工具定义与契约逐字段一致：`name`（snake_case）、`title`、`description`（逐字一致）、`annotations` 五键、`inputSchema`（`type: object`、`additionalProperties: false`、`properties`/`required`/枚举/范围/pattern 一致）；`tools/call` 严格解码（拒绝未知字段、显式 null、类型/枚举/范围/UUID 错误 → `-32602`） | 契约 `tools[]`；`api/internal/mcp/tools.go`、`args.go` |
| R-005 | 每个工具声明权限点并逐工具校验；无权限 → `isError=true`、`code=FORBIDDEN`，不触达服务层、不产生写操作，并写 `security.access_denied` 审计（`resource_type=permission`、`resource_id=权限点`、`after.tool=工具名`） | RFC-2027-012 §4.2.2；`identity/http` 的 `recordDenied` 语义 |
| R-006 | 写工具（`readOnlyHint=false`）必含必填 `confirm: {type:boolean, const:true}`；缺失/`false` → `CONFIRMATION_REQUIRED`（不触达服务层）；`confirm` 非布尔 → `-32602`；`confirm` 缺失且其它必填字段也缺失时仍返回 `CONFIRMATION_REQUIRED` | 契约 `authNotes`；RFC-2027-012 §4.1 第 6 条 |
| R-007 | 写工具幂等复用 `platform.idempotency_keys`（`httpx.RunIdempotent` 单事务模型）：`scope=mcp.admin.<tool>`，`fingerprint=idem.Fingerprint(scope, 管理员ID, 规范化参数)`；同键同请求回放首次结果（经 JSON 规范化后文本逐字节一致，不重复副作用）；同键不同请求 → `CONFLICT_IDEMPOTENCY`；业务失败事务回滚不落幂等记录 | `api/internal/platform/httpx/idempotent.go`、`idem` |
| R-008 | 可选 `idempotency_key`（16..255 字符，去首尾空白）仅在 `adjust_inventory` 与 `refund_order` 的 schema 中声明；未提供时每次调用生成新的 UUIDv7 幂等键（不跨调用去重）；长度非法 → `-32602`；`refund_order` 的幂等键同时作为 `CreateRefundInput.IdempotencyKey` 透传底层 `payment.refunds` | 契约 `inputSchema`；RFC-2027-012 §4.1 第 6 条 |
| R-009 | 写工具直接调用既有应用服务（与既有管理端 HTTP 处理器同一路径）：`inventory.Service.Adjust/GetLevelRow`、`catalog.Service.PublishProduct/UnpublishProduct`、`orders.Service.CancelOrder(ActorKind=admin)/Ship`、`payment.Service.CreateRefund`；`ActorID=管理员ID`、`RequestID=httpx.RequestIDFrom(ctx)`、`IP=httpx.ClientIPFrom(ctx)`；审计由服务层自动写入 | RFC-2027-012 §4.2.2 |
| R-010 | 工具输出为 JSON 文本，字段与既有管理端 REST 响应一致（生成契约模型 `gen/contracts/adminapi`：`AdminOrderList`/`AdminOrder`/`AdminProductList`/`AdminProduct`/`InventoryList`/`AuditLogList`/`Refund`），不返回 `tenant_id` | `api/internal/mcp/convert.go` |
| R-011 | `list_audit_logs` 只读查询 `platform.audit_logs`（带 `tenant_id` 条件，按 `resource_type`/`action` 过滤，`(created_at,id)` 倒序游标，游标为 base64url 的 `RFC3339Nano|uuid`），与既有 `GET /api/admin/v1/audit-logs` 逻辑一致；非法游标 → `VALIDATION_FAILED` | `platform/httpapi` 同逻辑；`api/internal/mcp/tools.go` |
| R-012 | 分页参数：`limit` 1..50 缺省 20，`cursor` ≤512 字符去首尾空白；`status`/`query` 等枚举与既有 Admin API 一致（订单 6 态、商品 3 态） | 契约 `inputSchema` |
| R-013 | 错误映射：`apperr` → 工具级 `isError=true`，`code` 映射为契约工具错误码集合（`AUTH_FORBIDDEN`/`AUTH_INSUFFICIENT_SCOPE` → `FORBIDDEN`；`VALIDATION_*` 细分码 → `VALIDATION_FAILED`；`CONFLICT_DUPLICATE`/`CONFLICT_VERSION` → `CONFLICT_STATE`；`NOT_FOUND`、`CONFLICT_STATE`、`CONFLICT_IDEMPOTENCY` 原样；其余 → `INTERNAL_ERROR`）；非 `apperr` 内部错误 → JSON-RPC `-32603`（不泄露 SQL/内部细节） | 契约 `errors.tool`；`mapToolErrorCode` |
| R-014 | 模块边界：`api/internal/mcp` 只导入各模块 `app` 包与 `platform/*`、`gen/*`；不导入任何模块的 `http`/`domain` 包；`catalog/app` 以类型别名暴露 `Product`/`SKU` 供跨模块使用；`api/internal/mcp/http` 仅为组合根装配适配器（架构规则 NO-010 允许 `server` 导入各模块 `app`/`http` 子包），不含业务逻辑 | `AGENTS.md`；`verify-arch` |

## 6. 状态机与生命周期

本功能不新增状态机；写工具沿用既有领域状态机（订单取消仅 `pending_payment`、发货仅 `paid`/`processing`、退款校验可退余额、商品上下架校验至少一个 SKU 等），违规返回 `CONFLICT_STATE` / `VALIDATION_FAILED`。

## 7. 数据模型

- 新增/修改实体与字段：无。
- 数据所有权/模块归属：无新表；只读查询 `platform.audit_logs`（已有表，带 `tenant_id`）。
- 迁移/兼容要求：无迁移。
- 审计/保留/隐私：写工具由各服务层写既有审计（`inventory.adjusted`、`catalog.product.published`/`catalog.product.unpublished`、`order.cancelled`、`order.shipment.created`、`refund.succeeded` 等）；权限拒绝写 `security.access_denied`；不返回 `tenant_id`、不记录凭据明文。
- 扩展数据：不适用。
- Feature Flag：无新增（无配置项；复用既有 admin JWT 与 RBAC）。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | `POST /api/admin/v1/mcp` | `niceshoply-admin-mcp-v1.yaml` v1 | JSON-RPC 2.0 无状态 Streamable HTTP；Bearer admin JWT（`RequireAdmin("")`） |
| API | `GET`/`DELETE /api/admin/v1/mcp` | 同上 | HTTP 405 + `Allow: POST` + 统一 JSON 错误包；不要求鉴权 |
| Event | — | — | 写操作产生的 Outbox 事件由既有服务层照常入队（如 `order.cancelled`、`order.fulfillment_shipped`、`refund.succeeded`、`product.changed`） |

JSON-RPC 方法：`initialize`、`notifications/*`、`ping`、`tools/list`、`tools/call`。

工具清单（与契约一致）：

| 工具 | title | 权限点 | 写 | destructiveHint | 幂等键入参 | 服务层调用 |
|---|---|---|---|---|---|---|
| `list_orders` | 查询订单列表 | `order:read` | 否 | false | — | `orders.Service.ListAdmin` |
| `get_order` | 获取订单详情 | `order:read` | 否 | false | — | `orders.Service.GetAdminOrder` |
| `list_inventory` | 查询库存列表 | `inventory:write` | 否 | false | — | `inventory.Service.List` |
| `list_products` | 查询商品列表 | `catalog:product.write` | 否 | false | — | `catalog.Service.ListProductsAdmin` + `SKUAvailability` |
| `get_product` | 获取商品详情 | `catalog:product.write` | 否 | false | — | `catalog.Service.GetProductAdmin` + `SKUAvailability` |
| `list_audit_logs` | 查询审计日志 | `audit:read` | 否 | false | — | 只读查询 `platform.audit_logs` |
| `adjust_inventory` | 调整库存 | `inventory:write` | 是 | true | 可选 | `inventory.Service.Adjust` + `GetLevelRow` |
| `publish_product` | 上架商品 | `catalog:product.write` | 是 | false | 无 | `catalog.Service.PublishProduct` |
| `unpublish_product` | 下架商品 | `catalog:product.write` | 是 | true | 无 | `catalog.Service.UnpublishProduct` |
| `cancel_order` | 取消订单 | `order:write` | 是 | true | 无 | `orders.Service.CancelOrder`（`ActorKind=admin`） |
| `ship_order` | 订单发货 | `order:write` | 是 | false | 无 | `orders.Service.Ship` |
| `refund_order` | 订单退款 | `order:refund` | 是 | true | 可选 | `payment.Service.CreateRefund` |

错误码：

- JSON-RPC：`-32700`（解析失败/空体/超 64 KiB）、`-32600`（非法请求/批量数组/非法 id）、`-32601`（未知方法）、`-32602`（未知工具/参数非法）、`-32603`（内部错误）。
- 工具级（`isError=true`，`{"error":{"code","message"}}`）：`CONFIRMATION_REQUIRED`、`FORBIDDEN`、`NOT_FOUND`、`VALIDATION_FAILED`、`CONFLICT_STATE`、`CONFLICT_IDEMPOTENCY`，兜底 `INTERNAL_ERROR`。
- HTTP（既有错误包，不走 JSON-RPC）：`401 AUTH_UNAUTHENTICATED`（缺失/无效令牌）、`403 AUTH_FORBIDDEN`（非管理员令牌）、`405 VALIDATION_FAILED` + `Allow: POST`（GET/DELETE）。

## 9. 边界与失败处理

- 幂等/并发：写工具在单事务内占用幂等键并执行业务写（服务层 `InTx` 复用同一事务），同键并发请求由 `idem.Begin` 行锁串行；同键不同指纹 `409 CONFLICT_IDEMPOTENCY` → 工具级 `CONFLICT_IDEMPOTENCY`；业务失败整体回滚（不落幂等记录）。
- 超时/重试/补偿：无额外重试；客户端重试写工具应复用同一 `idempotency_key`。
- 降级：MCP 端点不依赖任何外部系统；Market 不可达不影响本端点。
- 安全/越权/输入校验：`RequireAdmin("")` 先于 JSON-RPC 解析；工具级权限点逐工具校验；参数严格解码拒绝未知字段/显式 null；请求体 ≤64 KiB；工具输出不含 `tenant_id`；错误不泄露内部细节；权限拒绝写安全审计。
- 依赖系统故障：数据库不可用等非 `apperr` 错误 → JSON-RPC `-32603`「内部错误」；`apperr` 业务错误按 R-013 映射。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态 |
|---|---|---|---|---|---|
| UC-ADMIN-008 | 管理员已登录；契约与端点已实现 | initialize/ping/notifications/tools/list/tools/call；无凭据/会员令牌；GET/DELETE；受限管理员调用无权限工具；只读工具过滤分页 | 协议协商与错误码正确；12 工具定义与契约一致；只读输出与 REST 一致；无权限 FORBIDDEN 且不触达服务层；401/403/405 正确 | 见 `docs/spec/uc/UC-ADMIN-008.yaml` | passing |
| UC-ADMIN-009 | super_admin 与受限管理员；商品/SKU/订单种子数据 | 写工具缺失/false/true confirm；同键同参数重放与同键不同参数；6 个写工具成功路径 | CONFIRMATION_REQUIRED 不触达服务层；幂等重放逐字节一致且不重复副作用；冲突 CONFLICT_IDEMPOTENCY；写工具状态变更、审计与幂等键透传正确 | 见 `docs/spec/uc/UC-ADMIN-009.yaml` | passing |

## 11. 测试与证据

- 单元测试：`api/internal/mcp/handler_test.go`（fake 服务注入，覆盖 initialize/协议协商、信封错误码、tools/list 契约一致性、严格参数校验、逐工具权限、confirm 守卫、幂等 scope/key/指纹、业务错误映射、405 路由）。
- 集成测试：`api/tests/integration/mcp_admin_test.go`（`TestAdminMCPGateway`、`TestAdminMCPAuthAndMethods`、`TestAdminMCPReadTools`、`TestAdminMCPForbiddenAndConfirm`、`TestAdminMCPAdjustInventoryIdempotency`、`TestAdminMCPProductPublishUnpublish`、`TestAdminMCPOrderWrites`）。
- 命令：`verify-api.ps1 -Database niceshoply_w83 -Integration -TestRun 'TestAdminMCP'`；全量 `verify-api.ps1 -Integration`；`verify-arch.ps1`。

## 12. 指标与告警

- 业务指标：无新增。
- 技术指标：复用既有 HTTP 访问日志（`http_request`，path=/api/admin/v1/mcp）与 OTel HTTP span。
- 审计日志：写工具沿用既有业务审计；权限拒绝写 `security.access_denied`（`resource_type=permission`、`resource_id=权限点`、`after={path,method,tool}`）；结构化日志 `security_denied`、`mcp tool call failed`、`mcp handler panic recovered`。
- 告警条件：无新增。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| MCP OAuth 2.1 资源服务器模式（`/.well-known/oauth-protected-resource`、交互式客户端授权）未实现；本端点沿用管理员 JWT | 主商城后端 | 后续 RFC（RFC-2027-012 §9） |
| 服务端主动能力（SSE 推送、`elicitation` 原生确认、`sampling`、`prompts`）未实现 | 主商城后端 | 按需（RFC-2027-012 §9） |
| 未覆盖商品创建/删除、插件/主题安装、Market 代理等工具（已登记 DEBT-M2-015） | 主商城后端 | 按需 |
