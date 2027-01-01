# 功能规格：邮件通知（notification）

- 需求 ID：`REQ-NICESHOPLY-051`
- 所属系统/产品目录：niceshoply / `niceshoply/`
- 状态：In Progress（W51 补齐发送审计与保留清理，待 lead 合并 traceability）
- 版本：v0.2（W51：发送终态审计 + 保留清理）
- 负责人/评审人：W1（实现）/ W51（审计与保留）/ lead（评审）
- 关联契约：`niceshoply-shared/contracts/events/niceshoply-events-v1.yaml`
- 关联 ADR/RFC/TASK：ADR-012（租户隔离/唯一约束）、ADR-021（基础设施基线分阶段）、DEBT-M1-007（已关闭）、DEBT-M2-005（审计/保留部分已落地，Asynq 队列仍待评审）

## 1. 背景与目标

- 用户/业务问题：下单、支付、发货、退款等关键节点目前只产生 Outbox 事件，未向顾客发送邮件通知；`DEBT-M1-007` 要求补齐通知能力。
- 本功能目标：以 `api/internal/notification` 模块消费 Outbox 业务事件，渲染邮件模板、通过 SMTP 发送并记录通知，接入 Worker 周期消费；幂等去重、租户隔离、失败重试；发送终态写 `platform.audit_logs`，并按 `NOTIFICATION_RETENTION_DAYS` 分批清理过期的终态通知记录（W51 / DEBT-M2-005）。
- 成功度量（可观察）：对 `order.created / order.paid / order.fulfillment_shipped / refund.succeeded` 四类事件，`notification.notifications` 状态机正确推进，重复消费不重发，发送失败按上限重试；终态（sent/failed/skipped）产生 `notification.sent/failed/skipped` 审计（不含 PII）；超过保留期的终态记录被 Worker 清理且 pending 永不删除。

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
| R-007 | 发送终态审计（W51 / DEBT-M2-005）：`sent` / `failed` / `skipped` 终态写 `platform.audit_logs`——`actor_type=system`（`audit.ActorSystem`）、`resource_type=notification`、`resource_id`=通知 id、action 为 `notification.sent` / `notification.failed` / `notification.skipped`；`after_summary` 仅含 `template_key` / `event_id`（= `source_event_id`）/ `attempts`（failed 附 `error` 摘要、skipped 附 `reason=no_recipient`），**不含收件人邮箱、主题、正文等 PII**；`pending`（待重试）非终态不写审计；终态状态更新与审计写入同一事务提交 | `internal/notification/app/service.go#writeAudit/sendAndRecord/ingestOne`、`platform/audit` |
| R-008 | 保留清理（W51 / DEBT-M2-005）：`NOTIFICATION_RETENTION_DAYS`（默认 90 天；`<=0` 表示**禁用清理**）→ `Config.NotificationRetentionDays` → `Service.RetentionDays`；`Service.CleanupExpired(ctx)` 只删除当前租户（`tenant.FromContext(ctx)`，ADR-012）`updated_at`（进入终态的时间）早于 `now - RetentionDays*24h` 的终态记录（`sent/failed/skipped`），**永不删除 `pending`**；每批 500 行（`Service.RetentionBatch` 可覆盖，<=0 回退 500）、单轮最多 100 批（50,000 行），可重复调用（幂等）；`worker.Worker.RunOnce` 在 `ProcessOnce` 之后调用 `CleanupExpired`，删除计数进入 `Result.NotificationsCleaned` 与日志字段 `notifications_cleaned`（与 SMTP 是否配置无关） | `internal/notification/app/service.go#CleanupExpired`、`internal/worker/worker.go` |
| R-009 | 审计错误摘要：`error` 取发送错误文本，折叠换行/连续空白并按 rune 截断至 200 字符；`pending` 重试沿用 `last_error` 原文（不变） | `errorSummary` |

## 6. 状态机与生命周期

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| （无记录） | 吞入事件，收件人解析成功 | pending | 插入通知记录（attempts=0），立即发送 |
| （无记录） | 吞入事件，无收件人 | skipped | 插入记录，recipient 为空；写审计 `notification.skipped`（after 含 `reason=no_recipient`，同事务） |
| pending | 发送成功 | sent | `sent_at` 记录、`attempts+1`、`last_error=NULL`；写审计 `notification.sent`（同事务） |
| pending | 发送失败且 `attempts < MaxAttempts` | pending | `attempts+1`、记录 `last_error`，下轮重试；非终态不写审计 |
| pending | 发送失败且 `attempts >= MaxAttempts` | failed | `attempts+1`、记录 `last_error`，不再重试；写审计 `notification.failed`（含 `error` 摘要，同事务） |
| sent / failed / skipped | `CleanupExpired` 且 `updated_at < now - RetentionDays*24h` | （删除） | 仅当前租户；`RetentionDays<=0` 禁用；分批删除、幂等 |

## 7. 数据模型

- 新增实体：`notification.notifications`（schema `notification`）。
  - 必含 `tenant_id UUID NOT NULL`，主键 `(tenant_id, id)`，唯一约束首列 `tenant_id`（ADR-012）。
  - 字段：`id / tenant_id / channel('email') / template_key / recipient / subject / body_text / status(pending|sent|failed|skipped) / attempts / last_error / provider_message_id / source_event_id / source_event_type / dedupe_key / created_at / updated_at / sent_at`。
  - 索引：`(tenant_id, status)`、`(tenant_id, source_event_id)`。
- 数据所有权/模块归属：`notification` schema 归属 notification 模块。
- 迁移/兼容要求：新增迁移 `api/migrations/20270101000012_notification_init.sql`（文件名 `^\d{14}_notification_init.sql$`，`-- owner: notification` + `-- spec:` 头），只操作本模块 schema，无业务 DML。
- 审计/保留/隐私要求：
  - 发送终态审计写入 `platform.audit_logs`（`actor_type=system`，`resource_type=notification`，`resource_id=通知 id`）；`after_summary` 仅含 `template_key/event_id/attempts`（failed 附 `error` 摘要、skipped 附 `reason`），**不含邮箱/主题/正文**（R-007）。
  - 保留清理：`NOTIFICATION_RETENTION_DAYS`（默认 90；`<=0` 禁用）删除过期的终态通知（含邮箱/正文的用户数据）；`pending` 未终态不删除（R-008）。通知记录仍含收件人邮箱与正文，属用户数据，保留期由运营通过该 env 配置。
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

- 幂等/并发：`dedupe_key` 唯一 + `ON CONFLICT (tenant_id, dedupe_key) DO NOTHING` + `NOT EXISTS` 过滤；仅当 INSERT 的 `RowsAffected()==1`（本轮真正创建记录）才发送/写审计，并发/重入不重发、不重复写审计。
- 审计写入：SMTP 发送在事务外执行；终态的 `UPDATE notification.notifications` 与 `audit.Write` 在同一 `InTx` 事务提交（审计失败回滚状态更新，由下一轮重试）；`skipped` 的 INSERT 与审计同事务。审计行 `tenant_id` 为事件租户，`actor_id`/`request_id`/`ip` 为空。
- 超时/重试/补偿/对账：SMTP 连接带超时（默认 5s）；发送失败按 `MaxAttempts` 重试，达上限进入 `failed`；`ProcessOnce` 先重试上轮 `pending`、再吞入新事件，本轮首次失败的通知留待下轮重试。
- 保留清理：`CleanupExpired` 在 `ProcessOnce` 之后由 `worker.Worker.RunOnce` 调用；`RetentionDays<=0` 直接返回 0 不访问数据库；单批 `LIMIT` + 循环至不足一批（或达 100 批上限），中途失败返回已删除计数与错误，Worker 下一轮重试（幂等）。清理按上下文租户（`tenant.FromContext`，默认 `DEFAULT_TENANT_ID`）过滤，不做跨租户删除（ADR-012）；多租户部署需以各租户上下文分别调用。
- 降级：SMTP 未配置时 `ProcessOnce` 整体跳过（保留清理仍执行），不影响 Worker 其它任务；单个事件收件人解析失败（`OrderEmail` 出错）或渲染失败时记录日志并仅跳过该事件，不阻塞同批其它事件；数据库/写入错误则返回错误。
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
| UC-NOTIF-006 | 终态 sent/failed/skipped 与 pending；存在超期终态/pending/保留期内/其它租户记录 | ProcessOnce 推进终态；CleanupExpired（禁用/启用/分批/重复/其它租户上下文）；worker.RunOnce | 终态写 `notification.sent/failed/skipped` 审计（system、无 PII）、pending 不写审计；只删当前租户超期终态、保留 pending/保留期内/其它租户；<=0 禁用；Result.NotificationsCleaned 与日志 `notifications_cleaned` | niceshoply/api/tests/integration/notification_w51_test.go#TestNotificationAuditTrail、#TestNotificationRetentionCleanup、niceshoply/api/internal/notification/app/service_w51_test.go、niceshoply/api/internal/platform/config/config_w51_test.go#TestLoadNotificationRetentionDays | passing |

## 11. 测试与证据

- 单元测试：`api/internal/notification/app/service_test.go`（金额格式化、模板转义、未知事件、状态机、默认配置）；`api/internal/notification/app/service_w51_test.go`（审计 action 映射、错误摘要折叠/截断、保留默认值与 `<=0` 禁用）；`api/internal/platform/config/config_w51_test.go#TestLoadNotificationRetentionDays`（`NOTIFICATION_RETENTION_DAYS` 默认 90 / <=0 禁用 / 非法回退默认）。
- 集成/契约/E2E：`api/tests/integration/notification_test.go`（假 SMTP 服务器 + 下单/支付/发货/退款全链路）；`api/tests/integration/notification_w51_test.go`（`TestNotificationAuditTrail`：sent/failed/skipped 审计 + pending 不写审计 + 审计不含 PII；`TestNotificationRetentionCleanup`：真实 DB 保留清理/禁用/分批/幂等/租户隔离/worker.RunOnce 计数与日志字段）。
- 命令：`powershell -NoProfile -ExecutionPolicy Bypass -File .agents/verify-api.ps1 -Database niceshoply_w51 -Integration -TestRun 'Notification|Market|NetworkConnector'`、`& .agents\verify-arch.ps1`。

## 12. 指标与告警

- 业务指标：各模板发送成功/失败/跳过计数（`Result.Sent/Skipped/Failed`）；Worker 日志 `notifications_processed` 字段 `notifications_sent / notifications_skipped / notifications_failed / notifications_cleaned / notification_retention_days`（仅当本轮有计数时输出）。
- 技术指标：`failed` 通知数量、`last_error` 分布。
- 审计日志：发送终态写 `platform.audit_logs`——`notification.sent` / `notification.failed` / `notification.skipped`（`actor_type=system`、`resource_type=notification`、`resource_id=通知 id`；after 仅含 `template_key/event_id/attempts` 与 `error` 摘要 / `reason`，不含 PII）。
- 告警条件：`failed` 通知持续增长（后续接入监控）。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| 通知发送仍随 PG Outbox 轮询（未接 Asynq 任务队列，ADR-021 d 项待评审）→ DEBT-M2-005 剩余部分 | lead | 0.3.0 |
| 邮件发件人名称（仅地址 `SMTP_FROM`，无 display name） | lead | 待定 |

## 14. 配置（env，W51）

| 变量 | 默认 | 说明 | 位置 |
|---|---|---|---|
| `NOTIFICATION_RETENTION_DAYS` | `90` | 终态通知记录（sent/failed/skipped）保留天数；`<=0` 表示**禁用清理**（worker 跳过 `CleanupExpired`，不删除任何记录）；非整数字符串按既有 `envInt` 风格回退默认 90 | `config.Config.NotificationRetentionDays` → `notification/app.Service.RetentionDays`（`server.go` 装配） |
