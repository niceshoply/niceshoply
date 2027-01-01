# 功能规格：扩展宿主 v0.1（Manifest / 生命周期 / OAuth 授权 / 扩展数据 API）

- 需求 ID：`REQ-NICESHOPLY-053`（扩展宿主与安装生命周期）、`REQ-NICESHOPLY-060`（扩展数据 API）
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：In Progress（v0.1 实现完成并通过自动化验证，待 lead 合并 traceability 后转 Verified）
- 版本：v0.1
- 负责人/评审人：W6（实现）/ lead（评审）
- 关联契约：`niceshoply-admin-v1.yaml`（1.0.0，新增 `extensions` tag 6 个端点）、`niceshoply-extension-api-v1.yaml`（1.0.0，冻结未改）、`contracts/manifests/plugin.schema.json`（schemaVersion `"1"`）
- 关联 ADR/RFC/TASK：ADR-012（tenant_id）、ADR-013（扩展三层模型）、RFC-2027-002（`niceshoply-shared/contracts/rfcs/RFC-2027-002-extension-host-admin-api.md`）、TASK-M2-01（波次 1 / M2-01a）

## 1. 背景与目标

- 用户/业务问题：扩展生态缺少宿主基础：无 Manifest 校验、无安装/启停/卸载生命周期、无 Remote App OAuth 授权与短时 scoped token、无隔离的扩展数据面。
- 本功能目标：在 `api/internal/extension/{domain,app,http}` 实现扩展宿主 v0.1：
  1. 按内嵌 `plugin.schema.json` + 语义规则严格校验 Manifest（remote/sidecar/wasm）；
  2. Admin API 安装/列表/详情/启用/禁用/卸载（租户隔离、幂等、审计）；
  3. Remote App OAuth 授权码 + PKCE S256 + 短时 access token / 轮换 refresh token + 撤销；
  4. 扩展数据 API：KV（TTL/前缀/游标/配额）与 Records（Manifest 声明 JSON Schema 校验/游标/配额）；
  5. 租户与 installation 强隔离（行绑定 `tenant_id + installation_id + plugin_id`，越权 404）。
- 成功度量（可观察）：`niceshoply/api/tests/integration/extension_test.go` 8 个集成用例与 `api/internal/extension/domain/*_test.go` 17 个单测通过；`verify-api.ps1 -Database niceshoply_w6 -Integration`、`verify-arch.ps1` 通过；`gofmt -l .` 无输出。

## 2. 非目标

本轮明确不实现（不注册路由，访问返回 404；后续波次另发 RFC）：

- 对象存储预签名：`POST /api/ext/v1/data/objects/presign-upload`、`POST /api/ext/v1/data/objects/presign-download`、`DELETE /api/ext/v1/data/objects`。
- Sidecar Supervisor 与 WASM（wazero）运行时执行；Admin Slot iframe；Theme Block 渲染（`app-block` iframe 宿主）；扩展市场分发/签名校验（`signature`/`checksum` 仅透传保存）。

已由后续波次补齐（不再属于非目标）：Webhook 订阅/签名/重试/DLQ 与 `POST /api/ext/v1/slot-session`、`GET /api/admin/v1/admin-slots`、`GET /api/admin/v1/extensions/{id}/webhooks`（M2-01b，见 `extension-webhooks-slots.md`）；扩展升级/回滚与扩展包管理（见 `package-management.md`）；`POST /api/ext/v1/theme-block-session`（W40 / 波次 4，公开端点，见 `extension-webhooks-slots.md` R-016/R-017 与 UC-EXT-049/050）与 Manifest `themeExtensions[]` 解析/语义校验。
- 扩展包上传/下载与多版本并行安装（同租户同 `plugin_id` 仅一行，见 §7）。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 管理员（`extensions:install` / super_admin） | 安装扩展（`POST /api/admin/v1/extensions`）、批准 OAuth 授权（`POST /api/ext/v1/oauth/authorize`） | 列表/详情/启用/禁用/卸载（需 `extensions:manage`） |
| 管理员（`extensions:manage` / super_admin） | 列表/详情/启用/禁用/卸载；撤销令牌（`POST /api/ext/v1/oauth/revoke`）；通过 `GET /api/ext/v1/installations/{id}` 读取本租户任意 installation | 安装/授权（需 `extensions:install`） |
| 扩展（Remote App，Bearer access token `nsat_...`） | 按 token scope 读写本 installation 的 KV/Records；读取自己的 installation；撤销自己 installation 的 refresh token | 读取/访问其它 installation 或其它租户的数据（404）；调用 Admin API |
| 其它（未认证/伪造/过期/已撤销 token） | — | 一律 401 `AUTH_UNAUTHENTICATED`（过期 401 `AUTH_TOKEN_EXPIRED`）；installation 非 `enabled` 时 403 `EXT_PLUGIN_DISABLED` |

权限点/scope：

- Admin 权限常量（追加于 `api/internal/identity/domain/domain.go`，`super_admin` 默认通过 `HasPermission`）：`extensions:install`、`extensions:manage`。
- 扩展 scope 白名单（Manifest `capabilities` 与 OAuth `scope` 仅允许以下值，见 `04-插件与主题生态规划.md` §3.3 与 `domain.AllowedCapabilities`）：`catalog:read`、`catalog:write`、`orders:read`、`orders:write`、`customers:read`、`cart:read`、`cart:write`、`checkout:fee`、`checkout:filter`、`shipping:rates`、`payments:provider`、`storage:kv`、`storage:records`、`webhooks:receive`、`admin:slot`、`theme:extension`。其中本轮实际生效的数据面 scope：`storage:kv`（KV 端点）、`storage:records`（Records 端点）；后续波次生效：`webhooks:subscribe`（声明 `webhooks[]`）、`admin:slot`（`slot-session` / `admin-slots`）、`theme:extension`（`theme-block-session` 签发要求 Manifest 与 granted 均含该 capability）。
- WASM 允许的 capabilities 子集：`catalog:read`、`checkout:fee`、`checkout:filter`、`shipping:rates`。

## 4. 用户流程与交互

1. 前置条件：管理员已登录（Admin JWT）；请求携带 `Idempotency-Key`（所有 Admin 写操作、OAuth authorize、KV PUT/DELETE、Records POST/PATCH/DELETE）。
2. 主流程（安装与启用）：
   - `POST /api/admin/v1/extensions` 提交 `manifest`（Manifest v1 JSON）+ 可选 `source`、`granted_capabilities` → 201 `ExtensionInstallation`（`status=installed`，不发放任何令牌）→ 审计 `extension.installed`。
   - `POST /api/admin/v1/extensions/{id}/enable` → `enabled` → 审计 `extension.enabled`。
   - 管理员 `POST /api/ext/v1/oauth/authorize`（`plugin_id`、`redirect_uri`、`scope`、`state`、`code_challenge`、`code_challenge_method=S256`）→ 201 `{code, redirect_to, expires_in: 300}` → 审计 `extension.oauth.authorized`。
   - Remote App 用 `POST /api/ext/v1/oauth/token`（`grant_type=authorization_code`、`client_id=plugin_id`、`code`、`code_verifier`、`redirect_uri`）换取 access/refresh token。
   - 扩展持 Bearer access token 调用 `/api/ext/v1/data/kv*`、`/api/ext/v1/data/records*`、`GET /api/ext/v1/installations/{id}`。
3. 分支/异常流程：
   - 禁用（Kill Switch）：`POST .../disable` 立即撤销该 installation 全部 access/refresh token；再次启用不恢复旧令牌，需重新授权。
   - 卸载：`DELETE /api/admin/v1/extensions/{id}` 撤销全部令牌、删除授权码、按 `data.disposition` 删除/保留 KV 与 Records。
   - 重装：已卸载的同 `plugin_id` 再次安装复用原 installation 行（同一 `id`），重置状态与时间戳并清空残留 KV/Records；未卸载的同 `plugin_id` 重复安装 409 `CONFLICT_DUPLICATE`。
   - refresh 轮换：旧 refresh 立即失效；检测到已撤销 refresh 重放时撤销该 installation 全部令牌（整链失效）并返回 401。
4. 空态/错误态：列表 `items: []`、`next_cursor: null`；校验失败 400 带 `details[].field/reason`；未授权 scope 403 `AUTH_INSUFFICIENT_SCOPE`。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | Manifest 必须符合内嵌的 `contracts/manifests/plugin.schema.json`（2020-12，`additionalProperties: false`）：未知字段、缺失必填、类型/枚举/格式不符拒绝 400 `VALIDATION_FAILED` | `domain/plugin_schema.go` |
| R-002 | 语义校验：`id` 反向域名小写（`^[a-z][a-z0-9]*(\.[a-z0-9][a-z0-9-]*)+$`）；`version` SemVer；`compatibility.pluginApi == "1"`；`compatibility.niceshoply` 范围须允许当前核心版本 `1.0.0` 且不允许 `2.0.0`（限定主版本）；`capabilities` 必须在白名单；`runtime` 形态必填字段（remote：`entry` 为 https URL 且有 `oauth`；sidecar：`entry` 镜像引用 + `healthcheck` 以 `/` 开头；wasm：`entry` 为 `.wasm` 相对路径且 capabilities ⊆ WASM 子集、无 `oauth`/`webhooks`）；`hooks[].name` 仅 `checkout.fee`/`checkout.filter`/`shipping.rates`；remote 禁 `hooks`；`data.records[].collection` 唯一且匹配 `^[a-z][a-z0-9_]{0,63}$`，其 `schema` 须为可编译的 JSON Schema；`settingsSchema` 须可编译 | `domain/manifest.go`、`domain/semver.go`、`domain/schema.go` |
| R-003 | `granted_capabilities` 省略时默认等于 Manifest 全部 `capabilities`；显式提供时必须非空且 ⊆ `capabilities`，否则 400 `VALIDATION_FAILED` | `app/service.go#Install` |
| R-004 | 安装初始状态 `installed`（不发放令牌）；`source` 默认 `local`（≤200 字符）；同租户同 `plugin_id` 未卸载时重复安装 409 `CONFLICT_DUPLICATE` | RFC-2027-002 §4.3 |
| R-005 | OAuth authorize 的 `scope` 空格拆分去重后非空，逐项须 ⊆ `installation.granted_capabilities` ∩ Manifest `capabilities` ∩ 白名单，否则 400 `VALIDATION_FAILED`；`redirect_uri` 须为绝对 URI 且非 localhost 必须 `https`；`code_challenge_method` 仅 `S256`（`plain` 拒绝 400）；授权码前缀 `nsec_`、随机 32 字节、只存 SHA-256、TTL 300s、一次性 | `app/oauth.go#Authorize` |
| R-006 | token 交换：`client_id` 必须等于 `plugin_id`；`redirect_uri` 若提供必须与授权时一致；PKCE `S256` 校验（`BASE64URL(SHA256(verifier)) == challenge`）；installation 必须 `enabled`；失败统一 401 `AUTH_UNAUTHENTICATED` 且不消耗授权码（除重放/已用/过期）；成功后标记 `used_at` 并签发 access（`nsat_`，TTL 900s）与 refresh（`nsrt_`，TTL 30 天） | `app/oauth.go#ExchangeToken` |
| R-007 | refresh 轮换：旧 refresh 置 `revoked_at`，新对 `rotated_from` 指向旧 refresh id，scope 保持不变且须仍 ⊆ 当前 granted ∩ Manifest capabilities；已撤销 refresh 重放 → 撤销该 installation 全部令牌并返回 401；过期返回 401 `AUTH_TOKEN_EXPIRED` | `app/oauth.go#exchangeRefresh` |
| R-008 | 撤销：管理员（`extensions:manage`）或扩展自身 access token 提交 `{token}`；按 token hash 定位（须与调用方 installation 匹配，否则幂等 no-op）；撤销该 installation 全部未撤销令牌；未知 token 幂等 204 | `app/oauth.go#Revoke` |
| R-009 | 令牌解析：`Authorization: Bearer nsat_...` → SHA-256 查 `extension.tokens(kind=access)` → 已撤销 401 `AUTH_UNAUTHENTICATED`、已过期 401 `AUTH_TOKEN_EXPIRED` → installation 状态非 `enabled` 403 `EXT_PLUGIN_DISABLED`；租户仅来自令牌绑定行 | `app/oauth.go#AuthenticateAccessToken` |
| R-010 | KV：key 匹配 `^[A-Za-z0-9_.:-]{1,200}$`；value 任意 JSON 且不得缺失（`null` 合法），单值 ≤ 64 KiB；`ttl_seconds` 1..2592000；读时 `expires_at <= now()` 视为不存在（GET 404、列表不返回）；写前清理过期条目；每 installation 上限 1000 条（不含被覆盖的 key），超出 413 `EXT_QUOTA_EXCEEDED`；列表按 key 升序、`prefix` 前缀（LIKE 转义 `%_\`）、游标 `key > cursor`、`limit` 1..100 默认 20 | `app/data.go`、`domain/lifecycle.go` |
| R-011 | Records：collection 必须匹配 `^[a-z][a-z0-9_]{0,63}$` 且在 Manifest `data.records` 声明，否则 400 `EXT_COLLECTION_UNKNOWN`；`data` 必须为 JSON 对象（≤ 64 KiB），按声明的 JSON Schema 校验（失败 400 `VALIDATION_FAILED`）；每 collection 上限 1000 条，超出 413 `EXT_QUOTA_EXCEEDED`；创建 201；列表 `created_at DESC, id DESC` 游标分页（`limit` 1..100 默认 20）；PATCH 为整体替换 `data`；DELETE 不存在也 204 | `app/data.go#Record*` |
| R-012 | 隔离：KV/Records 行同时绑定 `tenant_id + installation_id + plugin_id`；任何读写带这三者条件（另加 collection/id）；跨 installation 或跨租户一律 404 `NOT_FOUND`；令牌无法指定/覆盖租户 | 集成测试 UC-EXT-007 |
| R-013 | 未授权 scope：缺 `storage:kv` 调 KV 或缺 `storage:records` 调 Records → 403 `AUTH_INSUFFICIENT_SCOPE`；同时 `slog.Warn("extension_scope_denied", tenant_id, installation_id, plugin_id, required_scope, path, request_id)` 并写审计 `security.access_denied`（`resource_type=extension_scope`，`resource_id=installation_id`，`after={scope,path,method}`） | `http/handlers.go#requireScope` |
| R-014 | 幂等：Admin 写操作、OAuth authorize、KV PUT、Records POST/PATCH 走 `platform.idem`（复用 `Idempotency-Key`，同键不同请求 409 `CONFLICT_IDEMPOTENCY`）；KV/Records DELETE 校验 `Idempotency-Key` 必填后天然幂等；缺失 `Idempotency-Key` → 400 `VALIDATION_REQUIRED_FIELD` | `platform/httpx.RunIdempotent` |
| R-015 | 请求体严格解码：未知字段 400 `VALIDATION_FAILED`，尾随内容拒绝，大小上限 1 MiB | `http/handlers.go#decodeStrict` |
| R-016 | 审计（`platform.audit_logs`）：`extension.installed`、`extension.enabled`、`extension.disabled`（含 `revoked_tokens`）、`extension.uninstalled`（含 `data_disposition`、`data_deleted`）、`extension.oauth.authorized`、`extension.oauth.revoked`；actor 管理员为 `admin` + actorID，扩展自身撤销为 `plugin` + installationID；资源为 installation id | `app/service.go#audit`、`app/oauth.go` |
| R-017 | 内嵌 Manifest schema：`domain/plugin_schema.go` 保存 `plugin.schema.json` 逐字节副本及 SHA-256 常量 `34499784a45b9d921bc1da00f637a0db2b7f62767223cb37913ad82bea7aab85`，单测校验内嵌副本摘要 | 见 §11；容器不挂载共享仓库，故不写跨仓库运行时读取 |

## 6. 状态机与生命周期

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| （无记录） | `POST /api/admin/v1/extensions`（安装） | `installed` | Manifest 校验通过；写入 manifest/capabilities/granted；审计 `extension.installed`；不发 token |
| `uninstalled` | 安装同 `plugin_id` | `installed` | 复用同一行（同一 `id`）；清空残留 KV/Records 与授权码；重置 `enabled_at/disabled_at/uninstalled_at`；审计 `extension.installed`（`reinstalled=true`） |
| `installed` | `enable` | `enabled` | 记录 `enabled_at`；审计 `extension.enabled` |
| `installed` | `DELETE`（卸载） | `uninstalled` | 按 disposition 删除/保留数据；审计 `extension.uninstalled` |
| `disabled` | `enable` | `enabled` | 记录 `enabled_at`（旧令牌不恢复）；审计 `extension.enabled` |
| `disabled` | `DELETE`（卸载） | `uninstalled` | 同上 |
| `enabled` | `disable` | `disabled` | Kill Switch：撤销全部 access/refresh token；记录 `disabled_at`；审计 `extension.disabled` |
| `enabled` | `DELETE`（卸载） | `uninstalled` | 撤销全部令牌、删除授权码、按 disposition 处理数据；审计 `extension.uninstalled` |
| `installed` | `disable` / `enabled` | — | 409 `CONFLICT_STATE` |
| `disabled` | `disable` | — | 409 `CONFLICT_STATE` |
| `uninstalled` | `enable` / `disable` / `DELETE` | — | 409 `CONFLICT_STATE` |
| 其它 / 不存在 | 任意迁移动作 | — | 404 `NOT_FOUND` |

状态枚举沿用契约：`discovered | installed | enabled | disabled | upgrading | uninstalled`；v0.1 仅使用 `installed/enabled/disabled/uninstalled` 四态，`discovered`/`upgrading` 留给后续波次（`status` 列表过滤接受全部枚举值）。

## 7. 数据模型

- 新增/修改实体与字段（迁移 `api/migrations/20270101000014_extension_init.sql`，`-- owner: extension`，仅创建并操作 `extension` schema；所有表含 `tenant_id UUID NOT NULL`、主键 `(tenant_id, id)`、唯一约束首列 `tenant_id`，ADR-012）：
  - `extension.installations`：`tenant_id, id` PK；`UNIQUE (tenant_id, plugin_id)`（同租户同 plugin 仅一行，卸载后重装复用）；列：`plugin_id, name, version, runtime_type, status, manifest jsonb, capabilities jsonb, granted_capabilities jsonb, data_disposition, source, installed_by uuid, installed_at, updated_at, enabled_at, disabled_at, uninstalled_at`。
  - `extension.oauth_codes`：`tenant_id, id` PK；`UNIQUE (tenant_id, code_hash)`；列：`installation_id, code_hash, redirect_uri, state, code_challenge, code_challenge_method CHECK (code_challenge_method = 'S256'), scopes jsonb, expires_at, used_at, created_at`。
  - `extension.tokens`：`tenant_id, id` PK；`UNIQUE (tenant_id, token_hash)`；列：`installation_id, kind CHECK (kind IN ('access','refresh')), token_hash, scopes jsonb, expires_at, revoked_at, rotated_from, created_at`。
  - `extension.kv_entries`：`tenant_id, id` PK；`UNIQUE (tenant_id, installation_id, key)`；列：`installation_id, plugin_id, key, value jsonb, expires_at, created_at, updated_at`。
  - `extension.records`：`tenant_id, id` PK；列：`installation_id, plugin_id, collection, data jsonb, created_at, updated_at`；索引 `(tenant_id, installation_id, plugin_id, collection, created_at DESC, id DESC)`。
- 数据所有权/模块归属：`extension` schema 归 `api/internal/extension` 独占；不提供任何直接 SQL/DDL 给扩展。
- 迁移/兼容要求：新 schema 无存量数据；`-- +goose Down` 删除 `extension` schema 全部表；集成测试 harness 的 DROP SCHEMA 列表已含 `extension`。
- 审计/保留/隐私：审计写 `platform.audit_logs`；令牌/授权码仅存 SHA-256；`data.disposition` 默认 `retain`（Manifest 未声明时），卸载 `delete` 删除该 installation 的 KV/Records，`retain` 保留行但不可访问，重装时清空。
- 扩展数据是否走 Extension Data API：是（KV/Records），不分配独立 schema。
- Feature Flag：无。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | `GET /api/admin/v1/extensions`（`adminListExtensions`） | `niceshoply-admin-v1` 1.0.0 | `extensions:manage`；query `status`、`limit`(1..100 默认 20)、`cursor`；`installed_at DESC, id DESC` 游标 |
| API | `POST /api/admin/v1/extensions`（`adminInstallExtension`） | 同上 | `extensions:install`；`ExtensionInstallRequest`；`Idempotency-Key` 必填；201 |
| API | `GET /api/admin/v1/extensions/{installationId}`（`adminGetExtension`） | 同上 | `extensions:manage`；200 / 404 |
| API | `POST /api/admin/v1/extensions/{installationId}/enable`（`adminEnableExtension`） | 同上 | `extensions:manage`；`Idempotency-Key` 必填；200 / 404 / 409 `CONFLICT_STATE` |
| API | `POST /api/admin/v1/extensions/{installationId}/disable`（`adminDisableExtension`） | 同上 | `extensions:manage`；`Idempotency-Key` 必填；200 / 404 / 409 `CONFLICT_STATE` |
| API | `DELETE /api/admin/v1/extensions/{installationId}`（`adminUninstallExtension`） | 同上 | `extensions:manage`；`Idempotency-Key` 必填；200 `status=uninstalled` / 404 / 409 |
| API | `POST /api/ext/v1/oauth/authorize` | `niceshoply-extension-api-v1` 1.0.0 | 管理员 `extensions:install`；`Idempotency-Key` 必填；201 `OAuthAuthorizeResponse` |
| API | `POST /api/ext/v1/oauth/token` | 同上 | 公开（凭授权码/PKCE/refresh token）；`application/x-www-form-urlencoded`；200 `ExtensionTokenResponse` |
| API | `POST /api/ext/v1/oauth/revoke` | 同上 | 管理员 `extensions:manage` 或扩展自身 Bearer access token；204 |
| API | `GET /api/ext/v1/installations/{installationId}` | 同上 | 扩展 Bearer 仅可读自己；管理员 `extensions:manage` 可读当前租户任意；`capabilities` 返回 granted 摘要 |
| API | `GET/PUT/DELETE /api/ext/v1/data/kv/{key}`、`GET /api/ext/v1/data/kv` | 同上 | scope `storage:kv`；PUT 请求 `{value, ttl_seconds?}`，响应 `KvEntry`；列表 `KvList` |
| API | `GET/POST /api/ext/v1/data/records/{collection}`、`GET/PATCH/DELETE /api/ext/v1/data/records/{collection}/{recordId}` | 同上 | scope `storage:records`；POST/PATCH 请求 `RecordInput{data}`，响应 `Record` / `RecordList` |
| API | `POST /api/ext/v1/slot-session`（`createAdminSlotSession`） | `niceshoply-extension-api-v1` 1.0.0 | 管理员 JWT + `extensions:manage`；`SlotSessionRequest` → 200 `SlotSession`（scope `admin:slot`，TTL 300s，`nsss_` token，DB 只存 hash）；W13（M2-01b）实现，见 `extension-webhooks-slots.md` |
| API | `POST /api/ext/v1/theme-block-session`（`createThemeBlockSession`） | `niceshoply-extension-api-v1` 1.0.0 | **公开端点**（契约无 security，由 Storefront 服务端调用）；`ThemeBlockSessionRequest` → 200 `ThemeBlockSession`（scope `theme_ext`，TTL 300s，`nstb_` token，DB 只存 hash）；W40 实现，见 `extension-webhooks-slots.md` R-016 |
| API（本轮不实现） | `POST /api/ext/v1/data/objects/presign-upload`、`presign-download`、`DELETE /api/ext/v1/data/objects` | 同上 | 不注册路由（404）；后续波次另发 RFC（对象存储已由后续波次实现，见 `extension-objects.md`） |
| Event | — | — | 本轮不发布领域事件（审计写 `platform.audit_logs`） |
| Webhook | — | — | 后续波次 |

错误码：

| HTTP | 错误码 | 场景 |
|---|---|---|
| 400 | `VALIDATION_FAILED` | Manifest Schema/语义校验失败（`details[].field/reason`）；OAuth 参数/scope/redirect_uri 非法；KV key/ttl 非法；Record schema 校验失败；未知请求字段；非法 status 过滤 |
| 400 | `VALIDATION_REQUIRED_FIELD` | 缺失必填字段（`manifest`、`value`、`data`、`grant_type`、`code`、`code_verifier`、`Idempotency-Key` 等） |
| 400 | `VALIDATION_INVALID_FORMAT` | 路径参数格式非法（非法 UUID / 非法状态码参数等） |
| 400 | `EXT_COLLECTION_UNKNOWN` | Records collection 未在 Manifest `data.records` 声明 |
| 401 | `AUTH_UNAUTHENTICATED` | 缺失/伪造/已撤销令牌；OAuth token 交换失败（code 无效/已用/过期、PKCE 错误、client_id/redirect_uri 不匹配、installation 非 enabled） |
| 401 | `AUTH_TOKEN_EXPIRED` | access token 过期；refresh token 过期 |
| 403 | `AUTH_FORBIDDEN` | Admin 缺少 `extensions:install` / `extensions:manage` |
| 403 | `AUTH_INSUFFICIENT_SCOPE` | 令牌缺少 `storage:kv` / `storage:records`（同时记录安全日志与审计） |
| 403 | `EXT_PLUGIN_DISABLED` | 令牌有效但所属 installation 非 `enabled`（理论上在 disable 时已被撤销，兜底） |
| 404 | `NOT_FOUND` | installation / KV key / record 不存在或属于其它租户/installation |
| 409 | `CONFLICT_DUPLICATE` | 同租户同 `plugin_id` 已安装且未卸载 |
| 409 | `CONFLICT_STATE` | 非法生命周期迁移；对 `uninstalled` installation 发起 OAuth authorize |
| 409 | `CONFLICT_IDEMPOTENCY` | 同 `Idempotency-Key` 不同请求 |
| 413 | `EXT_QUOTA_EXCEEDED` | KV 条目数/单值大小超限；Records 单 collection 条数/单条大小超限 |

## 9. 边界与失败处理

- 幂等/并发：Admin 写操作与扩展数据写操作使用 `platform.idem`（`platform.idempotency_keys`，按租户 + scope + 键隔离，指纹不同 409）；安装与生命周期迁移在事务内 `SELECT ... FOR UPDATE` 序列化同 plugin/installation 并发；KV PUT 通过 `UNIQUE (tenant_id, installation_id, key)` + `ON CONFLICT DO UPDATE` 保证并发幂等；配额检查与写入同事务（极端并发下可能短暂超出 1 条，v0.1 接受）。
- 超时/重试/补偿/对账：授权码 5 分钟、access 15 分钟、refresh 30 天；过期行不做后台清理（惰性判定），KV 过期条目在下一次写入或读取时过滤/清理；无跨服务补偿。
- 降级：本模块仅依赖 PostgreSQL；无外部依赖降级。
- 安全/越权/输入校验：租户上下文仅来自 Admin JWT 或令牌绑定的 installation 行，绝不读取请求头/参数中的租户；所有 SQL 参数化；`decodeStrict` 拒绝未知字段；响应不包含 manifest 原文、hash、token 明文；令牌/授权码 `crypto/rand` 32 字节，只存 SHA-256；PKCE 仅 S256。
- 依赖系统故障：数据库不可用返回 500（既有 `apperr` 约定）；令牌校验失败不放行。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态（known_failure/passing） |
|---|---|---|---|---|---|
| UC-EXT-001 | 管理员有 `extensions:install`/`manage` | 提交合法 remote/sidecar/wasm Manifest 与非法 Manifest | 合法 201 `installed`、非法 400 `VALIDATION_FAILED` 带 details、重复 409、无权限 403、列表游标分页 | `niceshoply/api/tests/integration/extension_test.go#TestExtensionInstallAndManifestValidation`；`.../internal/extension/domain/manifest_test.go#TestValidateManifestRejectsInvalid` 等 | passing |
| UC-EXT-002 | 已安装扩展 | 非法迁移、启用、禁用（Kill Switch）、再启用、卸载（delete/retain）、重装 | 非法迁移 409；禁用后令牌 401；卸载撤销令牌并按 disposition 删/留数据；重装复用行并清空残留；审计落库 | `.../integration/extension_test.go#TestExtensionLifecycleKillSwitchUninstallAudit`；`.../domain/lifecycle_test.go#TestCanTransition` | passing |
| UC-EXT-003 | 已启用 remote 扩展 | authorize → token 交换 → code 重放 → refresh 轮换与旧 token 重放 → 管理员/扩展撤销 | 仅 S256、PKCE 失败不消耗 code、code 一次性、refresh 轮换且重放撤销整链、撤销后 access 失效 | `.../integration/extension_test.go#TestExtensionOAuthAuthorizationCodeAndRefresh`；`.../domain/lifecycle_test.go#TestPKCES256` | passing |
| UC-EXT-004 | 已启用扩展，分别持仅 `storage:kv` / 仅 `storage:records` / 过期 / 伪造令牌 | 调 KV 与 Records | 缺 scope 403 `AUTH_INSUFFICIENT_SCOPE` + 安全审计；伪造/缺失 401；过期 401 `AUTH_TOKEN_EXPIRED` | `.../integration/extension_test.go#TestExtensionScopeEnforcement`；`.../domain/lifecycle_test.go#TestParseScopesJoinAndSubset` | passing |
| UC-EXT-005 | 持 `storage:kv` 令牌 | PUT/GET/列表/前缀/游标/DELETE/非法 key/TTL 过期/配额 | 读写一致；key 升序游标；过期 404 且不列出；非法 key 400；超配额 413 `EXT_QUOTA_EXCEEDED` | `.../integration/extension_test.go#TestExtensionKVAPI`；`.../domain/lifecycle_test.go#TestKVKeyValidation` | passing |
| UC-EXT-006 | 持 `storage:records` 令牌，Manifest 声明 `notes` collection schema | 创建（合法/非法）、分页、读取、PATCH、DELETE、未声明 collection、配额 | 合法 201、非法 400、未声明 400 `EXT_COLLECTION_UNKNOWN`、分页与 CRUD、超配额 413 | `.../integration/extension_test.go#TestExtensionRecordsAPI`；`.../domain/manifest_test.go#TestRecordJSONSchemaValidation` | passing |
| UC-EXT-007 | 租户 A 与租户 B 各有 installation 与令牌，同租户另有第二 installation | 交叉读写 KV/Records/installation | 各自仅见自身数据；跨租户/跨 installation 404；DB 行绑定正确租户与 installation | `.../integration/extension_test.go#TestExtensionTenantAndInstallationIsolation` | passing |
| UC-EXT-008 | 扩展令牌、管理员（manage/无权限/跨租户） | GET `/api/ext/v1/installations/{id}` 与 Admin 详情 | 扩展仅读自己（他人 404）；管理员可读本租户任意；无权限 403；未认证 401；跨租户 404 | `.../integration/extension_test.go#TestExtensionInstallationReadPermissions` | passing |

## 11. 测试与证据

- 单元测试（`api/internal/extension/domain/`）：`manifest_test.go`（`TestValidateManifestAcceptsValidRuntimes`、`TestValidateManifestRemoteEffectiveDispositionAndRecords`、`TestValidateManifestRejectsInvalid`、`TestValidateManifestRejectsMalformedInput`、`TestEmbeddedPluginSchemaChecksum`、`TestSemVerAndCompatibilityRange`、`TestRecordJSONSchemaValidation`）；`lifecycle_test.go`（`TestCanTransition`、`TestValidStatus`、`TestParseScopesJoinAndSubset`、`TestPKCES256`、`TestValidateCodeChallengeOnlyS256`、`TestTokenGenerationAndHash`、`TestKVKeyValidation`、`TestCollectionValidation`、`TestRedirectURIStateValidation`、`TestCapabilityWhitelistAndQuotas`）。
- 集成/契约/E2E：`api/tests/integration/extension_test.go`（`//go:build integration`，8 个顶层用例见 §10）。
- Parity fixture：内嵌 schema 摘要常量与 `contracts/manifests/plugin.schema.json` 一致（`TestEmbeddedPluginSchemaChecksum` 校验内嵌副本 SHA-256 = `34499784a45b9d921bc1da00f637a0db2b7f62767223cb37913ad82bea7aab85`；容器仅挂载 `niceshoply/api`，无法在单测/集成测试内直接读取共享仓库文件，契约文件更新时需同步该常量与副本，后续可改为代码生成）。
- 安全/性能/可访问性：scope 越权 403 + `security.access_denied` 审计；伪造/过期/撤销令牌 401；租户隔离集成测试；本模块无 UI。
- 手动验证（如有）：`docker run ... go test -tags=integration -run TestExtension ./tests/integration/...`。
- 命令：`verify-api.ps1 -Database niceshoply_w6 -Integration` / `verify-arch.ps1` / `gofmt -l .`。

## 12. 指标与告警

- 业务指标：各租户安装/启用扩展数（来自 `extension.installations`）；KV/Records 条目数；OAuth 授权次数（审计 `extension.oauth.authorized`）。
- 技术指标：`extension_scope_denied` 日志计数；OAuth token 交换失败率；refresh 重放（整链撤销）次数；配额 413 次数。
- 审计日志：`extension.installed`、`extension.enabled`、`extension.disabled`、`extension.uninstalled`、`extension.oauth.authorized`、`extension.oauth.revoked`、`security.access_denied`（`resource_type=extension_scope`）。
- 告警条件：`extension_scope_denied` 或 refresh 重放短时激增；`AUTH_TOKEN_EXPIRED` 异常激增；建议后续接入指标采集后配置（本轮仅日志/审计）。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| 内嵌 `plugin.schema.json` 与共享契约的同步方式（当前 SHA-256 常量 + 人工同步，建议 `go:generate` 或 CI 校验） | lead | M2 后续波次 |
| 授权码/令牌按全局 SHA-256 hash 定位行（不先带 `tenant_id` 条件），行内绑定租户，是否需额外审计说明 | lead | 评审确认 |
| 配额并发下可能短暂超出 1 条（无 advisory lock） | lead | 后续波次 |
| 扩展升级/回滚、Webhook、Admin Slot、objects presign、Sidecar/WASM 运行时 | lead | M2 后续波次（M2-01b/c/d、M2-05）；其中 Webhook/Admin Slot 已由 M2-01b 实现、`POST /api/ext/v1/theme-block-session` 已由 W40 实现（见 `extension-webhooks-slots.md`） |
| `GET /api/ext/v1/installations/{id}` 中 `capabilities` 字段按契约仅能返回 granted_capabilities 摘要（契约无独立 granted 字段），如需完整申请/授权对照需扩展契约 | lead | 评审确认 |
