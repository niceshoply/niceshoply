# 功能规格：邮件通知（notification）

- 需求 ID：`REQ-NICESHOPLY-051`
- 所属系统/产品目录：niceshoply / `niceshoply/`
- 状态：In Progress
- 版本：v0.1
- 负责人/评审人：W1（待 lead 评审）
- 关联契约：`niceshoply-shared/contracts/events/niceshoply-events-v1.yaml`
- 关联 ADR/RFC/TASK：ADR-012（租户隔离/唯一约束）、ADR-021（基础设施基线分阶段）、DEBT-M1-007

## 1. 背景与目标

- 用户/业务问题：下单、支付、发货、退款等关键节点目前只产生 Outbox 事件，未向顾客发送邮件通知；`DEBT-M1-007` 要求补齐通知能力。
- 本功能目标：以 `api/internal/notification` 模块消费 Outbox 业务事件，渲染邮件模板、通过 SMTP 发送并记录通知，接入 Worker 周期消费；幂等去重、租户隔离、失败重试。
- 成功度量（可观察）：对 `order.created / order.paid / order.fulfillment_shipped / refund.succeeded` 四类事件，`notification.notifications` 状态机正确推进，重复消费不重发，发送失败按上限重试。

## 2. 非目标

- 不做短信/推送/站内信等其它渠道（当前仅 `email`）。
- 不管理用户订阅偏好、不提供退订/取消订阅（后续需求）。
- 不负责渲染 HTML 富文本邮件（当前仅 `text/plain; charset=UTF-8`）。
- 不修改、不删除、不更新 `platform.outbox`（其状态由 `webhook.Dispatcher` 管理）。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 系统 Worker | 消费 Outbox 事件并发送通知 | 无用户交互 |
| 顾客 | 接收邮件通知 | 无法直接触发/关闭（当前版本） |

权限点/scope：无对外 API；模块内部由 Worker 以系统上下文执行。

## 4. 用户流程与交互

1. 前置条件：业务模块（orders/payment）在各自事务内已写入 Outbox 事件。
2. 主流程：Worker 周期调用 `ProcessOnce` → 只读查询本租户、目标事件类型且尚未生成通知记录的 Outbox 行 → 解析订单邮箱 → 渲染模板 → SMTP 发送 → 写 `notification.notifications`。
3. 分支/异常流程：无收件人 → `skipped`；SMTP 未配置 → 整体跳过；发送失败未达上限 → `pending` 待重试；达到上限 → `failed`。
4. 空态/错误态/加载态/无权限态（前端适用）：不适用（无前端）。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | 只消费 `order.created / order.paid / order.fulfillment_shipped / refund.succeeded` 四类事件 | contracts/events |
| R-002 | 事件去重键 `dedupe_key = <event_id>:<template_key>`，唯一约束 `(tenant_id, dedupe_key)` | ADR-012 |
| R-003 | 收件人取 `orders.orders.email`（按 `tenant_id + order_id` 只读解析）；无邮箱 → `skipped` | 任务卡 W1 |
| R-004 | SMTP 未配置（`SMTP_HOST` 为空）→ 不报错、不写通知记录，直接跳过 | 任务卡 W1 |
| R-005 | 发送失败 `attempts+1` 并记录 `last_error`；`attempts < MaxAttempts(3)` 保持 `pending` 重试；达上限 → `failed` | 任务卡 W1 |
| R-006 | 邮件正文用 `html/template` 转义用户数据，主题去除 CR/LF 防头注入；不拼接原始 HTML | 任务卡 W1 |

## 6. 状态机与生命周期

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| （无记录） | 吞入事件，收件人解析成功 | pending | 插入通知记录（attempts=0），立即发送 |
| （无记录） | 吞入事件，无收件人 | skipped | 插入记录，recipient 为空 |
| pending | 发送成功 | sent | `sent_at` 记录、`attempts+1`、`last_error=NULL` |
| pending | 发送失败且 `attempts < MaxAttempts` | pending | `attempts+1`、记录 `last_error`，下轮重试 |
| pending | 发送失败且 `attempts >= MaxAttempts` | failed | `attempts+1`、记录 `last_error`，不再重试 |

## 7. 数据模型

- 新增实体：`notification.notifications`（schema `notification`）。
  - 必含 `tenant_id UUID NOT NULL`，主键 `(tenant_id, id)`，唯一约束首列 `tenant_id`（ADR-012）。
  - 字段：`id / tenant_id / channel('email') / template_key / recipient / subject / body_text / status(pending|sent|failed|skipped) / attempts / last_error / provider_message_id / source_event_id / source_event_type / dedupe_key / created_at / updated_at / sent_at`。
  - 索引：`(tenant_id, status)`、`(tenant_id, source_event_id)`。
- 数据所有权/模块归属：`notification` schema 归属 notification 模块。
- 迁移/兼容要求：新增迁移 `api/migrations/20270101000012_notification_init.sql`（文件名 `^\d{14}_notification_init.sql$`，`-- owner: notification` + `-- spec:` 头），只操作本模块 schema，无业务 DML。
- 审计/保留/隐私要求：通知含收件人邮箱与正文，属用户数据，保留与删除策略待确认（见「未解决问题」）。
- 扩展数据是否走 Extension Data API：否。
- Feature Flag：无。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| Event（消费） | order.created | v1 | 订单确认邮件（total） |
| Event（消费） | order.paid | v1 | 支付成功邮件（paid_amount） |
| Event（消费） | order.fulfillment_shipped | v1 | 已发货邮件（carrier/tracking_number） |
| Event（消费） | refund.succeeded | v1 | 退款成功邮件（amount） |

错误码：模块不对外暴露错误；`ProcessOnce` 内部错误向上返回给 Worker 记录日志。

## 9. 边界与失败处理

- 幂等/并发：`dedupe_key` 唯一 + `ON CONFLICT (tenant_id, dedupe_key) DO NOTHING` + `NOT EXISTS` 过滤；仅当 INSERT 的 `RowsAffected()==1`（本轮真正创建记录）才发送，并发/重入不重发。
- 超时/重试/补偿/对账：SMTP 连接带超时（默认 5s）；发送失败按 `MaxAttempts` 重试，达上限进入 `failed`；`ProcessOnce` 先重试上轮 `pending`、再吞入新事件，本轮首次失败的通知留待下轮重试。
- 降级：SMTP 未配置时整体跳过，不影响 Worker 其它任务；单个事件收件人解析失败（`OrderEmail` 出错）或渲染失败时记录日志并仅跳过该事件，不阻塞同批其它事件；数据库/写入错误则返回错误。
- 安全/越权/输入校验：正文 HTML 转义、主题/地址去除 CR/LF；收件人由 orders 只读方法按租户解析。
- 依赖系统故障：SMTP 不可达 → 重试至上限；数据库错误 → 本轮返回错误，由 Worker 下一轮重试。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态 |
|---|---|---|---|---|---|
| UC-NOTIF-001 | 下单成功产生 order.created | ProcessOnce 消费 | 收到订单确认邮件；记录 sent 且 tenant_id 正确 | niceshoply/api/tests/integration/notification_test.go#TestNotificationOrderConfirmationEmail | passing |
| UC-NOTIF-002 | 支付成功产生 order.paid | 再次 ProcessOnce | 不重发（幂等） | niceshoply/api/tests/integration/notification_test.go#TestNotificationPaymentConfirmationIdempotent | passing |
| UC-NOTIF-003 | 发货/退款成功 | ProcessOnce 消费 | 已发货邮件含运单号；退款邮件 | niceshoply/api/tests/integration/notification_test.go#TestNotificationShipmentAndRefundEmails | passing |
| UC-NOTIF-004 | 发送失败/无收件人/SMTP 禁用 | 连续 ProcessOnce | 重试至 sent；skipped；不报错；收件人解析出错不阻塞同批、dedupe 冲突不重发 | niceshoply/api/tests/integration/notification_test.go#TestNotificationRetryAndSkip、#TestNotificationIngestRobustness | passing |
| UC-NOTIF-005 | 租户 A 已发通知 | 以租户 B 上下文 ProcessOnce | 不串数据 | niceshoply/api/tests/integration/notification_test.go#TestNotificationTenantIsolation | passing |

## 11. 测试与证据

- 单元测试：`api/internal/notification/app/*_test.go`（金额格式化、模板转义、未知事件、状态机、默认配置）。
- 集成/契约/E2E：`api/tests/integration/notification_test.go`（假 SMTP 服务器 + 下单/支付/发货/退款全链路）。
- 命令：`& .agents\verify-api.ps1 -Database niceshoply_w1 -Integration`、`& .agents\verify-arch.ps1`。

## 12. 指标与告警

- 业务指标：各模板发送成功/失败/跳过计数（`Result.Sent/Skipped/Failed`）。
- 技术指标：`failed` 通知数量、`last_error` 分布。
- 审计日志：发送行为暂不写 `platform.audit_logs`（通知属系统行为，非用户操作）。
- 告警条件：`failed` 通知持续增长（后续接入监控）。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| 通知记录（含邮箱/正文）的保留与删除策略 | lead | 待定 |
| 是否需写审计日志记录发送行为 | lead | 待定 |
| 邮件发件人名称（仅地址 `SMTP_FROM`，无 display name） | lead | 待定 |
