# 领域规则：订单（Orders）

> 来源：`../niceshoply-shared/docs/01-产品与领域/02-核心领域模型与业务规则.md`、`03-核心数据流与状态机.md` 对应章节；实现参照 `api/internal/orders/domain/state.go`、`api/internal/orders/app/`、`api/internal/payment/domain/state.go`。
> 规格卡/ADR 引用：REQ-NICESHOPLY-032/033/036/037/040/052；UC-ORD-001～005、UC-PAY-001～005、UC-RF-001～004；ADR-012（tenant_id）、ADR-017（可执行规格）。

## 1. 聚合与不变量

- **Order（订单聚合根）**：归属单一会员（`customer_id`）与租户（`tenant_id`）；包含订单项快照（商品/SKU 名称、属性、单价、数量、行小计）、金额汇总（商品小计、优惠、运费、税费、总额，均为最小货币单位整数 + 币种）、收货地址快照、支付/履约/退款汇总状态。
- **快照不可变**：下单时把购物车与报价结果快照进订单项与地址，后续商品改名/改价/下架不影响历史订单展示与金额。
- **金额不变量**：
  - `order_total_minor = items_subtotal_minor - discount_minor + shipping_minor + tax_minor`，全部为非负整数，单一币种（与报价 `pricing_version` 一致）。
  - 支付回调金额/币种必须与订单一致，否则拒绝且不改变状态（UC-PAY-003）。
  - 累计退款（成功 + 处理中 + 本次）不得超过订单总额（`payment/domain.CheckRefundable`，UC-RF-003）。
- **库存不变量**：下单时原子预占（`on_hand - reserved` 不可为负，防超卖，UC-ORD-003）；支付成功提交预占；未支付取消/超时释放预占；退款成功按需回补（restock）。预占状态：`reserved → committed | released`（`inventory/domain`）。
- **订单主状态严格 6 值**：不含任何“退款态”；退款进度记录在 `refund_status` 与 `payment_status`，不回写订单主状态。
- **租户隔离**：所有订单/订单项/状态历史/支付单/退款单/发货单表均含 `tenant_id`，唯一约束/索引首列 `tenant_id`；跨会员访问一律 404（不泄露存在性，UC-AUTH-003）。

## 2. 状态机

### 2.1 订单主状态（`order_status`）

| 当前状态 | 动作 | 目标状态 | 约束 |
|---|---|---|---|
| `pending_payment` | 支付成功入账 `MarkPaid` | `paid` | 金额/币种匹配；提交库存预占；写 `order.paid` |
| `pending_payment` | 会员/管理员取消 `CancelOrder` | `cancelled` | 仅待支付可取消；释放预占并写库存流水；幂等 |
| `pending_payment` | Worker 超时过期 `ExpireOrders` | `cancelled` | 默认 30 分钟 TTL；释放预占；写状态历史/Outbox |
| `paid` | 后台发货 `Ship` | `processing`（部分发货）或 `fulfilled`（全部发货） | 仅已支付/处理中可发货；订单项可部分发货 |
| `processing` | 后台继续发货 `Ship` | `fulfilled`（全部项已发货） | `NextFulfillmentStatus` 计算 |
| `fulfilled` | 会员确认收货 `ConfirmReceipt` | `completed` | 仅已履约可确认 |

说明：`paid → fulfilled` 允许一次性全部发货时跳过 `processing`；主状态迁移由 `domain.CanTransitionOrder` 强制。

### 2.2 支付状态（`payment_status`）

`unpaid → pending → succeeded | failed | expired`；`succeeded → partially_refunded → refunded`（`CanTransitionPaymentStatus`）。
支付失败/过期后订单仍为 `pending_payment`，可由会员重新发起支付（复用/新建支付单规则见 §3）或等待超时取消。

### 2.3 履约状态（`fulfillment_status`）

`unfulfilled → partially_fulfilled → fulfilled`，按“已发货订单项数 / 总订单项数”计算（`NextFulfillmentStatus`）。

### 2.4 退款汇总状态（`refund_status`）

`none → requested → processing → partially_refunded → refunded`；失败时在无其他处理中退款单的情况下为 `failed`（不误标为已退款，UC-RF-004）。

### 2.5 支付单与退款单内部状态

- 支付单（`payment/domain`）：`created → pending → succeeded | failed | expired`；`created → failed | expired`。
- 退款单（`payment/domain`）：`requested → processing → succeeded | failed`；`requested → rejected | succeeded | failed`。沙箱网关同步处理，失败时记录 `failure_reason`，以新幂等键可重试。

## 3. 幂等与并发

- **下单幂等**：`POST /api/v1/orders` 必须携带 `Idempotency-Key`；`platform.idempotency_keys` 以 `(tenant_id, scope, idempotency_key)` 唯一约束记录请求哈希与响应；同键同体重放返回同一订单且不重复预占，同键异体返回冲突（UC-ORD-002）。
- **库存并发**：预占/提交/释放均使用数据库原子条件更新 + 唯一约束 + 不可变库存流水；并发抢购最后一件仅一个请求成功（UC-ORD-003）。
- **回调幂等**：支付回调事件按 `(tenant_id, provider, event_id)` 唯一去重；重复回调返回 `duplicate=true` 且无副作用；伪造签名/超窗时间戳（±300s）/金额币种不匹配/未知订单被拒绝并写安全审计（UC-PAY-001～003）。
- **支付意图复用**：同一订单存在 `created/pending` 支付单时复用，不产生多个有效支付单（UC-PAY-005）。
- **退款幂等**：`Idempotency-Key` + 金额上限校验；超额或非法金额拒绝（UC-RF-003）。
- **超时补偿**：Worker 周期执行 `ExpireOrders`（取消超时未支付订单并释放预占）与 `ExpirePendingPayments`（把已取消/超时订单关联的待支付支付单标记 `expired`），迟到成功回调按终态幂等/拒绝规则处理（UC-PAY-004）。

## 4. 事件（Outbox）

订单/支付/退款/履约在本地事务内写入 `platform.outbox`（PG 表 + Worker 轮询投递，退避重试与 DLQ，ADR-021），事件清单见 `contracts/events/niceshoply-events-v1.yaml`：

- 订单：`order.created`、`order.paid`、`order.cancelled`、`order.shipped`、`order.completed`（及状态历史驱动的事件）；
- 支付：`payment.succeeded`、`payment.failed`、`payment.expired`；
- 退款：`refund.requested`、`refund.succeeded`、`refund.failed`。

事件信封携带 `tenant_id`，投递采用签名 v1、退避重试、`dead` DLQ 与重放；订单事务提交后即使 Worker/Webhook 失败也不丢事件（UC-ORD-005）。

## 5. 租户（`tenant_id`）规则

- 所有查询/更新/唯一约束/库存流水/Outbox/审计/幂等键均带 `tenant_id`（首期单租户常量 `00000000-0000-7000-8000-000000000000`，ADR-012）。
- 对外 API 不暴露/不接受 `tenant_id`；跨租户资源不可见。
- 缓存/对象存储 key 前缀 `t:{tenant_id}:`、`t/{tenant_id}/` 为约定，运行时代码在 0.2.0 接入 Redis/对象存储时落地（DEBT-M1-003、ADR-021）。

## 6. 已知缺口（0.2.0 补齐）

- 订单确认/支付成功/发货/退款等业务邮件通知未实现（REQ-NICESHOPLY-051，DEBT-M1-007）。
- 退款回补库存按金额占比向下取整近似，无退货单模型（DEBT-M1-004）。
- 真实网关主动查单未实现，仅本地超时补偿（DEBT-M1-002）。
