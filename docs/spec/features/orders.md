# 功能规格：订单、支付、履约与退款（orders）

- 需求 ID：`REQ-NICESHOPLY-032`、`033`、`036`、`037`、`040`、`052`（关联 `034` 购物车报价、`051` 通知——未实现，见 DEBT-M1-007）
- 所属系统/产品目录：`niceshoply` / `niceshoply/`（主仓库扁平布局，仓库内即 `api/`、`admin/`、`storefront/`）
- 状态：Verified（M1 交易闭环；已知缺口见 §13）
- 版本：v0.1
- 负责人/评审人：订单/支付模块；项目负责人
- 关联契约：`contracts/openapi/niceshoply-public-v1.yaml`（orders/payments/checkout）、`niceshoply-admin-v1.yaml`（orders/shipments/refunds）、`contracts/events/niceshoply-events-v1.yaml`（`order.*`、`payment.*`、`refund.*`）
- 关联 ADR/RFC/TASK：ADR-012、ADR-016、ADR-020、ADR-021；TASK-M1-04～M1-06；领域规则见 `docs/spec/domain/order.md`

## 1. 背景与目标

- 用户/业务问题：商城需要把“购物车报价 → 下单 → 支付 → 发货 → 收货 → 退款”做成可自托管、幂等、不超卖、可审计的交易闭环。
- 本功能目标：会员可安全下单并用沙箱支付完成付款；管理员可发货、取消、退款；系统在重复提交、并发抢购、回调重放、Worker/Webhook 故障与超时场景下保持一致。
- 成功度量（可观察）：UC-ORD-001～005、UC-PAY-001～005、UC-RF-001～004 全部 `passing`；35 个集成测试函数覆盖；无超卖/超额退款/重复入账。

## 2. 非目标

- 不实现真实第三方支付网关与主动查单对账（0.3.0，DEBT-M1-002）；M1 仅沙箱支付（`cmd/sandbox-pay`）。
- 不实现售后/退货单模型（DEBT-M1-004）；不实现多包裹/物流轨迹对接；不实现发票/税务。
- 不实现邮件/短信通知（REQ-NICESHOPLY-051 缺口，DEBT-M1-007）。
- 订单主状态不引入退款态、不做跨模块数据库写入。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 游客 | 不可下单/查看订单 | 访问任何订单接口 |
| 会员 | 创建订单、查看/取消自己的待支付订单、发起支付、确认收货、查看自己的支付/退款 | 取消已支付订单（需走退款）、访问他人订单（404） |
| 管理员 | 查看全部订单、发货、取消待支付订单、发起全额/部分退款（`restock` 可选）、查看退款单 | 修改已支付金额、超额退款、删除订单 |
| Worker | 超时取消订单、过期待支付支付单、Outbox 投递与 Webhook 重试 | — |

权限点/scope：公开 API 使用会员 JWT；管理 API 需 RBAC `orders:read`/`orders:write`/`refunds:write` 等（见 `niceshoply-admin-v1.yaml`）。写接口均需 `Idempotency-Key`。

## 4. 用户流程与交互

1. 前置条件：会员已加购并获得有效报价（`pricing_version`）；库存可售量充足。
2. 主流程：
   - 会员提交 `POST /api/v1/orders`（收货地址 + `pricing_version` + `Idempotency-Key`）→ 同事务写订单/订单项快照/金额、预占库存、写 `order.created` Outbox、状态历史与审计 → 返回 `pending_payment` 订单。
   - 会员 `POST /api/v1/orders/{id}/payments` 创建（或复用）支付意图 → 沙箱支付页 → 支付网关回调 `POST /api/v1/payments/{provider}/callback`（HMAC 验签）→ 入账、提交库存、订单转 `paid`、写 `payment.succeeded` 等 Outbox。
   - 管理员后台发货（可部分发货，填写承运商/运单号）→ `processing`/`fulfilled`；会员确认收货 → `completed`。
   - 管理员发起全额/部分退款（`restock` 决定是否回补库存）→ 退款单分摊到订单项 → 沙箱同步处理 → 回写订单 `payment_status`/`refund_status`。
3. 分支/异常流程：
   - 未支付超时（默认 30 分钟）由 Worker 自动取消并释放预占；会员也可主动取消。
   - 支付失败/过期后订单仍待支付，可重新发起支付；回调丢失由 `ExpirePendingPayments` 补偿。
   - 重复下单请求（同 `Idempotency-Key`）返回原订单；同键异体返回冲突；库存不足返回 `409 STOCK_UNAVAILABLE`。
   - 伪造签名/金额不符/未知订单回调返回 401/400 并写安全审计；重复回调返回 `duplicate=true`。
   - 退款网关失败：退款单 `failed` + `failure_reason`，订单 `refund_status=failed`、`payment_status` 保持 `succeeded`，可用新幂等键重试。
4. 空态/错误态/加载态/无权限态（前端适用）：storefront 结算/订单页与 admin 订单/退款页展示统一错误码（`apperr` 映射）与空态；无权限 API 返回 401/403；他人资源返回 404。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | 下单必须校验报价 `pricing_version`，金额不一致返回 `price_changed` 并要求刷新 | UC-CART/ORD；`pricing/app` |
| R-002 | 订单项与地址为下单时快照，不可后续修改 | 领域规则 §1 |
| R-003 | 订单主状态严格 6 值；迁移表见 `docs/spec/domain/order.md` §2.1 | `orders/domain.CanTransitionOrder` |
| R-004 | 仅 `pending_payment` 可直接取消；已支付需退款 | `CanCancelOrder`；UC-RF-001 |
| R-005 | 仅 `paid`/`processing` 可发货；仅 `fulfilled` 可确认收货 | `CanShip`/`CanConfirmReceipt` |
| R-006 | 支付入账校验金额、币种、订单归属；失败不改变状态并审计 | UC-PAY-003 |
| R-007 | 退款金额 > 0 且 已退+处理中+本次 ≤ 订单总额；按订单项金额占比分摊（最大余数法） | `payment/domain.CheckRefundable`/`Allocate`；UC-RF-002/003 |
| R-008 | 所有写操作幂等；库存使用原子条件更新 + 流水 | UC-ORD-002/003、UC-PAY-002/005、UC-RF-003 |
| R-009 | 事务内不调用外部 HTTP；异步事件走 `platform.outbox` | do-not #2；UC-ORD-005 |
| R-010 | 所有表/查询/事件/审计带 `tenant_id`；对外 API 不暴露 | ADR-012 |

## 6. 状态机与生命周期

见 `docs/spec/domain/order.md` §2（订单主状态、支付状态、履约状态、退款汇总状态、支付单/退款单内部状态）。此处不再重复列出。

## 7. 数据模型

- 新增/修改实体与字段（均在 `niceshoply` schema，含 `tenant_id UUID NOT NULL`，唯一约束首列 `tenant_id`）：
  - `orders`、`order_items`、`order_status_history`、`order_addresses`（快照 JSONB 字段）；
  - `inventory_reservations`、`inventory_movements`、`inventory_levels`（`on_hand`/`reserved`）；
  - `payments`、`payment_callback_events`（`(tenant_id, provider, event_id)` 唯一）；
  - `refunds`、`refund_items`（分摊明细）；
  - `shipments`、`shipment_items`；
  - `platform.outbox`（事件）、`platform.idempotency_keys`（幂等）、`platform.audit_logs`（审计）。
- 数据所有权/模块归属：`orders` 拥有订单/状态历史/发货单；`payment` 拥有支付单/回调事件/退款单；`inventory` 拥有库存与流水；跨模块只经 `app` 接口与 Outbox 事件交互（不导入对方 `repo`/`domain` 内部实现）。
- 迁移/兼容要求：迁移文件名 `<ts>_<module>_<desc>.sql`（goose）；M1 迁移见 `api/migrations/`；0.1.0 未发布，`platform_init.sql` 已将 `platform.outbox`、`platform.audit_logs` 主键改为表级 `PRIMARY KEY (tenant_id, id)`（ADR-012 对齐，archcheck 0 warning）。
- 审计/保持/隐私要求：下单/取消/支付回调（含拒绝）/退款/发货/确认收货写 `platform.audit_logs`；地址属个人信息，仅订单履约必需字段随订单保存。
- 扩展数据：不适用（核心交易域不交给插件）。
- Feature Flag：`checkout.express` 为已登记 flag（`docs/spec/flags.md`，ADR-016）；不得用于控制支付验签、金额/库存正确性。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | `POST /api/v1/orders`、`GET /api/v1/orders`、`GET /api/v1/orders/{id}`、`POST /api/v1/orders/{id}/cancel`、`POST /api/v1/orders/{id}/confirm-receipt` | public v1 | 会员下单/查询/取消/确认收货 |
| API | `POST /api/v1/orders/{id}/payments`、`GET /api/v1/payments/{id}`、`POST /api/v1/payments/{provider}/callback` | public v1 | 支付意图/查询/回调 |
| API | `GET/POST /api/v1/refunds`（会员查看/申请视契约）、admin `orders`、`shipments`、`refunds` 端点 | public/admin v1 | 后台查询/发货/退款 |
| Event | `order.created`、`order.paid`、`order.cancelled`、`order.shipped`、`order.completed`、`payment.succeeded`、`payment.failed`、`payment.expired`、`refund.requested`、`refund.succeeded`、`refund.failed` | events v1 | Outbox 事务内写入，Worker 轮询投递 |
| Webhook | 上述事件的签名 v1 投递（退避重试、DLQ、重放） | webhook v1 | `platform.webhook_*`，管理端可查投递/重放 |

错误码：`VALIDATION_*`、`STOCK_UNAVAILABLE`（409）、`PRICE_CHANGED`（409）、`CONFLICT_STATE`（409）、`IDEMPOTENCY_CONFLICT`、`NOT_FOUND`（404，含越权）、`OUT_OF_RANGE`（退款金额非法）、`RATE_LIMITED` 等（见 `contracts/CONVENTIONS.md`）。

## 9. 边界与失败处理

- 幂等/并发：见 §5 R-008 与领域规则 §3；幂等键落 `platform.idempotency_keys`，过期清理由数据库 `expires_at` 管理。
- 超时/重试/补偿/对账：订单支付 TTL（默认 30 分钟）；`ExpireOrders` 与 `ExpirePendingPayments` 由 Worker 周期执行；Outbox 退避重试 + `dead` DLQ + 手动重放（UC-ORD-005）。
- 降级（可选系统不可用时）：支付仅依赖本地沙箱网关，Market/Network/AI 不可用不影响交易（D-005）。
- 安全/越权/输入校验：HMAC 回调验签 + ±300s 时间窗；会员/管理员 RBAC；越权访问返回 404；地址与输入强校验。
- 依赖系统故障：Redis 未使用（0.1.0 仅 PostgreSQL，ADR-021）；Worker 停机时订单状态仍在事务内一致，事件在 Outbox 中等待投递。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态 |
|---|---|---|---|---|---|
| UC-ORD-001 | 有效购物车+报价 | 提交订单 | 同事务写订单/明细快照/预占/Outbox，返回待支付 | `niceshoply/api/tests/integration/orders_test.go` | passing |
| UC-ORD-002 | 有效报价 | 同 Idempotency-Key 重复/异体提交 | 同键同体返回同一订单不重复预占；异体冲突 | `orders_test.go` | passing |
| UC-ORD-003 | 库存 1，4 并发 | 并发下单 | 仅 1 个 201，其余 409 STOCK_UNAVAILABLE | `orders_test.go` | passing |
| UC-ORD-004 | 超时未支付订单 | 回拨时间后运行 Worker | 自动取消、释放预占、写流水、可审计 | `orders_test.go` | passing |
| UC-ORD-005 | Outbox pending + 故障 Webhook | Dispatcher 首次失败后恢复重试 | 不丢事件，可重试送达 | `orders_test.go` | passing |
| UC-PAY-001～005 | 待支付订单/支付意图 | 合法/重复/伪造/迟到回调、重复创建支付意图 | 入账、幂等、拒绝并审计、超时补偿、支付单复用 | `niceshoply/api/tests/integration/payment_test.go` | passing |
| UC-RF-001～004 | 待支付/已支付订单 | 未支付取消、全额/部分退款、网关失败重试 | 状态、库存、分摊、幂等与不超额正确 | `niceshoply/api/tests/integration/refund_test.go` | passing |

> 具体测试函数名以 `docs/spec/traceability.yaml` 为准；`make traceability` 校验映射。

## 11. 测试与证据

- 单元测试：`api/internal/orders/domain/state_test.go`、`api/internal/payment/domain/state_test.go`、`api/internal/inventory/domain/domain_test.go` 等。
- 集成测试：`api/tests/integration/orders_test.go`、`payment_test.go`、`refund_test.go` 等（35 个集成测试函数，需 PostgreSQL；`make test-integration`）。
- 契约/E2E：契约类型由 `contracts/openapi` 生成；浏览器 E2E 尚未建立（DEBT-M1-006）。
- 手动验证：M1 冒烟脚本 66 项 PASS（见 `niceshoply-shared/docs/ai/evidence/M1.md`）。
- 命令：`make test-unit`、`make test-integration`、`make verify`；规格追踪在共享仓库 `make traceability`。

## 12. 指标与告警

- 业务指标：下单量/成功率、支付成功率、超时取消量、退款量与失败率。
- 技术指标：OTel Trace/Metrics（HTTP 请求、DB 延迟）、`/metrics` Prometheus 端点；Outbox pending/dead 数量、Webhook 投递失败与 DLQ。
- 审计日志：订单/支付/退款/发货/回调拒绝均写 `platform.audit_logs`（含 `request_id`、`ip`）。
- 告警条件：Outbox `dead` 增长、Webhook 连续失败、支付回调验签失败激增、超时补偿任务持续失败。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| 订单/支付/退款邮件通知未实现（REQ-NICESHOPLY-051，DEBT-M1-007） | notification | 0.2.0 |
| 真实网关主动查单对账（DEBT-M1-002） | payment | 0.3.0 |
| 退货/售后单与精确库存回补（DEBT-M1-004） | orders | 0.3.0 |
| 浏览器 E2E 覆盖交易链路（DEBT-M1-006） | frontend/platform | 0.2.0 |
