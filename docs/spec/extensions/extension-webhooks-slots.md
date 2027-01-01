# 功能规格：扩展 Webhook 订阅生命周期与 Admin Slot（Slot Session / Admin Slots 查询）

- 需求 ID：`REQ-NICESHOPLY-052`（Webhook 事件与投递）、`REQ-NICESHOPLY-053`（扩展宿主与插件生态）、`REQ-NICESHOPLY-060`（数据面复用）
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：In Progress（M2-01b 实现完成并通过自动化验证，待 lead 合并 traceability 后转 Verified）
- 版本：v0.2（M2-01b；W22 补齐升级/回滚触发的订阅与 slot session 同步，见 R-003/R-004/R-015；W40 补齐 `POST /api/ext/v1/theme-block-session` 与 Manifest `themeExtensions[]` 解析/语义校验/撤销，见 R-016/R-017）
- 负责人/评审人：W13（实现，续接 W6）/ W22（升级/回滚集成修复）/ W40（Theme Block session）/ lead（评审）
- 关联契约：`niceshoply-admin-v1.yaml`（1.0.0，新增 `adminListAdminSlots`、`adminListExtensionWebhooks` 端点与 `AdminSlot` / `AdminSlotList` / `ExtensionWebhook` / `ExtensionWebhookList` schema）、`niceshoply-extension-api-v1.yaml`（1.0.0，冻结未改；本波实现其中已定义的 `POST /api/ext/v1/slot-session`，W40 实现 `POST /api/ext/v1/theme-block-session`（无 security，公开端点）与 `ThemeBlockSessionRequest` / `ThemeBlockSession` schema）、`contracts/manifests/plugin.schema.json`（schemaVersion `"1"`，未改；`themeExtensions[]` 声明）、`contracts/events/niceshoply-events-v1.yaml`（事件白名单）
- 关联 ADR/RFC/TASK：ADR-012（tenant_id）、ADR-013（扩展三层模型）、ADR-016（Webhook 签名/重试/DLQ）、RFC-2027-004（`niceshoply-shared/contracts/rfcs/RFC-2027-004-extension-webhooks-admin-slots.md`）、TASK-M2-01（波次 2 / M2-01b、波次 4 / W40）；规范 `01-产品与领域/05-主题模板DSL与主题包规范.md` §11 Theme App Extension、`REQ-NICESHOPLY-061`

## 1. 背景与目标

- 用户/业务问题：M2-01a 只实现了扩展宿主安装/授权/数据面；Remote App 仍无法订阅平台事件（Webhook），后台也无法在不共享后台 Cookie 的前提下为扩展 iframe 提供短期凭证与入口。
- 本功能目标：
  1. Remote 类型扩展启用时按 `manifest.webhooks[]` 创建/激活 `platform.webhook_subscriptions` 订阅（`source='extension'`，绑定 `installation_id`/`plugin_id`，独立随机 secret，`url = TrimRight(runtime.entry,"/") + path`），禁用/卸载时停用并取消未完成投递，重新启用时复用订阅行并轮换 secret；投递复用 M1 Dispatcher 的签名（`v1=` HMAC-SHA256）、±300s 防重放窗口、重试退避、DLQ 与管理端重放。
  2. 补全 Manifest `webhooks[]` / `adminUi[]` 语义校验（capability 关联、事件白名单、eventVersion=1、安全 path、slot 枚举、https entry、仅 remote 可声明）。
  3. 按冻结契约实现 `POST /api/ext/v1/slot-session`（管理员 JWT + `extensions:manage`，TTL 300s，scope `admin:slot`，DB 仅存 SHA-256 hash）。
  4. 新增 `GET /api/admin/v1/admin-slots`（为后台 iframe 宿主返回 enabled 且声明该 slot 的扩展条目、`entry_url` 与现场签发的短期 session token）与 `GET /api/admin/v1/extensions/{installationId}/webhooks`（订阅摘要，不返回 secret）。
  5. （W40）按冻结契约实现 `POST /api/ext/v1/theme-block-session`（契约无 security，公开端点，由 Storefront 服务端在渲染 `app-block` iframe 时调用；TTL 300s，scope `theme_ext`，DB 仅存 SHA-256 hash）；解析并校验 Manifest `themeExtensions[]`（`ThemeExtensionSpec` / `Manifest.ThemeBlock`）；禁用/卸载/升级降级/回滚到非 enabled 时与 slot session 同点撤销 `extension.theme_block_sessions`，同 `plugin_id` 重装清空旧行。
- 成功度量（可观察）：`api/internal/extension/domain/webhooks_slots_test.go` 4 个单测、`api/internal/extension/domain/theme_extensions_test.go` 2 个单测与 `api/tests/integration/extension_remote_e2e_test.go` 3 个集成用例、`api/tests/integration/extension_theme_block_session_test.go` 1 个集成用例通过；`verify-api.ps1 -Database niceshoply_w13 -Integration`（W40：`-Database niceshoply_w40a -TestRun 'TestExtensionThemeBlockSession'`）、`verify-arch.ps1` 通过；`gofmt -l .` 无输出。

## 2. 非目标

本轮明确不实现（后续波次另发 RFC）：

- Admin 后台 iframe 宿主页面/组件（调用 `admin-slots`、`postMessage` 下发 session token、iframe sandbox/CSP 配置）。
- 扩展后端校验 `admin:slot` session token 的 API（按 hash 查 `extension.slot_sessions` 并核对 installation/slot/resource/过期/撤销）——本波只签发与落库，校验端点随 iframe 宿主波次补充。
- 商户手工 Webhook 订阅管理 UI / 自动取消商户订阅的 pending 投递；Webhook 投递 payload 格式、签名算法、重试退避、DLQ/重放语义变更。
- 升级/回滚已由 W22 补齐（见 R-015 与 `package-management.md` §5.1）；W40 已补齐 `POST /api/ext/v1/theme-block-session` 与 `themeExtensions[]` 语义校验，但仍不实现主题渲染端 `app-block` iframe 宿主、扩展后端校验 `theme_ext` session token 的 API（仅签发与落库 hash）与区块设置 schema 运行时校验；仍不改变投递 payload 格式、签名算法、重试退避、DLQ/重放语义，也不实现扩展市场分发/签名校验、对象存储、Sidecar/WASM。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 管理员（`extensions:manage` / super_admin） | 调用 `POST /api/ext/v1/slot-session` 为已启用且声明该 slot 的扩展签发 `admin:slot` session；调用 `GET /api/admin/v1/admin-slots` 列出 Slot 并现场签发 token；调用 `GET /api/admin/v1/extensions/{id}/webhooks` 查看订阅摘要；启用/禁用/卸载扩展触发 Webhook 订阅同步 | 查看 secret（任何接口都不返回）；使用扩展 access token 调用 slot-session；管理其它租户的 installation（跨租户 404） |
| 管理员（`extensions:install`、无 `extensions:manage`） | 安装扩展、批准 OAuth authorize | slot-session / admin-slots / webhooks 摘要（403 `AUTH_FORBIDDEN`） |
| 扩展（Remote App，Bearer access token `nat_...`） | 用 OAuth token 调用已授权的数据 API（如 KV）；接收平台 Webhook（用订阅 secret 验签） | 调用 `POST /api/ext/v1/slot-session`（管理员中间件拒绝 `nsat_` 令牌 → 401）；读取订阅 secret |
| 后台 iframe（由后台通过 `postMessage` 收到 `session_token`） | （后续波次）凭 `admin:slot` session token 访问扩展自身后端；**不共享后台 Cookie** | 访问后台管理 API |
| Storefront 服务端（公开端点 `POST /api/ext/v1/theme-block-session`，无 Authorization） | 为当前租户已启用、`manifest.themeExtensions` 声明该区块且已获授 `theme:extension` 的 remote 扩展签发 `theme_ext` session（TTL 300s）；iframe 通过 `postMessage` 获取 token | 为未启用/未声明区块/未授权扩展签发；读取既有 session 明文（仅存 hash）；调用管理员端点 |
| 未认证/伪造/扩展令牌调用管理员端点 | — | 401 `AUTH_UNAUTHENTICATED` |

权限点/scope：

- 复用既有管理端权限常量 `extensions:manage`（`domain.PermExtensionManage` / `identity/domain`）。
- 扩展 scope/capability：`webhooks:subscribe`（声明 `webhooks[]` 必需）、`admin:slot`（声明 `adminUi[]`、签发/列出 slot session 必需）；均在 `domain.AllowedCapabilities` 白名单内。
- 事件白名单（15 个 topic，`contracts/events/niceshoply-events-v1.yaml`）：`order.created`、`order.paid`、`order.cancelled`、`order.completed`、`order.fulfillment_shipped`、`payment.succeeded`、`payment.failed`、`refund.succeeded`、`product.changed`、`product.unpublished`、`slug.changed`、`plugin.installed`、`plugin.enabled`、`plugin.disabled`、`theme.activated`。
- Admin Slot 枚举（冻结契约）：`order.details.card`、`product.details.card`、`orders.index.bulk`、`settings.page`。
- Theme Block 能力与枚举（冻结契约 / Manifest schema）：capability `theme:extension`；`template` 11 个枚举：`index`、`product`、`collection`、`search`、`cart`、`page`、`blog`、`article`、`404`、`order-lookup`、`order-status`；预留槽位（`themeExtensions[].slots`）：`product.detail.bottom`、`product.detail.after_price`、`cart.drawer.footer`、`header.after`、`footer.before`；`blockId` 匹配 `^[a-z0-9-]+$`（≤64）。

## 4. 用户流程与交互

1. 前置条件：管理员已登录（Admin JWT）；扩展为 remote 类型且 Manifest 通过校验；请求体未知字段被拒绝（1 MiB 上限）。
2. Webhook 订阅生命周期：
   - 安装（`POST /api/admin/v1/extensions`，`status=installed`）：不创建订阅。
   - 启用（`POST .../enable`）：同一事务内按 `manifest.webhooks[]` 为每个 topic 创建或激活一条 `platform.webhook_subscriptions`（`source='extension'`、`installation_id`、`plugin_id`、`event_types=ARRAY[topic]`、`active=TRUE`、新随机 secret、`url=TrimRight(runtime.entry,"/")+path`），审计记录 `webhook_subscriptions` 数量。
   - 禁用（`POST .../disable`，Kill Switch）：同一事务内该 installation 全部扩展订阅 `active=FALSE`；其 `pending`/`retrying` 投递置 `dead`（`last_error='subscription_disabled'`）；撤销全部未撤销 `extension.slot_sessions`；审计记录 `deactivated_webhooks`、`cancelled_deliveries`、`revoked_slot_sessions`。
   - 重新启用：复用同一订阅行，`active=TRUE`、**轮换 secret**、更新 url；被取消的旧投递保持 `dead` 不补投。
   - 包管理升级/回滚（`POST .../upgrade`、`.../rollback`）：同一事务、installation/版本/令牌更新之后按结果状态同步——结果 `enabled` 按新/目标 manifest 调用启用同步（新增/更新/停用多余订阅并轮换 secret；manifest 无 `webhooks[]` 时停用全部旧订阅并取消未完成投递）；结果 `installed`/`disabled` 调用停用同步（订阅 inactive、pending/retrying 投递 dead、未撤销 slot session 撤销）；`adminUi` 变化在 enabled 结果下不影响已签发 session 的 TTL（详见 `package-management.md` §5.1 与 R-015）。
   - 卸载（`DELETE .../{id}`）：同禁用一样停用订阅、取消未完成投递、撤销 slot session（保留订阅行与投递历史）；重装复用 installation 行时清理旧 `slot_sessions`，再次启用按新 Manifest 同步（未声明的历史订阅停用）。
   - 管理端摘要：`GET /api/admin/v1/extensions/{installationId}/webhooks` → `{items:[{id,plugin_id,topics,url,active,created_at,updated_at}]}`（无 secret）。
3. Admin Slot：
   - `POST /api/ext/v1/slot-session`（管理员 JWT + `extensions:manage`）请求 `{plugin_id, slot, resource_id}` → 200 `{session_token, expires_in:300, scope:"admin:slot", plugin_id, slot, resource_id}`；审计 `extension.slot_session.issued`（不含明文 token）。
   - `GET /api/admin/v1/admin-slots?slot=<slot>&resource_id=<id>` → 200 `{items:[{plugin_id, slot, resource_id, entry_url, session_token, expires_in, expires_at}]}`；仅返回 `status=enabled`、`manifest.adminUi` 声明该 slot 且已授予 `admin:slot` 的 remote 扩展，按 `plugin_id, id` 排序；每项现场签发一个 session token；审计 `extension.admin_slots.listed`（slot/resource_id/count）。
   - 后台后续通过 `postMessage` 将 `session_token` 交给 `entry_url` iframe；iframe 不共享后台 Cookie。
4. Theme Block（Theme App Extension）：
   - Storefront 服务端在渲染 `app-block` iframe 时调用 `POST /api/ext/v1/theme-block-session`（冻结契约无 security，公开端点：不注册 `requireAdmin`，与 `POST /api/ext/v1/oauth/token` 一样公开；租户来自请求上下文默认租户）请求 `{plugin_id, block_id, template, resource_id}` → 200 `{session_token, expires_in:300, scope:"theme_ext", plugin_id, block_id}`；审计 `extension.theme_block_session.issued`（actor=`system`，不含明文 token）。
   - 校验顺序（与 `IssueSlotSession` 一致）：输入格式（400 `VALIDATION_FAILED`）→ 本租户 installation 存在（404 `NOT_FOUND`）→ `status == enabled`（否则 403 `EXT_PLUGIN_DISABLED`）→ runtime 为 remote 且 `manifest.themeExtensions[]` 声明该 `block_id`（否则 400 `VALIDATION_FAILED` field `block_id`）→ Manifest `capabilities` 与 `granted_capabilities` 均含 `theme:extension`（否则 403 `AUTH_FORBIDDEN`）。
   - 签发：token 前缀 `nstb_`（+32 字节 `crypto/rand` hex，长度 69）；`scope='theme_ext'`；`template` 11 个枚举；`resource_id` 复用 slot session 校验（1..200、无空白/控制字符）；DB 只存 `token_hash = sha256 hex(token)`（`UNIQUE (tenant_id, token_hash)`），明文只在响应返回一次。
   - 撤销：禁用/卸载/升级降级/回滚到非 enabled 时与 slot session 同一调用点执行 `revokeThemeBlockSessionsTx`（未撤销行置 `revoked_at=now()`）；撤回后重新启用可再次签发；同 `plugin_id` 重装时删除该 installation 的旧 `theme_block_sessions` 行。
5. 空态/错误态：`admin-slots` 无匹配扩展返回 `{items: []}`；非法/缺失参数 400；不存在/跨租户 404；未启用 403 `EXT_PLUGIN_DISABLED`；未授予 `admin:slot`/`theme:extension` 403 `AUTH_FORBIDDEN`；未声明该 slot/block 400 `VALIDATION_FAILED`；未知字段/空 body 400（`VALIDATION_FAILED` / `VALIDATION_REQUIRED_FIELD`）。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | Manifest `webhooks[]` 语义校验：仅 `runtime.type=remote` 可声明；声明时 `capabilities` 必须含 `webhooks:subscribe`；每个 `topic` 必须在事件白名单内且不重复；`eventVersion` 必须为 `"1"`；`path` 必须以 `/` 开头、仅 `[A-Za-z0-9._~/-]`、不含 `..` 与 `//`、非根路径、长度 ≤ 500 | `domain/webhooks.go#validateWebhooksAndAdminUI`、`domain/manifest.go` |
| R-002 | Manifest `adminUi[]` 语义校验：仅 remote 可声明；声明时 `capabilities` 必须含 `admin:slot`；`slot` 必须在 4 个契约枚举内且不重复；`entry` 必须为绝对 `https://` URL（无 userinfo、无 fragment） | 同上 |
| R-003 | 启用同步：remote 且声明 webhooks 时，每个 topic 对应一条 `source='extension'` 订阅；已有同 topic 行则复用（UPDATE），否则 INSERT；`url = strings.TrimRight(runtime.entry,"/") + path`（entry 必须绝对 https 无 query/fragment）；`event_types = ARRAY[topic]`；`plugin_id`、`installation_id` 绑定；每次 enable（含重新启用，以及升级/回滚到 `enabled`）生成新 secret（`whsec_` + 32 字节 `crypto/rand` hex，长度 70）；未在当前 Manifest 声明的历史订阅置 `active=FALSE`；非 remote 或未声明 webhooks 时停用全部扩展订阅并取消未完成投递 | `app/webhooks.go#syncExtensionWebhooksTx`（W6/W13 的 Enable 与 W22 的 Upgrade/Rollback 共用）、`domain/webhooks.go#JoinWebhookURL`/`GenerateWebhookSecret` |
| R-004 | 禁用/卸载同步：同一事务内该 installation 全部扩展订阅 `active=FALSE`；该 installation 订阅下 `pending`/`retrying` 投递置 `dead`（`last_error='subscription_disabled'`、`next_attempt_at=NULL`）；未撤销 `extension.slot_sessions` 与 `extension.theme_block_sessions` 置 `revoked_at=now()`；不删除订阅行与投递历史；升级/回滚结果状态为 `installed`/`disabled` 时同样触发本停用同步（W22/W40） | `app/webhooks.go#deactivateExtensionWebhooksTx`、`#revokeSlotSessionsTx`、`#revokeThemeBlockSessionsTx` |
| R-005 | 投递过滤：Dispatcher `publishOutbox` 仅匹配 `active=TRUE` 订阅（原有）；`deliverDue` JOIN 条件新增 `s.active = TRUE`，inactive 订阅的 pending/retrying 投递被跳过（不增加 attempts、不发送）；签名/重试退避/`MaxAttempts=8`/DLQ/重放语义不变 | `platform/webhook/dispatcher.go`（最小改动，RFC-2027-004） |
| R-006 | 签名与重放窗口：沿用 M1——头 `X-NiceShoply-Event-Id`、`X-NiceShoply-Delivery-Id`、`X-NiceShoply-Timestamp`（unix 秒）、`X-NiceShoply-Signature`（`v1=<hex HMAC-SHA256("{ts}.{body}")>`）、`X-NiceShoply-Event-Type`；`webhook.Verify` 支持多签名与 ±300s 窗口，篡改 body 或超窗口验签失败 | `platform/webhook/{sign.go,dispatcher.go}` |
| R-007 | 接收端去重与重放拒绝：接收端按 `delivery id + event id` 去重，同请求原样重放返回 409 被拒绝；管理端 `POST /api/admin/v1/webhook-deliveries/{id}/replay` 仅允许 `dead` 状态（否则 409 `CONFLICT_STATE`），重放生成**新的 delivery id**（event id 与 attempts 保留），语义与接收端去重不矛盾 | `app/webhook.ReplayDelivery`、集成测试 UC-EXT-013 |
| R-008 | `POST /api/ext/v1/slot-session` 校验顺序：输入（400：`plugin_id` 反向域名、`slot` 枚举、`resource_id` 1..200 非空无空白/控制字符）→ 本租户 installation（404）→ `status == enabled`（否则 403 `EXT_PLUGIN_DISABLED`）→ 必须 remote 且 `manifest.adminUi` 含该 slot（否则 400 `VALIDATION_FAILED` field `slot`）→ Manifest 与 `granted_capabilities` 均含 `admin:slot`（否则 403 `AUTH_FORBIDDEN`）；事务内 `FOR SHARE` 锁定 installation 行，与 disable/uninstall 串行 | `app/slots.go#IssueSlotSession` |
| R-009 | Session token：`nsss_` + 32 字节 `crypto/rand` hex（长度 69）；`scope='admin:slot'`；TTL 300s（`expires_at = now() + make_interval(secs => 300)`）；DB 只存 `token_hash = sha256 hex(token)`（`UNIQUE (tenant_id, token_hash)`）；明文只在签发响应中返回一次，不写日志/审计 | `domain/slots.go`、迁移 18 |
| R-010 | `GET /api/admin/v1/admin-slots`：`slot`、`resource_id` 必填并校验（400）；仅当前租户 `status='enabled'` 且 runtime=remote 的 installation；筛选 `manifest.adminUi` 声明该 slot 且 Manifest/granted 均含 `admin:slot`；每项现场签发一个 `admin:slot` session；响应字段 `plugin_id/slot/resource_id/entry_url/session_token/expires_in/expires_at`；`entry_url = manifest.adminUi.entry` | `app/slots.go#ListAdminSlots` |
| R-011 | `GET /api/admin/v1/extensions/{installationId}/webhooks`：返回当前租户该 installation 的订阅摘要（含 inactive）；不存在/跨租户 404；SQL 不查询 secret 列，响应/审计/日志均不含 secret | `app/webhooks.go#ListExtensionWebhooks` |
| R-012 | 鉴权：slot-session / admin-slots / webhooks 摘要均要求管理员 bearer JWT + `extensions:manage`；扩展 access token（`nsat_`）→ 401；无权限管理员 → 403 `AUTH_FORBIDDEN`；未认证 → 401。`POST /api/ext/v1/theme-block-session` 在契约中**无 security**，为公开端点（与 `POST /api/ext/v1/oauth/token` 一致，不注册 `requireAdmin`，无 Authorization 也可调用） | `extension/http/webhooks_slots.go#RegisterSlotRoutes` |
| R-013 | 审计（`platform.audit_logs`）：`extension.enabled` 增加 `webhook_subscriptions`；`extension.disabled` 增加 `deactivated_webhooks` / `cancelled_deliveries` / `revoked_slot_sessions`（W40 追加 `revoked_theme_block_sessions`）；`extension.uninstalled` 增加 `deactivated_webhooks` / `cancelled_deliveries` / `revoked_slot_sessions`（W40 追加 `revoked_theme_block_sessions`）；W22 的 `extension.upgraded` / `extension.rolled_back` 保留既有字段并增加 `webhook_subscriptions`（enabled 分支）与 `deactivated_webhooks` / `cancelled_deliveries` / `revoked_slot_sessions`（非 enabled 分支；W40 追加 `revoked_theme_block_sessions`）；新增 `extension.slot_session.issued`（plugin_id/slot/resource_id/session_id/scope/expires_in）、`extension.admin_slots.listed`（slot/resource_id/count）与 `extension.theme_block_session.issued`（actor=system；plugin_id/block_id/template/resource_id/session_id/scope/expires_in）；均不含 secret / 明文 session token | `app/service.go`、`app/packages.go`、`app/slots.go`、`app/theme_block_sessions.go` |
| R-014 | 所有订阅/投递/会话 SQL 均带 `tenant_id = $1::uuid`（来自上下文/管理员 JWT，不信任请求参数）；跨租户 installation 一律 404 | 全模块 |
| R-015 | 升级/回滚触发同步（W22/W40）：`PackageService.Upgrade` / `Rollback` 在 installation/版本/令牌更新的同一事务内按结果状态调用共享事务函数——结果状态 `enabled` 走 `syncExtensionWebhooksTx`（与 enable 语义一致：新增/更新/停用多余订阅、更新 url/event_types、逐 topic 轮换 secret；manifest 无 `webhooks[]`/非 remote 时走停用并取消未完成投递，但**不撤销**已签发 slot session / theme block session）；结果状态 `installed`/`disabled` 走 `deactivateExtensionWebhooksTx` + `revokeSlotSessionsTx` + `revokeThemeBlockSessionsTx`（订阅 inactive、pending/retrying 投递 dead(`subscription_disabled`)、未撤销 slot session 与 theme block session `revoked_at=now()`）；`adminUi[]`/`themeExtensions[]` 增删或 slot/block 变化不影响 `enabled` 结果下已签发 session 的 300s TTL 语义；任一步失败整体回滚；安装（结果 `installed`）不创建订阅 | `app/packages.go#syncPackageWebhookStateTx`、`app/webhooks.go` |
| R-016 | `POST /api/ext/v1/theme-block-session`（公开端点）校验顺序：输入（400：`plugin_id` 反向域名、`block_id` 匹配 `^[a-z0-9-]+$` 且 ≤64、`template` 属于 11 个契约枚举、`resource_id` 1..200 非空无空白/控制字符）→ 本租户 installation（404）→ `status == enabled`（否则 403 `EXT_PLUGIN_DISABLED`）→ 必须 remote 且 `manifest.themeExtensions` 含该 `block_id`（否则 400 `VALIDATION_FAILED` field `block_id`）→ Manifest `capabilities` 与 `granted_capabilities` 均含 `theme:extension`（否则 403 `AUTH_FORBIDDEN`）；事务内 `FOR SHARE` 锁定 installation 行，与 disable/uninstall/升级/回滚串行；响应 200 仅含契约 5 字段 `session_token/expires_in/scope/plugin_id/block_id`，审计 `extension.theme_block_session.issued`（actor=`system`，meta：plugin_id/block_id/template/resource_id/session_id/scope/expires_in，不含明文 token） | `app/theme_block_sessions.go#IssueThemeBlockSession`、`http/webhooks_slots.go#createThemeBlockSession` |
| R-017 | Manifest `themeExtensions[]` 语义校验（`ThemeExtensionSpec`：BlockID/Name/Slots/Entry/SettingsSchema；`Manifest.ThemeBlock(blockID)`）：仅 remote 可声明；`blockId` 匹配 `^[a-z0-9-]+$`（≤64）且不重复；`name` 1..100 字符；`slots` 非空、每项属于 5 个 v1 预留槽位且不重复；`entry` 为绝对 `https://` URL 且无 userinfo/fragment（复用 `ValidateAdminUIEntry`）；`settingsSchema` 为区块设置声明（可含主题 DSL 扩展类型如 `range`，不按 JSON Schema 编译）；Manifest 校验阶段**不要求** `capabilities` 含 `theme:extension`（与共享契约 valid 夹具一致），是否授予在签发时校验 | `domain/theme_extensions.go#validateThemeExtensions`、`domain/manifest.go` |

## 6. 状态机与生命周期

installation 状态机沿用 `extension-host.md` §6（`installed | enabled | disabled | uninstalled`），新增副作用：

| 当前状态 | 动作 | 下一状态 | Webhook / Slot 副作用（与状态更新同一事务） |
|---|---|---|---|
| `installed` | `enable` | `enabled` | 按 `manifest.webhooks[]` 创建/激活扩展订阅并生成新 secret；未声明 webhooks 时停用历史订阅 |
| `disabled` | `enable` | `enabled` | 复用订阅行重新 `active=TRUE`、轮换 secret、更新 url；被取消（dead）的旧投递不补投 |
| `enabled` | `disable` | `disabled` | 全部扩展订阅 `active=FALSE`；pending/retrying 投递置 `dead`；全部未撤销 `slot_sessions` 与 `theme_block_sessions` 置 `revoked_at` |
| 任意非 `uninstalled` | `DELETE`（卸载） | `uninstalled` | 同 disable：订阅 `active=FALSE`、pending/retrying 置 `dead`、slot sessions 与 theme block sessions 撤销（订阅行与投递历史保留） |
| `uninstalled` | 安装（同 `plugin_id`） | `installed` | 复用 installation 行；删除旧 `slot_sessions` 与 `theme_block_sessions`；订阅在下次 enable 时同步 |
| `enabled` | 升级/回滚（结果状态 `enabled`） | `enabled` | 同一事务按新/目标 manifest 同步订阅（新增/更新/停用多余、轮换 secret）；新 manifest 无 webhooks 时停用全部旧订阅并取消未完成投递；不撤销已签发 slot session（保持 TTL 语义，即使 adminUi 变化） |
| `enabled` / `disabled` / `installed` | 升级/回滚（结果状态 `installed` 或 `disabled`） | `installed` / `disabled` | 同一事务停用全部扩展订阅、pending/retrying 投递置 `dead`(`subscription_disabled`)、撤销全部未撤销 `slot_sessions` 与 `theme_block_sessions` |
| `enabled` | `enable` / `disabled` 上 `disable` 等 | — | 409 `CONFLICT_STATE`，不同步订阅、不轮换 secret |

Webhook 订阅投递状态（`platform.webhook_deliveries`，未改）：`pending → delivered | retrying | dead`；`retrying → delivered | dead`；`dead → pending`（管理端重放，生成新 delivery id）。

## 7. 数据模型

- 迁移 `api/migrations/20270101000017_platform_extension_webhooks.sql`（`-- owner: platform`，仅改 `platform` schema）：
  - `platform.webhook_subscriptions` 新增：`installation_id UUID NULL`、`plugin_id TEXT NULL`、`source TEXT NOT NULL DEFAULT 'merchant'`；约束 `CHECK (source IN ('merchant','extension'))`；索引 `webhook_subscriptions_tenant_installation_idx (tenant_id, installation_id)`。既有商户订阅自动为 `source='merchant'`，语义不变；Down 删除索引/约束/列。
- 迁移 `api/migrations/20270101000018_extension_slots.sql`（`-- owner: extension`，仅创建 `extension` schema 表）：
  - `extension.slot_sessions`：`tenant_id UUID NOT NULL`、`id UUID NOT NULL`、`installation_id UUID NOT NULL`、`plugin_id TEXT NOT NULL`、`slot TEXT NOT NULL CHECK (slot IN ('order.details.card','product.details.card','orders.index.bulk','settings.page'))`、`resource_id TEXT NOT NULL`、`token_hash TEXT NOT NULL`、`scope TEXT NOT NULL DEFAULT 'admin:slot' CHECK (scope = 'admin:slot')`、`expires_at TIMESTAMPTZ NOT NULL`、`created_at TIMESTAMPTZ DEFAULT now()`、`revoked_at TIMESTAMPTZ NULL`；`PRIMARY KEY (tenant_id, id)`、`UNIQUE (tenant_id, token_hash)`；索引 `(tenant_id, installation_id, expires_at DESC)`、`(tenant_id, expires_at)`。
- 迁移 `api/migrations/20270101000023_extension_theme_block_sessions.sql`（`-- owner: extension`，`-- spec: REQ-NICESHOPLY-053, REQ-NICESHOPLY-061, ADR-012, ADR-013`，W40）：
  - `extension.theme_block_sessions`：`tenant_id UUID NOT NULL`、`id UUID NOT NULL`、`installation_id UUID NOT NULL`、`plugin_id TEXT NOT NULL`、`block_id TEXT NOT NULL`、`template TEXT NOT NULL CHECK (template IN ('index','product','collection','search','cart','page','blog','article','404','order-lookup','order-status'))`、`resource_id TEXT NOT NULL`、`token_hash TEXT NOT NULL`、`scope TEXT NOT NULL DEFAULT 'theme_ext' CHECK (scope = 'theme_ext')`、`expires_at TIMESTAMPTZ NOT NULL`、`created_at TIMESTAMPTZ NOT NULL DEFAULT now()`、`revoked_at TIMESTAMPTZ NULL`；`PRIMARY KEY (tenant_id, id)`、`CONSTRAINT theme_block_sessions_tenant_token_hash_key UNIQUE (tenant_id, token_hash)`；索引 `(tenant_id, installation_id, expires_at DESC)`、`(tenant_id, expires_at)`；Up 段无 DML，Down 为 `DROP TABLE IF EXISTS`。既有迁移 18 未改动。
- 数据所有权/模块归属：`platform.webhook_subscriptions` / `platform.webhook_deliveries` 由 `platform/webhook` 与 `extension/app` 在事务内协同写入（扩展订阅行也归 platform schema）；`extension.slot_sessions` 与 `extension.theme_block_sessions` 归 `api/internal/extension` 独占。
- 保留/清理/隐私：Webhook secret 只存于订阅行且不返回；session token 只存 hash；过期 session 行不做后台清理（惰性判定，`revoked_at`/`expires_at` 保留供审计）；卸载不删除订阅/投递/会话历史（同 `plugin_id` 重装时清空旧 `slot_sessions` 与 `theme_block_sessions` 行）。
- Feature Flag：无。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | `POST /api/ext/v1/slot-session`（`createAdminSlotSession`） | `niceshoply-extension-api-v1` 1.0.0（冻结，未改） | 管理员 JWT + `extensions:manage`；请求 `SlotSessionRequest`；200 `SlotSession`；400/401/403/404 |
| API | `GET /api/admin/v1/admin-slots`（`adminListAdminSlots`） | `niceshoply-admin-v1` 1.0.0（RFC-2027-004 新增） | `extensions:manage`；query `slot`（必填枚举）、`resource_id`（必填 1..200）；200 `AdminSlotList`；400/401/403 |
| API | `GET /api/admin/v1/extensions/{installationId}/webhooks`（`adminListExtensionWebhooks`） | 同上（RFC-2027-004 新增） | `extensions:manage`；200 `ExtensionWebhookList`（不含 secret）；401/403/404 |
| API | `POST /api/ext/v1/theme-block-session`（`createThemeBlockSession`） | `niceshoply-extension-api-v1` 1.0.0（冻结，未改） | **公开端点**（契约无 security，不要求 Authorization，由 Storefront 服务端调用）；请求 `ThemeBlockSessionRequest`（`plugin_id`/`block_id`/`template` 11 枚举/`resource_id`）；200 `ThemeBlockSession`（`session_token` 前缀 `nstb_`/`expires_in=300`/`scope=theme_ext`/`plugin_id`/`block_id`）；400/403/404 |
| Event/Webhook | 订阅 topic ∈ 事件白名单（如 `order.paid`） | `contracts/events/niceshoply-events-v1.yaml`、`envelope.schema.json` | 信封含 `id/type/source/time/subject/data_version/tenant_id/data`；投递头与签名见 R-006；复用 M1 Dispatcher |
| 管理端重放 | `POST /api/admin/v1/webhook-deliveries/{deliveryId}/replay`（既有） | `niceshoply-admin-v1` 1.0.0 | 权限 `webhook:replay`；仅 `dead` 可重放（否则 409 `CONFLICT_STATE`）；生成新 delivery id |

错误码：

| HTTP | 错误码 | 场景 |
|---|---|---|
| 400 | `VALIDATION_FAILED` | slot-session：未知字段、非法 plugin_id / slot 枚举 / resource_id、slot 未在 `manifest.adminUi` 声明；theme-block-session：未知字段、非法 plugin_id / block_id / template 枚举 / resource_id、block 未在 `manifest.themeExtensions` 声明；admin-slots：非法 slot、resource_id 含空白/超长；Manifest webhooks/adminUi/themeExtensions 语义校验失败（安装时） |
| 400 | `VALIDATION_REQUIRED_FIELD` | admin-slots 缺少 `slot`/`resource_id`；slot-session / theme-block-session 空 body |
| 400 | `VALIDATION_INVALID_FORMAT` | 请求体类型错误/畸形 JSON；非法 UUID 路径参数 |
| 401 | `AUTH_UNAUTHENTICATED` | 无/非法管理员 JWT；用扩展 access token（`nsat_`）调用 slot-session / admin-slots / webhooks 摘要 |
| 403 | `AUTH_FORBIDDEN` | 缺少 `extensions:manage`；`admin:slot` / `theme:extension` capability 未被授予（manifest 或 granted 缺） |
| 403 | `EXT_PLUGIN_DISABLED` | installation 非 `enabled`（installed/disabled/uninstalled）时调用 slot-session / theme-block-session |
| 404 | `NOT_FOUND` | installation 不存在或属于其它租户（slot-session / theme-block-session 未知 plugin_id） |
| 409 | `CONFLICT_STATE` | 非法 installation 迁移（如重复 enable）；重放非 `dead` 投递 |

## 9. 边界与失败处理

- 幂等/并发：enable/disable/uninstall 在事务内 `SELECT ... FOR UPDATE` 锁定 installation 行，订阅同步与其同事务；升级/回滚同样在事务内 `FOR UPDATE` 锁定 installation 行，并在同一事务执行订阅同步/停用、投递取消与 slot session / theme block session 撤销（失败整体回滚）；重复 enable（enabled→enabled）409 且不轮换 secret；slot-session 与 theme-block-session 均用 `FOR SHARE` 锁 installation，与 disable/uninstall/升级/回滚（持有 FOR UPDATE 并撤销 sessions）串行，避免「降级/禁用后仍签发」；`slot_sessions` 与 `theme_block_sessions` 的 `UNIQUE (tenant_id, token_hash)` 防止 hash 冲突。
- 超时/重试/补偿/对账：Webhook 投递沿用 M1（5s 超时、4xx 除 408/429 直接 dead、其余按 30s→…→12h 退避最多 8 次）；禁用时把 pending/retrying 投递置 `dead`（`last_error='subscription_disabled'`），可由管理端重放（仅订阅重新 active 后才会真正投递）；session TTL 300s，禁用/卸载/重装撤销或清理；无跨服务补偿。
- 降级：Webhook 接收端不可用 → 投递按 M1 重试/DLQ；Redis/对象存储不可用不影响本功能；数据库不可用返回 500。
- 安全/越权/输入校验：secret 不经任何接口/日志/审计返回；session token 只存 hash；iframe 不共享后台 Cookie；slot session 绑定单 slot 单资源 300s；theme block session 绑定单 block 单 template 单资源 300s，公开端点仅可为当前租户已启用且已获授 `theme:extension` 的 remote 扩展签发（不暴露任何既有数据）；`url` 仅允许 https entry + 安全 path（防 SSRF 到非 https/带 query/`..`）；租户来自 JWT/上下文。
- 依赖系统故障：平台事件由 outbox 驱动，不阻塞业务事务。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态 |
|---|---|---|---|---|---|
| UC-EXT-012 | remote 扩展 manifest 声明 `webhooks:[order.paid, /webhooks/order-paid]` 与 `adminUi:[order.details.card]` | 安装 → 启用 → 重复启用 → 禁用 → 重新启用 → 卸载 → 重装启用 | 启用后订阅 `source=extension`/绑定 installation/plugin/topic/active/secret/URL 去尾斜杠；重复启用 409 不改 secret；禁用订阅 inactive、pending 投递 dead、slot session 撤销、Dispatcher 跳过 inactive 订阅 pending；再启用复用行并轮换 secret；卸载全部 inactive；重装启用仍 1 条订阅且 secret 再轮换；摘要接口不含 secret | `niceshoply/api/tests/integration/extension_remote_e2e_test.go#TestExtensionRemoteAppWebhookLifecycle`；`.../internal/extension/domain/webhooks_slots_test.go#TestWebhookURLJoinAndSecret` | passing |
| UC-EXT-013 | 示例 Remote App（`httptest.NewTLSServer` 模拟 OAuth 回调、token 占位、Webhook 接收器、iframe 入口），扩展已启用并有 `order.paid` 订阅 | outbox 插入 `order.paid` → `Dispatcher.RunOnce` → 验签/篡改/超窗口/原样重放 → 模拟故障进 dead → 管理端 replay → RunOnce → 事件类型不匹配 → 租户 B → 禁用 → 再启用 → 卸载 | 接收器收到 POST 且 `webhook.Verify(secret,ts,body,sig,now)` 通过；篡改 body / 超 ±300s 验签失败；原样重放 409 去重拒绝；非 dead 重放 409；dead 重放生成新 delivery id（同 event id）再投递成功；不匹配事件不投递；租户 B 不影响租户 A；禁用后不再投递；再启用 secret 轮换且旧 secret 验签失败；卸载订阅全部 inactive | `niceshoply/api/tests/integration/extension_remote_e2e_test.go#TestExtensionRemoteAppEndToEnd` | passing |
| UC-EXT-014 | 已启用 remote 扩展声明 `adminUi` 含 `order.details.card` 且已授予 `admin:slot` | 管理员调用 `POST /api/ext/v1/slot-session`（合法、未知插件、未声明 slot、非法 slot/资源、未知字段、无权限/未认证/扩展令牌/未授予 admin:slot/禁用/卸载后） | 合法 200 `scope=admin:slot`、`expires_in=300`、`nsss_` 前缀；DB 只存 SHA-256 hash、TTL 约 300s、明文不落库；未知插件 404；未声明 slot 400；非法输入 400；无权限 403；扩展令牌/未认证 401；未授予 admin:slot 403 `AUTH_FORBIDDEN`；禁用/卸载后 403 `EXT_PLUGIN_DISABLED` 且 session 已撤销 | `niceshoply/api/tests/integration/extension_remote_e2e_test.go#TestExtensionAdminSlotSession`；`.../domain/webhooks_slots_test.go#TestSlotSessionTokenAndValidation` | passing |
| UC-EXT-015 | 租户内多个扩展：A 声明 `order.details.card`、B 声明 `settings.page`、C 声明但未授予 `admin:slot`；A 随后被禁用/卸载，B 被卸载 | 管理员调用 `GET /api/admin/v1/admin-slots?slot=...&resource_id=...`（合法/非法参数/无权限/未认证） | 仅返回 enabled + 声明该 slot + 已授予 admin:slot 的扩展；含 `entry_url`、现场签发的 `nsss_` session_token、`expires_in=300`、`expires_at` 合理；DB 只存 hash；参数非法 400；无权限 403；未认证 401；禁用/卸载后不再列出 | `niceshoply/api/tests/integration/extension_remote_e2e_test.go#TestExtensionAdminSlotSession` | passing |
| UC-EXT-016 | 构造合法/非法 remote manifest（webhooks 未知 topic、eventVersion≠1、不安全 path、缺 `webhooks:subscribe`、重复 topic、sidecar 声明 webhooks；adminUi 缺 `admin:slot`、重复 slot、非 https、未知 slot） | 调用 `ValidateManifest` | 合法 manifest 通过并解析出 webhooks/adminUi；非法 manifest 返回对应字段的 `FieldError`（`webhooks[i].topic/eventVersion/path`、`webhooks`、`adminUi`、`adminUi[i].slot/entry`）；既有 remote/sidecar/wasm manifest 仍合法 | `niceshoply/api/internal/extension/domain/webhooks_slots_test.go#TestWebhookManifestValidationRules`、`#TestAdminUIManifestValidationRules` | passing |
| UC-EXT-039 | remote 扩展经包管理安装 v1 并启用（声明 `order.paid→/webhooks/v1` 与 `adminUi`），租户 B 有同构扩展与 session | 升级 v2（显式授权，变更 webhook path + 新增 topic）→ 升级 v3（能力扩大未授权降 installed）→ 重新启用 → 回滚 v2 → 回滚 v3；另测无 webhooks/无 adminUi 的 enabled 升级/回滚 | v2 订阅复用并更新 url/轮换 secret，新 path 收到验签通过的投递；v3 降级订阅全 inactive、pending/retrying 投递 dead(`subscription_disabled`)、slot session 撤销；重新启用按 v3 manifest 重建并轮换 secret；enabled 回滚 v2 恢复订阅且保留 slot session TTL；回滚到 installed/无 webhooks 停用订阅；租户 B 不受影响 | `niceshoply/api/tests/integration/extension_packages_webhooks_test.go#TestExtensionPackageUpgradeRollbackWebhookSlotSync`、`#TestExtensionPackageUpgradeRollbackNoWebhooks` | passing |
| UC-EXT-049 | 已启用 remote 扩展 A 声明 `themeExtensions`（reviews-widget/cart-upsell）且获授 `theme:extension`；B 未授予 `theme:extension`；C manifest capabilities 不含 `theme:extension` | 匿名 `POST /api/ext/v1/theme-block-session`（合法/未知 plugin/未声明 block/非法 template/block_id/resource_id/未知字段/空 body）→ 查询 DB 与审计 → B/C 调用 → 禁用 A → 重新启用 A 再签发 → 卸载 A → 重装 A | 合法 200 仅含 5 字段：`nstb_` 前缀 token、`scope=theme_ext`、`expires_in=300`、plugin_id/block_id 回显；DB 只存 SHA-256 hash、TTL 约 300s、明文不落库；审计 `extension.theme_block_session.issued`（actor=system）不含明文；未知 plugin 404；未声明 block 与非法输入 400；未授予 `theme:extension` 403 `AUTH_FORBIDDEN`；禁用/卸载后 403 `EXT_PLUGIN_DISABLED` 且 session 已撤销（disabled 审计含 `revoked_theme_block_sessions`）；重新启用可再签发；重装清空旧行；重复 blockId manifest 与 sidecar themeExtensions 安装 400 | `niceshoply/api/tests/integration/extension_theme_block_session_test.go#TestExtensionThemeBlockSession`；`niceshoply/api/internal/extension/domain/theme_extensions_test.go#TestThemeBlockSessionTokenAndValidation` | passing |
| UC-EXT-050 | 合法 remote manifest 声明 `themeExtensions`（reviews-widget，slots=[product.detail.bottom]，https entry，settingsSchema）与各类非法变异 | 调用 `ValidateManifest` 与领域语义校验 `validateThemeExtensions`；调用 `Manifest.ThemeBlock` | 合法 manifest 解析出 ThemeExtensionSpec 且 ThemeBlock 命中；重复 blockId → `themeExtensions[1].blockId`；非法 blockId → `themeExtensions[0].blockId`；非 https/userinfo/fragment entry → `themeExtensions[0].entry`；空/未知/重复 slot → `themeExtensions[0].slots[i]`；非 remote → `themeExtensions`；无 themeExtensions 的既有 manifest 仍合法；声明 themeExtensions 但无 `theme:extension` capability 的 manifest 仍合法 | `niceshoply/api/internal/extension/domain/theme_extensions_test.go#TestThemeExtensionManifestValidationRules` | passing |

## 11. 测试与证据

- 单元测试（`api/internal/extension/domain/webhooks_slots_test.go`）：`TestWebhookManifestValidationRules`、`TestAdminUIManifestValidationRules`、`TestWebhookURLJoinAndSecret`、`TestSlotSessionTokenAndValidation`。
- 单元测试（`api/internal/extension/domain/theme_extensions_test.go`，W40，`// spec: UC-EXT-049, UC-EXT-050`）：`TestThemeBlockSessionTokenAndValidation`、`TestThemeExtensionManifestValidationRules`。
- 集成/E2E（`api/tests/integration/extension_remote_e2e_test.go`，`//go:build integration`）：`TestExtensionRemoteAppWebhookLifecycle`、`TestExtensionAdminSlotSession`、`TestExtensionRemoteAppEndToEnd`（示例 Remote App 端到端）。
- 集成/E2E（`api/tests/integration/extension_theme_block_session_test.go`，W40，`//go:build integration`，`// spec: UC-EXT-049`）：`TestExtensionThemeBlockSession`。
- W22 升级/回滚同步集成（`api/tests/integration/extension_packages_webhooks_test.go`）：`TestExtensionPackageUpgradeRollbackWebhookSlotSync`、`TestExtensionPackageUpgradeRollbackNoWebhooks`（包管理升级/回滚触发订阅同步/停用、secret 轮换、投递取消与 slot session 撤销/保留、租户隔离）。
- 既有回归：`extension_test.go`（UC-EXT-001..008）、W11 `extension_objects_test.go`、W12 sidecar 单测、`orders_test.go` / `tenant_test.go` 等全部继续通过。
- 安全验证：篡改 body/超窗口验签失败、原样重放 409、secret 不出现在摘要响应、session 明文不落库、扩展令牌/无权限/跨租户拒绝。
- 命令：`verify-api.ps1 -Database niceshoply_w13 -Integration`（W13）/ `-Database niceshoply_w22 -Integration`（W22 集成修复）/ `-Database niceshoply_w40a -Integration -TestRun 'TestExtensionThemeBlockSession'`（W40）/ `verify-arch.ps1` / `gofmt -l .`。

## 12. 指标与告警

- 业务指标：扩展 Webhook 订阅数（`platform.webhook_subscriptions WHERE source='extension'`）、扩展投递成功/DLQ 数（`platform.webhook_deliveries` 按 status）、slot session 签发次数（审计 `extension.slot_session.issued` / `extension.admin_slots.listed`）、theme block session 签发次数（审计 `extension.theme_block_session.issued`）。
- 技术指标：`extension.slot_session.issued` / `extension.admin_slots.listed` / `extension.theme_block_session.issued` 频次；`subscription_disabled` 取消投递数（审计 `cancelled_deliveries`）；禁用/卸载/降级撤销的 session 数（`revoked_slot_sessions` / `revoked_theme_block_sessions`）。
- 审计日志：`extension.enabled`、`extension.disabled`、`extension.uninstalled`（新增订阅/投递/session 字段）、`extension.slot_session.issued`、`extension.admin_slots.listed`、`extension.theme_block_session.issued`；`security.access_denied`（Admin 权限拒绝，由身份模块记录）。
- 告警条件：扩展投递 DLQ 激增；`webhook.Verify` 失败日志（接收端侧）；本轮仅日志/审计，后续接入指标采集后配置。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| Admin 后台 iframe 宿主页面/组件（调用 `admin-slots`、`postMessage` 下发 session token、iframe sandbox/CSP）尚未实现 | admin 前端 / lead | M2 后续波次 |
| 扩展后端校验 `admin:slot` session token 的 API 尚未暴露（按 hash 查 `extension.slot_sessions` 并核对 installation/slot/resource/过期/撤销） | lead | M2 后续波次 |
| ~~`theme-block-session` 未实现（冻结契约，路由 404）~~（W40 已实现：公开端点签发/落库 hash/撤销 + Manifest `themeExtensions[]` 校验，见 R-016/R-017、UC-EXT-049/050） | W40 / lead | 已完成 |
| 主题渲染端 `app-block` iframe 宿主与 `themeExtensions[].settingsSchema` 运行时校验、扩展后端校验 `theme_ext` session token 的 API（按 hash 查 `extension.theme_block_sessions` 并核对 installation/block/template/过期/撤销）尚未实现 | lead / theme 前端 | M2 后续波次 |
| 商户手工订阅（`source='merchant'`）的停用/待投递取消策略（Dispatcher 已过滤 inactive；暂无管理端停用商户订阅 API） | lead | 后续波次 |
| ~~Manifest 升级/回滚场景下 `webhooks[]`/`adminUi[]` 的变更语义~~（W22 已补齐，见 R-015 与 `package-management.md` §5.1） | W22 / lead | 已完成 |
