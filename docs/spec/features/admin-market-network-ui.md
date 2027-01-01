# 功能规格：Admin 后台应用市场（Market）与网络连接（Network Connector）界面

- 需求 ID：`REQ-MARKET-005`（Market 搜索/浏览/详情）、`REQ-MARKET-006`（下载/更新检查/授权；离线可降级）、`REQ-NICESHOPLY-053`（扩展宿主与插件生态）、`REQ-NICESHOPLY-054`（主题运行时与生命周期）、`REQ-NICESHOPLY-056`（Network Connector 客户端）
- 所属系统/产品目录：`niceshoply` / `niceshoply/admin`
- 状态：In Progress（实现完成并通过 `verify-web.ps1 -App admin -Test -Build` 与 `verify-arch.ps1`；UC-ADMIN-006/007 待 lead 合并进 `docs/spec/traceability.yaml` 后转 Verified）
- 版本：v0.1（W41 / 波次 4）
- 负责人/评审人：W41（实现）/ lead（评审）
- 关联契约：`niceshoply-shared/contracts/openapi/niceshoply-admin-v1.yaml`（`GET /api/admin/v1/market/listings`、`POST /api/admin/v1/themes/market`、`ExtensionPackageRequest.source_type=market` + `market_listing_id`/`market_version`、tag `network-connector` 四个端点；schema `MarketListing`、`MarketListingList`、`ThemeMarketInstallRequest`、`NetworkConnectorStatus`、`NetworkConnectorConnectRequest`、`NetworkConnectorSyncAccepted`）
- 关联 ADR/RFC/TASK：RFC-2027-007（Network Connector 契约）、RFC-2027-008（Market 契约）、ADR-012（tenant_id）、ADR-013（扩展三层模型）、ADR-014（主题受限 DSL）；关闭债务 `DEBT-M5-004`（Market 管理前端）与 `DEBT-M4-004`（Network Connector 管理前端）
- 关联 UC：`UC-ADMIN-006`（Market 浏览与安装界面）、`UC-ADMIN-007`（Network Connector 状态与操作界面）
- 关联文档：`docs/spec/features/market-integration.md`（W37 后端）、`docs/spec/features/network-connector.md`（W30 后端）、`docs/spec/features/admin-extensions-ui.md`（W20 包管理界面）、`docs/spec/features/admin-themes-ui.md`（W24 主题管理界面）

## 1. 背景与目标

- 用户/业务问题：
  1. W37 落地了 Market 后端（列表代理、主题市场安装、扩展包 `source_type=market`）但 admin 无界面（`DEBT-M5-004`），管理员只能直接调用 API 浏览市场、安装主题/扩展；
  2. W30 落地了 Network Connector 客户端与 4 个管理端点，但 admin 无管理页（`DEBT-M4-004`），绑定/断开/同步只能通过 API 与审计观察。
- 本功能目标（仅改 `niceshoply/admin/**` 并新增本规格、UC 卡与报告）：
  1. `admin/lib/market.ts`：Market 浏览/安装的纯函数与 API 封装（类型、`listMarketListings`、`installThemeFromMarket`、`buildMarketPackageRequest`、`mergeMarketListings`、`marketErrorMessage`/`marketResultError`、`isMarketListingType`/`isUuid`/`isSemVer` 等）；
  2. `admin/lib/network-connector.ts`：Connector 状态/操作封装（`NetworkConnectorStatus`、`getNetworkConnectorStatus`、`connectNetworkConnector`、`disconnectNetworkConnector`、`syncNetworkConnector`、`validateConnectForm`、`buildConnectRequest`、`connectorErrorMessage`、`connectorStateLabel`、`canConnect`/`canSync`/`canDisconnect` 等）；
  3. 新增页面 `/market`（应用市场）与 `/network-connector`（网络连接）；`/extensions` 新增 `market` 来源并支持从查询参数预填；`/themes` 新增「从市场安装主题」入口；`AdminHeader` 新增「应用市场」「网络连接」导航；
  4. 新增 `admin/tests/market.test.ts`（18 个 `node:test` 用例）与 `admin/tests/network-connector.test.ts`（15 个用例），接入 `tsconfig.test.json` 与 `package.json` 的 `test` 脚本（不新增依赖）。
- 成功度量（可观察）：`verify-web.ps1 -App admin -Test -Build` 输出 `typecheck OK` / `test OK`（117 tests，117 pass，既有 84 用例不回归）/`build OK`；`verify-arch.ps1` 输出 `archcheck: OK (0 warning(s))`；`UC-ADMIN-006/007` 的 33 个测试名与源码 `test('…')` 逐字一致。

## 2. 非目标

- 不实现 Market 开发者/运营能力、计费/授权校验（沿用 `DEBT-M5-001`），不实现更新检查/自动升级（`DEBT-M5-002`）；
- 不在本地收窄列表代理 `limit` 语义为 1..100：`listMarketListings` 按调用方传入值透传；页面固定 20 条/页，`validateMarketListLimit` 仅对页面可选项做 1..50 的前置校验（`DEBT-M5-005` 仍在）；
- 不实现 Network Connector 的节点密钥轮换、事件重放、多连接或退避参数配置（沿用 `DEBT-M4-001..003`）；
- 不新增后端端点、不改契约、不改 `api/**`、`niceshoply-shared/**`、`storefront/**`；不改 `docs/spec/traceability.yaml`、`docs/ai/debt.md`、`CHANGELOG.md`、`README.md`、`docs/ai/INDEX.md`；
- 不新增 npm 运行时依赖；不改 `admin/lib/api.ts`、`lib/pagination.ts`、`lib/format.ts`、`lib/media.ts`、`app/globals.css`。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 管理员（`extensions:manage` 或 `themes:manage`，含 super_admin） | 打开 `/market` 浏览/搜索 Market 已发布条目（`GET /api/admin/v1/market/listings` 任一权限可读） | 无对应权限时被后端 403 `AUTH_FORBIDDEN`（列表代理 403 时写 `security.access_denied` 审计） |
| 管理员（`themes:manage`） | 在 `/market` 弹层或 `/themes` 的「从市场安装主题」调用 `POST /api/admin/v1/themes/market` | 安装后不会自动激活，仍需 `activate`/`preview` |
| 管理员（`extensions:install`） | 在 `/extensions` 选择「应用市场（market）」来源安装/升级扩展包（`POST /api/admin/v1/extensions/{id}/upgrade` 的升级弹层同样支持 market） | 只有 `extensions:manage` 无 `extensions:install` 时安装/升级被拒绝 |
| 管理员（`network-connector:manage`） | 打开 `/network-connector` 查看状态、`connect`、`disconnect`、`sync` | 无权限 403 `AUTH_FORBIDDEN`；未认证 401 `AUTH_UNAUTHENTICATED`（页面跳转 `/login`） |
| 未启用 Connector 的部署（`NETWORK_CONNECTOR_ENABLED=false`） | 只读状态（`enabled=false, state=disabled`）与 disconnect（幂等 200） | connect 返回 409 `NETWORK_CONNECTOR_DISABLED`；sync 返回 409 `CONFLICT_STATE`；页面显示配置提示 |

权限点：`extensions:manage`、`extensions:install`、`themes:manage`、`network-connector:manage`（`super_admin` 放行由后端 `HasPermission` 决定）。

## 4. 用户流程与交互

### 4.1 应用市场 `/market`

1. 前置条件：管理员已登录（`localStorage['niceshoply.admin_token']`）；后端已配置 `MARKET_BASE_URL`（未配置时列表返回 503 `MARKET_UNAVAILABLE`，页面显示中文提示与「重试」，本地安装与交易不受影响）。
2. 筛选/搜索：
   - 类型下拉：全部类型 / 插件（plugin） / 主题（theme）；切换即重新加载第一页并清空游标；`/market?type=theme`（从 `/themes` 的「浏览应用市场」进入）在客户端读取查询串预选类型；
   - 关键词输入（`maxLength=200`）+「搜索」：提交前 `validateMarketSearchText` 校验 ≤ 200 字符；关键词去首尾空白后作为 `q` 发送（空串不发送）；与当前 `q` 相同时直接重载；「清空」按钮复位关键词。
3. 列表（表格）：条目（`name`、`identifier`、`summary`、`id`、`category`）、类型徽标（`marketListingTypeLabel` / `marketListingTypeBadgeClass`）、开发者（`developer.name`）、最新版本（`latest_version` 为空显示「—」）、兼容范围（`compat_range`）、许可（`license`）、更新时间（`formatDateTime`）、操作。
4. 游标分页：`next_cursor` 非空显示「加载更多」，带 `cursor` 请求下一页并用 `mergeMarketListings`（复用 `mergeUniquePage`）按 `id` 去重拼接；空态按「关键词 / 类型 / 无筛选」区分提示；加载中显示「加载中…」；错误态显示中文错误 + 「重试」。
5. 主题条目「安装主题」：打开弹层，`version` 输入框预填 `listing.latest_version ?? ''`（契约 `ThemeMarketInstallRequest` 要求 `version` 必填，不能省略）；提交前 `validateThemeMarketInstall` 校验 `market_listing_id`（UUID）与 `version`（SemVer）；`installThemeFromMarket` → `POST /api/admin/v1/themes/market`（JSON `{market_listing_id, version}` + `Idempotency-Key`）：
   - 201：提示「已从应用市场安装主题 theme_key@version（未自动激活，请到「主题」页预览或激活）」并提供前往 `/themes/{theme_id}` 的链接；
   - 200：提示「主题版本已存在（幂等）：theme_key@version（未自动激活…）」；
   - 404 `MARKET_LISTING_NOT_FOUND` / 409 `THEME_CHECKSUM_MISMATCH` / 409 `CONFLICT_DUPLICATE` / 503 `MARKET_UNAVAILABLE` / 400 `VALIDATION_FAILED`（details 字段清单）等经 `marketResultError` 中文展示在弹层内；提交中禁用按钮与关闭（双击守卫）。
6. 插件条目「安装扩展」：`<a href>` 跳转 `/extensions?market_listing_id=<id>&market_version=<latest_version>`（无 `latest_version` 时只带 `market_listing_id`），由扩展页预填 market 来源表单；升级已安装扩展到新版本在 `/extensions` 行内「升级」弹层选择 market 来源并填写 listing id + 版本。
7. 未登录/401：`window.location.href = '/login'`。

### 4.2 扩展页 `/extensions` 与 `ExtensionPackageForm`

- `ExtensionPackageForm` 新增来源选项「应用市场（market）」，字段：`market_listing_id`（必填 UUID）、`market_version`（可选 SemVer）；沿用公共字段 `allow_unsigned`（仅 true 时发送）、`signature`、`granted_capabilities`。
- 校验（`validatePackageDraft`）：market 来源下 `market_listing_id` 必填且为 UUID（`isUuid`），`market_version` 非空时必须为 SemVer（`isSemVer`），不通过不发请求。
- 请求体（`buildPackageRequest`）：market 分支复用 `lib/market.ts` 的 `buildMarketPackageRequest`，只发送 `source_type:'market'`、`market_listing_id`、可选 `market_version`（空白省略）；其它来源不携带 market 字段（契约 `additionalProperties:false`）。
- URL 预填：页面以 `<Suspense>` 包裹内部组件并调用 `useSearchParams()`，挂载后经 `parseMarketInstallQuery` 读取 `market_listing_id` / `market_version`，自动展开「从包安装」并选中 market 来源、填入两字段（只应用一次，不覆盖后续手工编辑）。
- 安装成功 201 提示与既有本地来源一致（`finishPackageInstall`）；升级弹层同样可选 market 来源。

### 4.3 主题页 `/themes` 的「从市场安装主题」

- 标题栏新增「浏览应用市场」（`/market?type=theme`）与「从市场安装主题」按钮；展开表单含 `market_listing_id`（UUID）与 `version`（必填 SemVer）两个输入。
- 提交前 `validateThemeMarketInstall` 本地校验；提交 `installThemeFromMarket` → 201/200 显示 `themeMarketInstallMessage` 并刷新主题列表与当前状态；400/404/409/503 经 `marketResultError` 展示在表单内；401 跳 `/login`；提交中按钮禁用（双击守卫）。

### 4.4 网络连接 `/network-connector`

1. 顶部：标题「网络连接」与权限说明；首次加载 `getNetworkConnectorStatus()` → `GET /api/admin/v1/network-connector`；401 跳 `/login`；其他错误显示中文错误 + 「重试」；「刷新状态」按钮可随时重载。
2. 状态卡片（表格）：`enabled`（已启用/未启用）、`state`（`connectorStateLabel` + `connectorStateBadgeClass`）、`node_id`、`node_name`、`network_base_url`、`connected_at`、`last_heartbeat_at`、`last_sync_at`、`pending_outbox`、`last_error`（非空时红色显示）、`full_sync_generation`；`null` 字段显示「—」（时间字段经 `formatDateTime(null)` 返回「—」）。
3. `enabled=false`：显示「配置提示：Network Connector 未启用」卡片（设置 `NETWORK_CONNECTOR_ENABLED=true`、`NETWORK_CONNECTOR_SECRET_KEY`（base64 32 字节）、`STOREFRONT_PUBLIC_URL` 后重启；说明 connect 返回 409 `NETWORK_CONNECTOR_DISABLED`、sync 返回 409 `CONFLICT_STATE`、disconnect 幂等）；不显示 connect 表单与操作按钮。
4. 未连接（`enabled=true, state=disconnected`）：显示 connect 表单（`network_base_url`、`binding_code`、`node_name`、`official_domain`）；前端 `validateConnectForm` 校验（https-only、无 userinfo/query/fragment/path、长度上限、可选 official_domain 格式）；提交 `connectNetworkConnector`（`buildConnectRequest` 规范化请求体）→ 200 后用返回状态刷新卡片、清空表单并提示已连接（节点名、基址、generation）；409 `CONFLICT_STATE` / 503 `NETWORK_UNAVAILABLE` / 400 `VALIDATION_FAILED`（details 字段清单）/ 500 `INTERNAL_ERROR` 在表单内展示。
5. 已连接（`connected`）或异常（`error`）：显示「立即同步」与「断开连接」：
   - 「立即同步」仅 `connected` 可用（`canSync`），`error` 状态禁用并说明需先断开重连；`syncNetworkConnector` → 202 `{queued:true}` 提示已入队，稍后刷新状态查看 `full_sync_generation` / `last_sync_at`；409 `CONFLICT_STATE` 等中文提示在通知区展示；
   - 「断开连接」`connected`/`error` 可用（`canDisconnect`），点击后 `window.confirm` 二次确认（说明清除凭据、停用未发送批次、远端撤销尽力而为）；`disconnectNetworkConnector`（空 body）→ 200 更新状态并提示（若 `last_error` 保留远端撤销失败提示则一并显示）；`error` 状态额外展示异常处理说明。
6. 双击守卫与幂等键复用：所有写操作在 `busy` 非空时直接返回且按钮 `disabled`；页面用 `idemKey()` 为「动作 + 规范化请求体」生成 Idempotency-Key（通过 `ConnectorWriteOptions.idempotencyKey` 显式传给 lib），失败重试（同动作同请求体）复用同一键，成功后清除（避免回放到过期响应）。
7. 响应式/可访问性：表单 label 使用 `htmlFor`；错误用 `role="alert"`，通知用 `role="status"`；沿用现有 `.card` / `.row` / `.badge` / `.modal` 样式，无新增 CSS。

### 4.5 导航

`AdminHeader` 在「主题」与「特性开关」之间新增「应用市场」`/market` 与「网络连接」`/network-connector`；`/extensions` 标题栏新增「应用市场」链接；`/market` 标题栏提供「主题」「扩展」链接；`/themes` 提供「浏览应用市场」。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | `listMarketListings({type,q,cursor,limit})` 调 `GET /api/admin/v1/market/listings`，查询参数顺序 `type,q,limit,cursor`；空 type/q/cursor 不编码；q 去空白；limit 默认 20 并透传调用方值；200 时 items 非数组归一为 `[]`、next_cursor 空串/null 归一为 `null`；非 200 原样返回 | `admin/lib/market.ts`、契约 tag `market` |
| R-002 | 列表 `limit` 页面固定 20（`MARKET_LISTINGS_PAGE_SIZE`）；`MARKET_LISTINGS_MAX_LIMIT=50` 与 `validateMarketListLimit`（1..50 整数）仅做页面前置校验；admin 契约 1..100 与 Market 上限 50 的差异保持透传语义（`DEBT-M5-005`） | 契约 `GET /market/listings`、`DEBT-M5-005` |
| R-003 | `isMarketListingType` 仅接受 `plugin`/`theme`；`isUuid` 接受大小写与首尾空白的 8-4-4-4-12 UUID；`isSemVer` 使用与 `lib/extensions.ts` 一致的 SemVer 正则；`validateMarketSearchText` 按 Unicode 字符数限制 ≤ 200 | `admin/lib/market.ts`、后端 `market.go` 本地校验 |
| R-004 | 主题市场安装请求体为契约 `ThemeMarketInstallRequest`：`{market_listing_id, version}` 两项**均必填**（`additionalProperties:false`，无 `market_version`/`activate` 字段）；本地 `validateThemeMarketInstall` 校验 UUID 与 SemVer，不通过返回 `status=0` 且不发请求；`installThemeFromMarket` 走 `api()` POST + `idem:true`（`Idempotency-Key`） | 契约 `/api/admin/v1/themes/market`、`api/internal/theme/http/handlers.go#installFromMarket` |
| R-005 | 主题市场安装 201 提示「已从应用市场安装主题 theme_key@version（未自动激活…）」、200 提示「主题版本已存在（幂等）…」；**不自动激活**（`active/previous/preview` 指针不变），完成后提供 `/themes/{theme_id}` 链接；页面不提供 `activate` 参数 | 契约描述、`themeMarketInstallMessage` |
| R-006 | 扩展市场请求体 `buildMarketPackageRequest(listingId, version?)` 输出 `{source_type:'market', market_listing_id, market_version?}`（版本空白时省略，由服务端按兼容范围选最高已发布版本）；`ExtensionPackageForm` 的 market 分支复用该函数并叠加 `allow_unsigned`/`signature`/`granted_capabilities`；非 market 来源不携带 market 字段 | 契约 `ExtensionPackageRequest`、`package-management.md` §5.2 R-020 |
| R-007 | 扩展页 URL 预填：`buildExtensionMarketLink` 生成 `/extensions?market_listing_id=…&market_version=…`；`parseMarketInstallQuery` 从 `URLSearchParams` 读取并去空白；预填仅应用一次并自动展开「从包安装」面板 | `admin/app/extensions/page.tsx` |
| R-008 | `marketErrorMessage(code, message?, details?, fallback)` 命中错误码时输出「中文提示（field 与 reason 字段清单）：后端 message」（message 为空/等于提示/等于 code 时省略后缀），未命中依次回退 message、details 清单、fallback；`marketResultError` 从 `ApiResult.data` 提取 `code/message/details`；覆盖 `MARKET_UNAVAILABLE`、`MARKET_LISTING_NOT_FOUND`、`VALIDATION_*`、`RATE_LIMITED`、`CONFLICT_*`、`THEME_CHECKSUM_MISMATCH`、`THEME_STORAGE_UNAVAILABLE`、`EXT_PACKAGE_*`、`EXT_SIGNATURE_*`、`EXT_UNSIGNED_NOT_ALLOWED`、`NOT_FOUND`、`AUTH_*` | `admin/lib/market.ts` |
| R-009 | `getNetworkConnectorStatus` 调 `GET /api/admin/v1/network-connector`；`normalizeNetworkConnectorStatus` 保留契约 11 个字段：可空字段统一 `null`、`pending_outbox` 缺失/负数/非数值归 0、`full_sync_generation` 小于 1 归 `null`、`state` 缺失时 `enabled ? 'disconnected' : 'disabled'` | 契约 `NetworkConnectorStatus`、`api/internal/networkconnector/http/handler.go#toStatusJSON` |
| R-010 | `validateConnectForm`：`network_base_url` 必填、≤2048、可解析 URL、协议仅 `https:`、主机非空、无 userinfo、无 query/fragment、pathname 仅 `''`/`'/'`；`binding_code` 必填 ≤128 字符；`node_name` 必填 ≤120 字符；`official_domain` 可选，填写时小写化后 ≤253 且匹配 `^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$` | 后端 `domain.ValidateConnectInput` |
| R-011 | `buildConnectRequest` 去空白、base URL 去尾部 `/`、`official_domain` 小写且留空时**省略该字段**（服务端按 `STOREFRONT_PUBLIC_URL` 推导） | 契约 `NetworkConnectorConnectRequest` |
| R-012 | 写操作：`connectNetworkConnector` 先本地校验再 POST JSON；`disconnectNetworkConnector`/`syncNetworkConnector` 发送空 body POST（不发送 `Content-Type`）；三者均携带 `Accept`、有 token 时的 `Authorization: Bearer` 与 `Idempotency-Key`；`Idempotency-Key` 缺省由 `idemKey()` 生成，调用方显式传入时校验 16..255 并复用（非法长度返回 `status=0` 不发请求）；401 调用 `redirectToLogin()`（清 token + 跳 `/login`）；失败响应体保留在 `data` 供 `connectorResultError` 读取 | 契约 `IdempotencyKey`、`api/lib/api.ts#idemKey` |
| R-013 | `connectorErrorMessage` 覆盖 `VALIDATION_FAILED`/`VALIDATION_REQUIRED_FIELD`/`VALIDATION_INVALID_FORMAT`/`VALIDATION_OUT_OF_RANGE`/`CONFLICT_STATE`/`CONFLICT_IDEMPOTENCY`/`NETWORK_CONNECTOR_DISABLED`/`NETWORK_UNAVAILABLE`/`RATE_LIMITED`/`INTERNAL_ERROR`/`NOT_FOUND`/`AUTH_*`，组合规则同 R-008；`connectorResultError` 为页面统一入口 | `admin/lib/network-connector.ts` |
| R-014 | 状态辅助：`canConnect` = `enabled && state==='disconnected'`；`canSync` = `enabled && state==='connected'`；`canDisconnect` = `enabled && (connected || error)`（`error` 需先断开再重连）；`connectorStateLabel`/`connectorStateBadgeClass`：disabled 灰、disconnected 蓝、connected 绿、error 琥珀 | 契约 `state` 枚举、`network-connector.md` §3 状态机 |
| R-015 | 页面写操作双击守卫（`busy` 状态 + 处理器提前返回 + 按钮 `disabled`）；断开连接 `window.confirm` 二次确认；失败重试用同一 Idempotency-Key，成功后清除；成功/失败均有中文通知（`role="status"` 或表单内 `role="alert"`） | `admin/app/network-connector/page.tsx` |
| R-016 | 所有页面遇 401 跳转 `/login`；网络异常（fetch 抛错）显示「无法连接 API」；重试按钮复用最近一次查询参数（类型/关键词/游标） | 沿用 `themes/extensions` 页面模式 |

## 6. 状态机与生命周期

Network Connector 状态（只读展示 + 允许操作，状态迁移由后端执行）：

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| `disabled`（`enabled=false`） | connect | 仍 `disabled` | 409 `NETWORK_CONNECTOR_DISABLED`；页面显示配置提示、不显示 connect 表单 |
| `disabled` | disconnect | `disabled` | 幂等 200（页面不显示断开按钮） |
| `disabled` | sync | 仍 `disabled` | 409 `CONFLICT_STATE`（页面不显示同步按钮） |
| `disconnected` | connect 表单提交 | `connected` | 200 + `full_sync_generation=1`，清空表单并提示；503 `NETWORK_UNAVAILABLE` 不落库 |
| `disconnected` | sync / disconnect 按钮 | — | 页面不显示（`canSync`/`canDisconnect` 为假） |
| `connected` | sync | `connected` | 202 `{queued:true}`，异步新代次（`full_sync_generation` 递增）；409 `CONFLICT_STATE` 时中文提示 |
| `connected` | disconnect（二次确认） | `disconnected` | 200；清除本地凭据、未发送批次置 dead；远端撤销失败时 `last_error` 保留提示 |
| `connected` | worker 遇 NODE_REVOKED/重试耗尽（后端） | `error` | 页面出现「异常状态处理」，同步按钮禁用、断开按钮可用 |
| `error` | disconnect（二次确认） | `disconnected` | 200；之后可重新 connect |

主题市场安装不新增状态机：复用 `theme.theme_versions` + 三槽位指针，且**不自动激活**（201/200 后 `active/previous/preview` 不变，需管理员在 `/themes/{id}` 预览或激活）。

## 7. 数据模型

- 无新增/修改数据库表、迁移或后端字段（纯前端消费既有端点）。
- 前端本地状态：仅 `localStorage['niceshoply.admin_token']`（既有）；页面状态均在组件内存；失败重试的 Idempotency-Key 存于页面 `useRef`，成功即清除。
- 数据所有权：Market 条目由 Market 只读代理返回，不落库；扩展安装/版本/主题版本/Connector 连接均归后端既有模块（`extension` / `theme` / `networkconnector`，带 `tenant_id`）。
- 审计：Market 列表不写审计（403 拒绝时后端写 `security.access_denied`）；主题市场安装写 `theme.version.published`（after 含 `source=market`）；扩展市场安装/升级写既有 `extension.package.installed` / `extension.upgraded`；Connector connect/disconnect/sync 写后端审计（页面不额外写）。
- Feature Flag：无新增 flag；Connector 沿用部署开关 `NETWORK_CONNECTOR_ENABLED`（默认 false）；Market 沿用 `MARKET_BASE_URL`（默认空 = 未配置）。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | `GET /api/admin/v1/market/listings` | admin v1（RFC-2027-008） | 查询 `type`/`q`/`limit`/`cursor`；200 `MarketListingList`；400/401/403/429/503 |
| API | `POST /api/admin/v1/themes/market` | admin v1（RFC-2027-008） | `themes:manage`；`Idempotency-Key`；body `{market_listing_id, version}`；201/200 `ThemeVersion`；不自动激活 |
| API | `POST /api/admin/v1/extension-packages`（`source_type=market`） | admin v1（RFC-2027-008） | `extensions:install`；`Idempotency-Key`；body 含 `market_listing_id`/可选 `market_version`（及可选 signature/allow_unsigned/granted_capabilities）；201 `ExtensionPackageResult` |
| API | `POST /api/admin/v1/extensions/{installationId}/upgrade`（`source_type=market`） | admin v1（RFC-2027-008） | 升级弹层选择 market 来源时使用；200 `ExtensionPackageResult` |
| API | `GET /api/admin/v1/network-connector` | admin v1（RFC-2027-007） | 200 `NetworkConnectorStatus`（显式 null） |
| API | `POST /api/admin/v1/network-connector/connect` | admin v1（RFC-2027-007） | body `{network_base_url, binding_code, node_name, official_domain?}`；200 `NetworkConnectorStatus`；400/409/503 |
| API | `POST /api/admin/v1/network-connector/disconnect` | admin v1（RFC-2027-007） | 空 body；200 `NetworkConnectorStatus`（未连接/未启用幂等） |
| API | `POST /api/admin/v1/network-connector/sync` | admin v1（RFC-2027-007） | 空 body；202 `{queued:true}`；未连接/未启用 409 `CONFLICT_STATE` |
| Event | — | — | 无新增事件 / Webhook |

错误码（前端文案由 `marketErrorMessage` / `connectorErrorMessage` 映射）：

| 场景 | 后端 code（HTTP） | 前端中文要点 |
|---|---|---|
| Market 未配置/不可达/超时/5xx | `MARKET_UNAVAILABLE` (503) | 应用市场暂不可用（附后端 message，含 `MARKET_BASE_URL`） |
| Market 条目/版本不存在、未发布或类型不符 | `MARKET_LISTING_NOT_FOUND` (404) | Market 中未找到该条目或版本 |
| Market 限流 | `RATE_LIMITED` (429) | 请求过于频繁（Market 限流），请稍后重试 |
| 参数/主题包静态校验失败 | `VALIDATION_FAILED` / `VALIDATION_REQUIRED_FIELD` / `VALIDATION_INVALID_FORMAT` (400) | 中文提示 + details 字段清单 + 后端 message |
| 主题同版本不同内容 / 主题包 checksum 不一致 / 存储不可用 | `CONFLICT_DUPLICATE` / `THEME_CHECKSUM_MISMATCH` (409) / `THEME_STORAGE_UNAVAILABLE` (503) | 各自中文提示 |
| 扩展包 checksum / 包无效 / 签名 | `EXT_PACKAGE_CHECKSUM_MISMATCH` / `EXT_PACKAGE_INVALID` (400)、`EXT_SIGNATURE_REQUIRED` / `EXT_SIGNATURE_INVALID` (422)、`EXT_UNSIGNED_NOT_ALLOWED` (400) | 各自中文提示 |
| 幂等键不同请求体 / 状态冲突 | `CONFLICT_IDEMPOTENCY` / `CONFLICT_STATE` (409) | 重复请求与首次请求不一致 / 当前状态不允许该操作 |
| Connector 未启用 | `NETWORK_CONNECTOR_DISABLED` (409) | Network Connector 未启用（NETWORK_CONNECTOR_ENABLED=false） |
| Network 不可达/注册失败 | `NETWORK_UNAVAILABLE` (503) | 无法连接 Network 服务，未保存任何连接信息 |
| 主密钥缺失等 | `INTERNAL_ERROR` (500) | 服务器内部错误（检查 NETWORK_CONNECTOR_SECRET_KEY 等配置） |
| 未认证 / 无权限 | `AUTH_UNAUTHENTICATED` / `AUTH_TOKEN_EXPIRED` (401)、`AUTH_FORBIDDEN` (403) | 跳转 `/login` / 中文权限提示 |

## 9. 边界与失败处理

- 幂等/并发：`installThemeFromMarket` 复用 `api({idem:true})`（每次请求 `idemKey()`）；Connector 写操作由页面生成/复用 Idempotency-Key（16..255，`validateIdempotencyKey` 校验，缺省 `idemKey()`）；页面 `busy` 双击守卫避免并发重复请求；幂等冲突返回 409 `CONFLICT_IDEMPOTENCY` 中文提示。
- 超时/重试：前端不自动重试；「重试」按钮/再次点击表单提交由管理员触发（Connector 失败重试复用同一幂等键；主题安装重试由 `api()` 生成新键，后端同版本同 checksum 幂等 200）。
- 降级：Market 不可用（503 `MARKET_UNAVAILABLE`）只影响市场相关操作；扩展页本地来源（local_dir/zip_file/git/registry/上传）与主题上传不受影响；Connector 未启用/故障不影响交易路径（页面仅展示状态）。
- 安全/越权/输入校验：所有输入先本地校验再发请求；UUID/SemVer/https-only/域名/长度规则与后端一致；不回显任何 Market 内部 URL 或节点密钥（`NetworkConnectorStatus` 本身不含 `node_secret`）；页面不写入 `token` 以外任何存储。
- 依赖系统故障：后端不可达显示「无法连接 API」；401 统一清除 token 并跳转 `/login`。
- 与契约差异说明：任务简报示例写作 `{market_listing_id, market_version?, activate?}`，以契约为准实际实现为 `{market_listing_id, version}` 且 `version` 必填、无 `activate` 字段；`installThemeFromMarket(listingId, version)` 第二参数为必填。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态 |
|---|---|---|---|---|---|
| UC-ADMIN-006 | 管理员具备 extensions:manage 或 themes:manage；Market 条目 plugin/theme；契约 `ThemeMarketInstallRequest{market_listing_id, version}` 均必填 | 浏览/筛选/搜索/游标翻页；主题市场安装（201/200/404/409/503）；扩展 market 来源表单与 URL 预填；关键词超长与非法 UUID/SemVer | 列表查询串与规范化、去重拼接、错误中文映射与 details 字段清单、401 清 token；主题安装 POST JSON+Bearer+Idempotency-Key 且不自动激活；`buildMarketPackageRequest`/`validatePackageDraft`/`buildPackageRequest` 处理 market 字段；预填链接与解析 | `niceshoply/admin/tests/market.test.ts`（18 个用例，详见 `docs/spec/uc/UC-ADMIN-006.yaml`） | passing |
| UC-ADMIN-007 | 管理员具备 network-connector:manage；Connector 启用与未启用两个实例；状态字段显式 null | 状态查询与规范化；connect 表单校验/提交；disconnect（空 body + 二次确认）；sync（202 queued=true）；双击守卫与 Idempotency-Key 复用；401 清 token 跳转；错误码映射 | GET/POST 路径/方法/请求头/请求体断言；`normalizeNetworkConnectorStatus` 归一；`validateConnectForm`/`buildConnectRequest` 规则；`connectorErrorMessage`/`connectorResultError`；状态文案/徽标与 `canConnect`/`canSync`/`canDisconnect` 判定 | `niceshoply/admin/tests/network-connector.test.ts`（15 个用例，详见 `docs/spec/uc/UC-ADMIN-007.yaml`） | passing |

页面交互（弹层、二次确认、加载/空/错误态、导航链接）由类型检查与 `next build` 验证编译与静态生成，见 §11。

## 11. 测试与证据

- 单元测试（真实执行）：`pnpm -C niceshoply/admin test`（`tsc -p tsconfig.test.json` → `node --test .test-dist/tests/*.test.js`）：
  - `admin/tests/market.test.ts`：18 个 `node:test` 用例（`// spec: UC-ADMIN-006`，mock `global.fetch`，`installFakeWindow` 注入 localStorage/location）；
  - `admin/tests/network-connector.test.ts`：15 个用例（`// spec: UC-ADMIN-007`）；
  - 结果：`tests 117 / pass 117 / fail 0`（既有 brands 10 + media 12 + extensions 33 + slots 9 + themes 20 = 84 全部保持通过，新增 33 个）。
- 类型检查 + 构建（真实执行，工作区根）：`powershell -NoProfile -ExecutionPolicy Bypass -File .agents/verify-web.ps1 -App admin -Test -Build` → `typecheck OK`、`test OK`、`next build` 通过（Next.js 16.5.3，静态生成 15/15，路由表新增 `○ /market`、`○ /network-connector`，`○ /extensions` / `○ /themes` 保持静态）、`build OK`（exit 0）。
- 架构检查（真实执行）：`powershell -NoProfile -ExecutionPolicy Bypass -File .agents/verify-arch.ps1` → `[archcheck] ok: 前端导入边界检查完成（310 个文件）`、`archcheck: OK (0 warning(s))`、`verify-arch OK`。
- UC 映射校验：`docs/spec/uc/UC-ADMIN-006.yaml`（18 个 name）/ `UC-ADMIN-007.yaml`（15 个 name）与测试源码 `test('…')` 标题逐字一致、`// spec: UC-ADMIN-006/007` 注释存在；`verify-spec.ps1`（docker spec-gate）仅剩两条「未在 `docs/spec/traceability.yaml` 中登记」（按约束未改 traceability，合并片段见 `.agents/reports/w41-admin-market-network-ui.md`）。
- 手动验证：无浏览器 E2E（沿用既有前端测试债务）；未连接真实 Market / Network 服务联调。

## 12. 指标与告警

- 业务指标：无新增。
- 技术指标：前端无新增埋点；Market/Connector 端点自身的访问日志与 `slog.Warn`（`market_listings_proxy_unavailable`、`network_connector_register_invalid_response` 等）沿用后端既有指标。
- 审计日志：见 §7；页面本身不写审计。
- 告警条件：沿用后端既有告警（`MARKET_UNAVAILABLE` 比例、`NETWORK_UNAVAILABLE` 次数、`security.access_denied`）。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| `UC-ADMIN-006` / `UC-ADMIN-007` 待 lead 合并进 `docs/spec/traceability.yaml`（本任务按约束未改） | lead | 波次 4 收尾 |
| `DEBT-M5-004`（Market 管理前端）与 `DEBT-M4-004`（Network Connector 管理前端）建议在 `docs/ai/debt.md` 标记为已解决（前端已接入对应端点） | lead | 波次 4 收尾 |
| 浏览器端到端联调（真实 Market / Network / PostgreSQL 下的浏览→安装→激活、connect→sync→disconnect）未执行，仅以 `node:test` + `next build` 验证 | lead | 集成联调阶段 |
| 主题市场安装契约要求 `version` 必填（无「省略取最新」与 `activate` 字段），因此 `/market` 弹层与 `/themes` 表单均显式要求版本号；若后续契约新增省略版本/自动激活字段需同步调整 `market.ts` | extension/主题 | 契约变更时 |
| 列表代理 `limit` 51..100 透传仍会被 Market 以 400 拒绝（`DEBT-M5-005`）；页面固定 20 条/页规避，未在 lib 层截断 | extension | 视 Market 契约调整 |
| 主题/扩展市场安装后无「更新提示/可升级版本」展示（`DEBT-M5-002`），升级需管理员在 `/extensions` 升级弹层选择 market 来源并手动填写 listing id 与版本 | lead | 接入 `/updates/check` 时 |
