# 功能规格：NiceShoply × Market 集成（M5-03 / W37）

- 需求 ID：`REQ-MARKET-005`（搜索/浏览/详情）、`REQ-MARKET-006`（下载/更新检查/授权；离线可降级）、`REQ-NICESHOPLY-053`（扩展运行时与生命周期）、`REQ-NICESHOPLY-054`（主题运行时与生命周期）、`REQ-NICESHOPLY-055`（本地/离线扩展安装，不依赖 Market 才可运行）
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：In Progress（实现完成并通过自动化验证，待 lead 合并 traceability 后转 Verified）
- 版本：v0.2（W37 基线；W51 客户端加固：`MARKET_BASE_URL` 协议白名单 + 独立 `MARKET_DOWNLOAD_TIMEOUT_SECONDS`）
- 负责人/评审人：W37（实现）/ W51（客户端加固）/ lead（评审）
- 关联契约：`niceshoply-shared/contracts/rfcs/RFC-2027-008-market-contracts.md`、`niceshoply-market-public-v1.yaml`、`niceshoply-admin-v1.yaml`（tag `market`、`ExtensionPackageRequest` 的 `source_type=market` + `market_listing_id`/`market_version`、`POST /api/admin/v1/themes/market`、`GET /api/admin/v1/market/listings`）
- 关联 ADR/RFC/TASK：TASK-M5-03（W37）、RFC-2027-008、ADR-012（tenant_id）、ADR-013（扩展三层模型）、ADR-014（主题受限 DSL）

## 1. 背景与目标

- 用户/业务问题：NiceShoply 需要从 Market（`niceshoply-market`）在线安装/升级扩展包与主题，并在 Market 不可达、超时、5xx 或未配置时**降级为 503 `MARKET_UNAVAILABLE` 且不产生任何本地状态变更**；本地/离线安装路径（`local_dir`/`zip_file`/`git`/`registry`/上传）必须始终可用。
- 本功能目标：
  1. 新增 `api/internal/platform/marketclient`：最小 Market Public API HTTP 客户端（列表/详情/版本元数据/下载/取最新版本；默认元数据超时 5s、下载超时 `MARKET_DOWNLOAD_TIMEOUT_SECONDS`（默认 `max(30s, MARKET_HTTP_TIMEOUT_SECONDS)`，W51）、制品上限 16 MiB；`ErrUnavailable`/`ErrNotFound` 等哨兵；`X-Market-Checksum` 解析与 `VerifyArtifact` 三重校验）；`MARKET_BASE_URL` 协议白名单在 `config.Validate()` 强制（生产必须 `https://`，非生产允许 `http://`/`https://`，其它协议拒绝，W51 / DEBT-M5-006）；
  2. 扩展包 `POST /api/admin/v1/extension-packages` 与 `POST /api/admin/v1/extensions/{installationId}/upgrade` 支持 `source_type=market`（`market_listing_id` 必填 UUID、`market_version` 可选 SemVer；省略版本时选满足当前 NiceShoply 核心版本兼容范围的最高已发布 SemVer），复用既有解包/Manifest/签名策略/安装/升级/审计/幂等流程；
  3. 新增 `POST /api/admin/v1/themes/market`：从 Market 下载主题 ZIP，校验 checksum 后走既有主题发布入库流程（`Publish` 核心逻辑），201 新发布 / 200 同 checksum 幂等，不自动激活，可继续 preview/activate/rollback；
  4. 新增 `GET /api/admin/v1/market/listings`：只读代理 Market 公开浏览（透传 `type/q/cursor/limit`），权限 `extensions:manage` 或 `themes:manage` 任一；
  5. 降级与回退：Market 未配置/不可达/超时/5xx → 503 `MARKET_UNAVAILABLE`；Market 条目/版本缺失/未发布/类型不符 → 404 `MARKET_LISTING_NOT_FOUND`；checksum 不一致 → 既有 `EXT_PACKAGE_CHECKSUM_MISMATCH`(400) / `THEME_CHECKSUM_MISMATCH`(409)；外部 HTTP 一律在数据库事务外执行（先只读幂等回放 → 事务外下载校验 → 幂等事务内写入）。
- 成功度量（可观察）：`verify-api.ps1 -Database niceshoply_w37 -Integration` 输出 `verify-api OK`（全量单测 + 全量集成，含既有 `extension_packages_test.go`/`theme_management_test.go` 回归）；`verify-arch.ps1` 输出 `verify-arch OK`；`gofmt -l .` 无输出；UC-MKT-001..004 映射测试通过。

## 2. 非目标

- 不实现 Market 侧能力（开发者入驻、审核、评论、计费、授权/计费校验）——NiceShoply 侧只消费公开读取 API，不做付费授权校验（见 DEBT-M5-001）；
- 不实现 Market 更新检查自动升级（`/updates/check` 客户端方法未接入，管理员显式指定 listing/version 安装或升级）；
- 不新增 admin 前端页面（浏览市场/一键安装 UI 记为 DEBT-M5-004）；
- 不改变既有 `local_dir`/`zip_file`/`git`/`registry`/上传 与主题上传（multipart `POST /api/admin/v1/themes`）的行为与语义；
- 不改主题 `theme.theme_versions.source` CHECK（仅 `artifact_zip`/`theme_zip`）；Market 来源主题的 `source` 列仍记录包格式，来源语义写入审计 `source=market`（见 §5 R-014 与 DEBT-M5-006）；
- 不实现 Market 制品的本地缓存/CDN/断点续传；下载为单次整包内存读取（受 `MARKET_MAX_ARTIFACT_BYTES` 上限保护）；
- 不实现主题包签名校验（沿用既有主题管理：仅 checksum 完整性，见 DEBT-M2-013 / DEBT-M5-003）。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 管理员（`extensions:install` / super_admin） | `POST /api/admin/v1/extension-packages`（`source_type=market`）、`POST /api/admin/v1/extensions/{installationId}/upgrade`（`source_type=market`），均需 `Idempotency-Key` | 列表代理（需 `extensions:manage` 或 `themes:manage`）、主题市场安装（需 `themes:manage`） |
| 管理员（`extensions:manage` / super_admin） | `GET /api/admin/v1/market/listings`、`GET /api/admin/v1/extensions/{id}/versions` | 安装/升级扩展（需 `extensions:install`） |
| 管理员（`themes:manage` / super_admin） | `POST /api/admin/v1/themes/market`（需 `Idempotency-Key`）、`GET /api/admin/v1/market/listings` | 扩展包安装/升级（需 `extensions:install`） |
| 无相关权限管理员 | — | 上述端点 403 `AUTH_FORBIDDEN`；访问列表代理被拒时写 `security.access_denied` 审计（resource_type `permission`，resource_id `extensions:manage|themes:manage`） |
| 未认证 | — | 401 `AUTH_UNAUTHENTICATED` |
| 其它租户管理员 | — | 只能看到/操作本租户安装、版本、主题；租户级审计/幂等表带 `tenant_id` |

权限点：`extensions:install`、`extensions:manage`、`themes:manage`（`super_admin` 由 `Principal.HasPermission` 放行）。`GET /api/admin/v1/market/listings` 在路由层仅要求已认证管理员（`requireAdmin("")`），处理器内做「`extensions:manage` 或 `themes:manage` 任一」判定（`extension/http/market.go#authorize`）。

## 4. 用户流程与交互

1. 前置条件（配置项见 §8/§9）：
   - `MARKET_BASE_URL`：Market Public API 基址（如 `https://market.example.test/api` 部署形式以实际网关为准；客户端在其后拼接 `/api/v1/listings...`），**默认空 = 未配置**；未配置不阻止服务启动，调用市场端点时返回 503 `MARKET_UNAVAILABLE`（消息含 `MARKET_BASE_URL`）。协议白名单（W51 / DEBT-M5-006）：空允许；`https://` 允许；`http://` 仅非生产环境（`APP_ENV != production`）允许；`ftp://`/`file://`/无协议/缺主机名一律由 `Config.Validate()` 拒绝；生产环境必须 `https://`（`server.New`/`cmd/api`/`cmd/worker` 启动前校验快速失败）；
   - `MARKET_HTTP_TIMEOUT_SECONDS`：JSON 元数据请求超时（默认 5s）；
   - `MARKET_DOWNLOAD_TIMEOUT_SECONDS`：制品下载超时（W51，默认 `max(30s, MARKET_HTTP_TIMEOUT_SECONDS)`；须为正整数秒，显式 0/负数/非整数由 `Config.Validate()` 拒绝；显式值独立于元数据超时，可小于或大于它）；
   - `MARKET_MAX_ARTIFACT_BYTES`：单个下载制品字节上限（默认 `16777216` = 16 MiB，略大于 Market 上传上限 15 MiB）；超限返回 400（扩展 `EXT_PACKAGE_INVALID` / 主题 `VALIDATION_FAILED`）。
2. 扩展包从 Market 安装（`POST /api/admin/v1/extension-packages`，`Idempotency-Key` 必填）：
   - 幂等只读检查（命中已完成且同键同请求 → 回放首次响应 + `Idempotency-Replayed: true`，不再访问 Market；同键不同请求 → 409 `CONFLICT_IDEMPOTENCY`）；
   - 校验请求：`market_listing_id` 必填 UUID，`market_version` 可选 SemVer；`path`/`url`/`ref`/`subdir`/`id`/`version` 不得出现；
   - 事务外 `GET /api/v1/listings/{id}` → 须 `type=plugin`；`market_version` 省略时在 `versions` 中筛选 `published_at` 非空、合法 SemVer、`compat_range` 满足当前核心版本（`CurrentCoreVersion="1.0.0"`）的最高 SemVer；显式版本直接使用；
   - `GET /api/v1/listings/{id}/versions/{version}` → 须 `published_at` 非空；`GET .../download`（上限 `MARKET_MAX_ARTIFACT_BYTES`）→ 校验 `X-Market-Checksum` 头格式、头值 = 字节 sha256、版本元数据 `checksum` = 字节 sha256（`marketclient.VerifyArtifact`）；
   - 签名：请求体 `signature` 优先，否则取版本元数据 `signature`（Market 元数据签名可选）；之后完全沿用既有 `verifyPackageSignature` 策略（sidecar/wasm 需 Ed25519 验签通过；remote `not_required`；`allow_unsigned` 规则见 §5）；
   - 期望 `manifest.id == listing.identifier` 且 `manifest.version == 解析版本`；`source_ref = <listing_id>@<version>#<checksum>`；
   - 幂等事务内完成安装（`source=package:market`、版本行 `source_type=market`、审计 `extension.package.installed`/`extension.package.unsigned_installed`）并保存首次响应；失败（含 `Resolve` 阶段）不写幂等记录，可重试。
3. 扩展包从 Market 升级（`POST /api/admin/v1/extensions/{installationId}/upgrade`，`source_type=market`）：与安装相同的解析/下载/校验流程（事务外），事务内走既有 `upgradePrepared` 语义（SemVer 必须更大、能力授权规则、Webhook/Slot 同步、审计 `extension.upgraded` 含 `source_type`/`source_ref`；`source=package:market`）。
4. 主题从 Market 安装（`POST /api/admin/v1/themes/market`，权限 `themes:manage`，`Idempotency-Key` 必填，body `{market_listing_id, version}` 均必填）：
   - 本地校验：`market_listing_id` 必填合法 UUID（400 `VALIDATION_REQUIRED_FIELD`/`VALIDATION_INVALID_FORMAT`）；`version` 必填合法 SemVer（400 `VALIDATION_REQUIRED_FIELD`/`VALIDATION_FAILED`）；缺 `Idempotency-Key` → 400 `VALIDATION_REQUIRED_FIELD`；严格 JSON（未知字段 400 `VALIDATION_FAILED`）；
   - 幂等只读检查（scope `admin.theme.market_install`，指纹 = listing id + version）；
   - 事务外 `FetchMarketTheme`：`GET listing` 须 `type=theme` 且 `status=published`，`GET version` 须已发布，`GET download`（上限）→ `VerifyArtifact` 三重校验，任何不一致 → 409 `THEME_CHECKSUM_MISMATCH`；
   - 幂等事务内 `PublishMarketTheme` → 复用 `publish` 核心：再校验一次 checksum → `ParseBundle` 静态校验（非法 400 `VALIDATION_FAILED` 带 details）→ 写对象存储 + `theme.theme_versions`（`source` 列 = 包格式 `artifact_zip`/`theme_zip`）→ 审计 `theme.version.published`（after 含 `source=market`、`market_listing_id`、`market_version`、`checksum`、`file_count`、`package_format`）；
   - 201 新发布 / 200 同 `theme_key+version` 且规范化 checksum 相同（幂等返回既有版本，不重复写对象/审计）；同版本不同内容 → 409 `CONFLICT_DUPLICATE`；**不自动激活**（`active/previous/preview` 指针不变），之后用既有 `POST /api/admin/v1/themes/{id}/activate|preview` 激活/预览。
5. 列表代理（`GET /api/admin/v1/market/listings?type=&q=&cursor=&limit=`）：
   - 本地校验：`type ∈ {plugin, theme}`（省略不传）、`q` ≤200 字符、`limit ∈ 1..100`（默认 20，默认值仅在显式传时透传）；非法 400 `VALIDATION_FAILED`；
   - 调 Market `GET /api/v1/listings`，返回 `MarketListingList`（`items[]` 字段对齐 admin 契约 `MarketListing`：`id,type,identifier,name,summary,category,developer{id,name},latest_version,compat_range,license,updated_at`；不暴露 `status`；`next_cursor` 无更多时显式 `null`）；
   - 只读：不落库、不写审计（除 403 拒绝时 `security.access_denied`）。
6. 分支/异常流程：见 §8 错误码映射；空态：`items: []`、`next_cursor: null`；Market 无已发布条目/无兼容版本 → 404 `MARKET_LISTING_NOT_FOUND`。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | Market 为可选上游：`MARKET_BASE_URL` 为空时服务正常启动；市场端点（扩展安装/升级 `source_type=market`、`POST /themes/market`、`GET /market/listings`）返回 503 `MARKET_UNAVAILABLE`，消息含 `MARKET_BASE_URL`；本地 `local_dir`/`zip_file`/`git`/`registry`/上传 与主题上传完全不经过 Market，照常工作 | `marketclient.Configured`、`app/packages.go#resolveMarket`、`theme/app/service.go#FetchMarketTheme`、`extension/http/market.go` |
| R-002 | Market 客户端超时：JSON 请求（列表/详情/版本）`MARKET_HTTP_TIMEOUT_SECONDS`（默认 5s）；制品下载使用 `MARKET_DOWNLOAD_TIMEOUT_SECONDS`（默认 `max(30s, MARKET_HTTP_TIMEOUT_SECONDS)`，W51 起可独立配置）；网络错误/超时/5xx/429/异常 JSON/非法响应 → `ErrUnavailable`（扩展/主题/代理分别映射 503 `MARKET_UNAVAILABLE`，列表代理 429 特判 → 429 `RATE_LIMITED`） | `platform/marketclient/client.go`、`config.Config.MarketDownloadTimeout` |
| R-003 | 错误分类：Market 404 → `ErrNotFound`；410 `MARKET_VERSION_GONE` → `ErrGone`；400 → `ErrBadRequest`；429 → `ErrRateLimited`；下载字节 > `MARKET_MAX_ARTIFACT_BYTES` → `ErrArtifactTooLarge` | `marketclient.errorFromResponse`、`DownloadVersion` |
| R-004 | checksum 三重校验（`marketclient.VerifyArtifact`）：`X-Market-Checksum` 响应头必须存在且匹配 `^sha256:[0-9a-f]{64}$`；头值必须等于下载字节 sha256；Market 版本元数据 `checksum` 必须合法且等于下载字节 sha256。任一不符：扩展 → 400 `EXT_PACKAGE_CHECKSUM_MISMATCH`；主题 → 409 `THEME_CHECKSUM_MISMATCH`；**不写入任何本地状态**（无 installation/版本行/主题/审计/幂等记录） | `marketclient.VerifyArtifact`、`extension/app/packages.go#resolveMarket`、`theme/app/service.go#FetchMarketTheme/PublishMarketTheme` |
| R-005 | 扩展包版本选择：`market_version` 显式时直接使用（仍须版本已发布）；省略时在 `ListingDetail.versions` 中筛选 `published_at` 非空、合法 SemVer、`SatisfiesCurrentCoreRange(compat_range)`（以 `CurrentCoreVersion="1.0.0"` 解析范围）者取最高 SemVer（`CompareSemVer`）；无候选 → 404 `MARKET_LISTING_NOT_FOUND` | `extension/app/packages.go#selectLatestCompatibleMarketVersion`、`extension/domain/semver.go#SatisfiesCurrentCoreRange` |
| R-006 | 扩展包类型/归属校验：`source_type=market` 的 listing 必须 `type=plugin`（否则 404 `MARKET_LISTING_NOT_FOUND`）；版本须已发布（`published_at` 非空，否则 404）；下载 ZIP 解包后 `manifest.id` 必须等于 listing `identifier`、`manifest.version` 必须等于解析版本（否则 400 `EXT_PACKAGE_INVALID`）；Manifest 校验、ZIP 安全解包、大小限额等完全沿用既有 `prepareFromZip` | `extension/app/packages.go#resolveMarket/prepareFromZip` |
| R-007 | 扩展包签名策略（沿用既有 Ed25519 规则）：签名输入 = 请求体 `signature`（非空时优先），否则 Market 版本元数据 `signature`（可空）；提供签名则必须能由租户 active `extension.publisher_keys` 任一公钥验签通过（`verified` + `signature_key_id`），非法/无匹配 → 422 `EXT_SIGNATURE_INVALID`；无签名：`remote` → `not_required`；`sidecar`/`wasm` → 默认 422 `EXT_SIGNATURE_REQUIRED`，仅当服务端 `EXTENSION_ALLOW_UNSIGNED=true` 且请求 `allow_unsigned=true` 时 `unsigned` 并写 `extension.package.unsigned_installed` 审计；服务端开关关闭时请求 `allow_unsigned=true` → 400 `EXT_UNSIGNED_NOT_ALLOWED`。Market 侧 `signature_status` 字段不替代本地验签 | `extension/app/packages.go#verifyPackageSignature`、`resolvePackage` |
| R-008 | 扩展包 `source_ref`：`<listing_id>@<version>#<下载字节 sha256>`（`sha256:<hex>`）；版本行 `source_type='market'`、`source_ref`、`checksum` 记录；`installation.source='package:market'`；审计 `extension.package.installed`/`extension.upgraded` 的 after 含 `source_type`/`source_ref`/`checksum`/`signature_status`（沿用既有字段，无需新增） | `extension/app/packages.go`、migration 000022 |
| R-009 | 事务边界（硬约束）：Market 外部 HTTP 一律不在数据库事务内。流程 = `httpx.ReplayIdempotent`（只读幂等检查/回放）→ 事务外 `Resolve`/`FetchMarketTheme`（全部 HTTP + checksum 校验）→ `httpx.RunIdempotent`（`idem.Begin` 占位 → 事务内写入 `InstallPrepared`/`UpgradePrepared`/`PublishMarketTheme` → `idem.Complete` 保存响应，同一事务提交）。失败时事务回滚（占位一并回滚），不缓存失败结果，同键可重试；并发同键首请求未完成时由 `idem.Replay` 返回 409 `CONFLICT_IDEMPOTENCY` | `platform/httpx/idempotent.go#ReplayIdempotent/WriteIdempotentReplay`、`extension/http/packages.go#runMarketPackageWrite`、`theme/http/handlers.go#installFromMarket` |
| R-010 | 扩展幂等指纹包含来源参数与签名等全部请求字段（`source_type/path/url/ref/subdir/id/version/market_listing_id/market_version/allow_unsigned/signature/granted...`）→ 同键不同请求 409 `CONFLICT_IDEMPOTENCY`；主题市场安装 scope `admin.theme.market_install`，指纹 = listing id + version | `extension/http/packages.go`、`theme/http/handlers.go` |
| R-011 | 主题市场安装语义：201 新版本 / 200 同 `theme_key+version` 且规范化 `BundleChecksum` 相同（幂等返回既有版本，不新增版本/审计/对象）；同版本不同 checksum → 409 `CONFLICT_DUPLICATE`；合法主题包静态校验（`ParseBundle`，禁止模板/脚本/路径穿越/超限/隐藏文件）失败 → 400 `VALIDATION_FAILED` 带 details；不自动激活、不改动 `active/previous/preview` 指针 | `theme/app/service.go#publish/FetchMarketTheme/PublishMarketTheme`、`theme/http/handlers.go#installFromMarket` |
| R-012 | 主题市场安装类型/状态：listing 须 `type=theme` 且 `status=published`，版本须 `published_at` 非空，否则 404 `MARKET_LISTING_NOT_FOUND`；checksum 不一致 409 `THEME_CHECKSUM_MISMATCH`；下载超限 400 `VALIDATION_FAILED`（details field `file`） | `theme/app/service.go#FetchMarketTheme/marketThemeError` |
| R-013 | 列表代理：只读、无 DB、无审计；透传 `type/q/cursor/limit`（本地校验 `type∈{plugin,theme}`、`q≤200` 字符、`limit 1..100` 默认 20）；Market 400 → 400 `VALIDATION_FAILED`（含 admin 允许 1..100 但 Market 上限 50 的 `limit=80` 经透传被 Market 拒绝的场景）；Market 429 → 429 `RATE_LIMITED`；其他 → 503 `MARKET_UNAVAILABLE`；响应 `MarketListingList` 不透出 Market 内部 `status` 字段，`next_cursor` 无更多时显式 null | `extension/http/market.go` |
| R-014 | 主题来源审计与 DB 语义：`theme.theme_versions.source` 列仍记录**包格式**（`artifact_zip`/`theme_zip`，不新增枚举、无主题迁移）；Market 来源写入审计 `theme.version.published` 的 after：`source="market"`（覆盖包格式）、`market_listing_id`、`market_version`、`package_format`、`checksum`、`file_count`、`size_bytes` | `theme/app/service.go#publish`（`publishMeta`） |
| R-015 | 降级与回退：Market 返回 503/超时/连接失败/未配置时扩展安装不创建 installation/版本行/审计、不缓存幂等；主题安装不改变既有主题版本与指针；所列 503 期间 `zip_file`/multipart 上传安装仍返回 201（`source=package:zip_file`），既有 `local_dir`/`git`/`registry`/主题上传不受影响 | `tests/integration/market_integration_test.go#TestMarketPackageErrorsAndDegrade` |
| R-016 | 数据库：迁移 `20270101000022_extension_market_source.sql`（`-- owner: extension`）重建 `extension.installation_versions.source_type` CHECK 约束，枚举增加 `market`（原 `local_dir|zip_file|git|registry|manifest`）；Down 恢复原 5 值；仅约束变更、无 DML、无新表/列 | migration 000022 |
| R-017 | 安全/输入校验：`market_listing_id` 必须为 UUID、`market_version` 必须为合法 SemVer、`market` 专用字段不得用于其它 source_type；路径/URL 等字段不得用于 market；列表代理参数本地校验先行；不使用用户可控字符串拼接 Market URL（listing id/version 走 `url.PathEscape`，query 走 `url.Values`）；响应不回显 Market 原始错误体细节/内部 URL | `extension/domain/package.go`、`theme/http/handlers.go`、`platform/marketclient/client.go` |
| R-018 | 客户端加固（W51 / DEBT-M5-006）：① `MARKET_BASE_URL` 协议白名单由 `Config.Validate()` 强制——空 = 未配置（允许）；`https://`（须有主机名）允许；`http://`（须有主机名）仅 `Env != "production"` 允许；`ftp://`、`file://`、无协议、缺主机名、非法 URL 一律拒绝；生产环境（`APP_ENV=production`）必须 `https://`。② `MARKET_DOWNLOAD_TIMEOUT_SECONDS` 默认 `max(30s, MARKET_HTTP_TIMEOUT_SECONDS)`，显式正整数独立生效（可小于/大于元数据超时）；显式 0/负数/非整数由 `Load` 写入负值哨兵（`invalidDuration`）并由 `Validate()` 拒绝；`Config` 零值（直接构造字面量的测试/调用方）视为未显式配置、由 `marketclient.New` 取默认。③ `marketclient.New(baseURL, timeout, downloadTimeout, maxArtifactBytes)`：`timeout<=0` → 5s；`downloadTimeout<=0` → `max(30s, timeout)`（保持旧行为）；元数据请求走 `Timeout`，`DownloadVersion` 走 `DownloadTimeout` | `platform/config/config.go#Validate/validateMarketBaseURL`、`platform/marketclient/client.go#New`、`server.go` 装配 |

## 6. 状态机与生命周期

本任务**不新增**状态机：扩展包安装/升级复用既有 `extension.installation_versions`（`active/previous/archived`）与 installation 状态；主题市场安装复用既有 `theme.theme_versions` + `themes` + 三槽位指针（`active/previous/preview`），且明确**不自动激活**。唯一数据模型变化是 `installation_versions.source_type` CHECK 允许 `market`（R-016）。

## 7. 数据模型

- 迁移：`niceshoply/api/migrations/20270101000022_extension_market_source.sql`（`-- owner: extension`，`-- spec: REQ-NICESHOPLY-055, REQ-MARKET-006, RFC-2027-008, ADR-012`）：
  - Up：`ALTER TABLE extension.installation_versions DROP CONSTRAINT IF EXISTS installation_versions_source_type_check;` + `ADD CONSTRAINT installation_versions_source_type_check CHECK (source_type IN ('local_dir','zip_file','git','registry','manifest','market'));`
  - Down：恢复原 5 值 CHECK。
  - 无新表、无新列、无 DML；`extension` schema 归属 `extension` 模块；已有 `tenant_id` 不变。
- 扩展版本行：`source_type='market'`，`source_ref='<listing_id>@<version>#<sha256:hex>'`，`checksum`/`signature_status`/`signature_key_id` 沿用既有列。
- 主题版本行：`source` 仍为包格式 `artifact_zip`/`theme_zip`（无列变更）；Market 来源记录在审计 `theme.version.published` 的 after（R-014）。
- 审计：复用 `platform.audit_logs`（扩展 `extension.package.installed`、`extension.package.unsigned_installed`、`extension.upgraded`；主题 `theme.version.published`；访问拒绝 `security.access_denied`）。
- 幂等：复用 `platform.idempotency_keys`（scope `admin.ext.package.install` / `admin.ext.package.upgrade` / `admin.theme.market_install`）。
- Feature Flag：无新增 flag；新增环境配置 `MARKET_BASE_URL`、`MARKET_HTTP_TIMEOUT_SECONDS`、`MARKET_DOWNLOAD_TIMEOUT_SECONDS`（W51）、`MARKET_MAX_ARTIFACT_BYTES`（见 §9）。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | `POST /api/admin/v1/extension-packages`（`source_type=market`） | admin v1（RFC-2027-008） | `extensions:install`；`Idempotency-Key`；body `{source_type:"market", market_listing_id, market_version?}` 及可选 `signature`/`allow_unsigned`/`granted_capabilities`；201 `ExtensionPackageResult` |
| API | `POST /api/admin/v1/extensions/{installationId}/upgrade`（`source_type=market`） | admin v1（RFC-2027-008） | `extensions:install`；`Idempotency-Key`；200 `ExtensionPackageResult` |
| API | `POST /api/admin/v1/themes/market` | admin v1（RFC-2027-008） | `themes:manage`；`Idempotency-Key`；body `ThemeMarketInstallRequest{market_listing_id, version}`；201/200 `ThemeVersion` |
| API | `GET /api/admin/v1/market/listings` | admin v1（RFC-2027-008） | 管理员 JWT + `extensions:manage` 或 `themes:manage` 任一；query `type/q/cursor/limit`；200 `MarketListingList` |
| Event | — | — | 无新增事件 |
| Webhook | — | — | 无新增 webhook 类型 |

错误码映射（操作 → Market 症状 → NiceShoply 响应）：

| 操作 | Market 症状 / 本地校验 | 响应 code（HTTP status） |
|---|---|---|
| 扩展安装/升级 `source_type=market` | `MARKET_BASE_URL` 为空 | `MARKET_UNAVAILABLE` (503)，消息含 `MARKET_BASE_URL` |
| 同上 | 连接失败 / 超时 / 5xx / 429 / 非预期 JSON 或状态 | `MARKET_UNAVAILABLE` (503) |
| 同上 | 404 / 410；`type != plugin`；无兼容已发布版本；版本未发布 | `MARKET_LISTING_NOT_FOUND` (404) |
| 同上 | 下载超过 `MARKET_MAX_ARTIFACT_BYTES` | `EXT_PACKAGE_INVALID` (400) |
| 同上 | `X-Market-Checksum` 缺失/格式非法/≠字节 sha256，或 ≠ 版本元数据 checksum | `EXT_PACKAGE_CHECKSUM_MISMATCH` (400) |
| 同上 | 无签名 sidecar/wasm | `EXT_SIGNATURE_REQUIRED` (422) |
| 同上 | 签名非法/无匹配 active 公钥 | `EXT_SIGNATURE_INVALID` (422) |
| 同上 | `allow_unsigned=true` 但服务端开关关闭 | `EXT_UNSIGNED_NOT_ALLOWED` (400) |
| 同上 | manifest id/version 与 listing identifier/解析版本不符；ZIP/Manifest 非法 | `EXT_PACKAGE_INVALID` (400) / `VALIDATION_FAILED` (400, details) |
| 同上 | `market_listing_id` 缺失/非 UUID；`market_version` 非 SemVer；market 字段用于其它 source_type；其它 source_type 字段用于 market | `VALIDATION_FAILED` (400, details 对应字段) |
| 同上 | 缺 `Idempotency-Key` | `VALIDATION_REQUIRED_FIELD` (400) |
| 同上 | 同键不同请求体 | `CONFLICT_IDEMPOTENCY` (409) |
| 同上 | 已安装同版本 / 已安装其它版本（install）；升级非严格更大 / 同版本 | `CONFLICT_DUPLICATE` (409) / `CONFLICT_STATE` (409) / `VALIDATION_FAILED` (400) |
| 主题 `POST /themes/market` | `MARKET_BASE_URL` 为空 / 不可达 / 超时 / 5xx / 429 | `MARKET_UNAVAILABLE` (503) |
| 同上 | 404 / 410；`type != theme` 或未发布；版本未发布或不存在 | `MARKET_LISTING_NOT_FOUND` (404) |
| 同上 | 下载超过上限 | `VALIDATION_FAILED` (400, details field `file`) |
| 同上 | checksum 不一致（响应头/字节/元数据） | `THEME_CHECKSUM_MISMATCH` (409) |
| 同上 | 主题包静态校验失败 | `VALIDATION_FAILED` (400, details 非空) |
| 同上 | 同 `theme_key+version` 不同内容 | `CONFLICT_DUPLICATE` (409) |
| 同上 | 缺字段/非法 UUID/非法 SemVer/缺 `Idempotency-Key` | `VALIDATION_REQUIRED_FIELD` / `VALIDATION_INVALID_FORMAT` / `VALIDATION_FAILED` (400) |
| 同上 | 同键不同请求体 | `CONFLICT_IDEMPOTENCY` (409) |
| `GET /market/listings` | 本地参数非法（type/limit/q） | `VALIDATION_FAILED` (400) |
| 同上 | Market 400（含 `limit` 51..100 透传后被拒） | `VALIDATION_FAILED` (400) |
| 同上 | Market 429 | `RATE_LIMITED` (429) |
| 同上 | `MARKET_BASE_URL` 为空 / 不可达 / 超时 / 5xx | `MARKET_UNAVAILABLE` (503) |
| 同上 | 未认证 / 无权限 | `AUTH_UNAUTHENTICATED` (401) / `AUTH_FORBIDDEN` (403) |

## 9. 配置（env）

| 变量 | 默认 | 说明 | 位置 |
|---|---|---|---|
| `MARKET_BASE_URL` | 空（未配置） | Market Public API 基址（去尾部 `/`）；空 = 未配置，市场端点返回 503 `MARKET_UNAVAILABLE`，服务照常启动；协议白名单（W51 / DEBT-M5-006）：仅 `https://`；非生产环境（`APP_ENV!=production`）额外允许 `http://`；其它协议/缺主机名一律 `Validate()` 拒绝，生产环境必须 `https://`；`deploy/compose.yaml` 与 `deploy/.env.example` 已加（可选上游，默认空） | `config.Config.MarketBaseURL` |
| `MARKET_MAX_ARTIFACT_BYTES` | `16777216`（16 MiB） | 单个下载制品字节上限；超限返回 `ErrArtifactTooLarge`（扩展 400 `EXT_PACKAGE_INVALID` / 主题 400 `VALIDATION_FAILED`） | `config.Config.MarketMaxArtifactBytes` |
| `MARKET_HTTP_TIMEOUT_SECONDS` | `5` | Market JSON 元数据请求超时秒数 | `config.Config.MarketHTTPTimeout` |
| `MARKET_DOWNLOAD_TIMEOUT_SECONDS` | `max(30, MARKET_HTTP_TIMEOUT_SECONDS)`（默认 30） | Market 制品下载超时秒数（W51 / DEBT-M5-006）；必须为正整数，显式 0/负数/非整数由 `Validate()` 拒绝；独立于元数据超时（可小于或大于它） | `config.Config.MarketDownloadTimeout` |

服务装配：`api/internal/server/server.go` 创建 `marketClient := marketclient.New(cfg.MarketBaseURL, cfg.MarketHTTPTimeout, cfg.MarketDownloadTimeout, cfg.MarketMaxArtifactBytes)`，注入 `PackageService.Market`、`theme.Service.Market`、`Server.Market` 与 `MarketHandler`；`MarketBaseURL` 为空时客户端仍创建（`Configured()==false`）。测试：`tests/integration/harness_test.go` 默认 `MarketBaseURL=""`、`MarketHTTPTimeout=2s`、`MarketDownloadTimeout` 沿用 `Load()` 默认 30s、`MarketMaxArtifactBytes=16 MiB`，需要时用 `pkgServer(t, mutate)` 覆盖（假 Market 为 `http://127.0.0.1:*`，`APP_ENV` 为 development，通过协议白名单）。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态（known_failure/passing） |
|---|---|---|---|---|---|
| UC-MKT-001 | Market plugin listing 含兼容版本 1.0.0/1.1.0/1.2.0 与不兼容 2.0.0、1.3.0（元数据无签名）；已注册 Ed25519 公钥；remote listing | 省略 `market_version` 安装、同键重放、同键不同体、新键不同版本、升级 1.3.0 带请求体签名并重放、安装 remote listing | 201 选 1.2.0 verified、`source=package:market`、版本行 `source_type=market` + `source_ref` + 审计；重放 `Idempotency-Replayed: true` 不重复下载；同键不同体 409 `CONFLICT_IDEMPOTENCY`；不同版本 409 `CONFLICT_STATE`；升级 1.3.0 请求体签名优先 → verified，1.2.0 previous；remote `not_required` | `niceshoply/api/tests/integration/market_integration_test.go#TestMarketPackageInstallFromMarket` 及 `extension/domain/market_test.go`、`extension/app/market_test.go`、`marketclient/client_test.go` 单测 | passing |
| UC-MKT-002 | 异常 listing（未知/版本不存在/类型不符/无兼容版本/已下架）；4 种 checksum 异常；未签名/非法签名 sidecar；假 Market 可注入 503/超时/关闭；另有未配置实例与 `EXTENSION_ALLOW_UNSIGNED=true` 实例 | 安装上述异常、Market 故障期间以 `zip_file` 与 multipart 上传安装、`allow_unsigned` 分支、参数校验负例 | 404 `MARKET_LISTING_NOT_FOUND`；400 `EXT_PACKAGE_CHECKSUM_MISMATCH` 无副作用；503 `MARKET_UNAVAILABLE` 无安装/版本/审计且不缓存幂等；`zip_file`/上传仍 201；422 `EXT_SIGNATURE_REQUIRED`/`EXT_SIGNATURE_INVALID`、400 `EXT_UNSIGNED_NOT_ALLOWED`、unsigned 201 + 审计；校验 400 带 details | `niceshoply/api/tests/integration/market_integration_test.go#TestMarketPackageErrorsAndDegrade` 及 `marketclient/client_test.go#TestMarketClientErrorsAndLimits`、`extension/app/market_test.go#TestMarketResolveErrorMapping` 等 | passing |
| UC-MKT-003 | Market theme listing 含合法 1.0.0/1.1.0 与非法 1.3.0；plugin listing；checksum 头/元数据错误 listing；`themes:manage` 管理员 | `POST /api/admin/v1/themes/market` 安装 1.0.0、重放、新键重装、同版本改内容、安装 1.1.0、preview/activate、各类错误与权限/校验负例 | 201 `ThemeVersion`（规范化 checksum 正确，不自动激活，审计 `source=market` 等字段）；重放 `Idempotency-Replayed: true`；新键同内容 200 不新增版本/审计；改内容 409 `CONFLICT_DUPLICATE`；可 preview/activate；404/400/409 `THEME_CHECKSUM_MISMATCH`/503 映射；401/403/400 校验正确 | `niceshoply/api/tests/integration/market_integration_test.go#TestMarketThemeInstall` | passing |
| UC-MKT-004 | 假 Market 已发布 plugin×2、theme×1 与 draft×1；受限管理员（order:read、extensions:manage、themes:manage） | `GET /api/admin/v1/market/listings` 过滤/分页/权限/非法参数/Market 400/429/503/超时/未配置 | 200 `MarketListingList` 字段对齐契约且不含 status/draft；参数透传；`next_cursor` 为 null 或游标翻页不重复；401/403；400/429/503 映射；成功代理不写审计 | `niceshoply/api/tests/integration/market_integration_test.go#TestMarketListingsProxy` 及 `marketclient/client_test.go#TestMarketClientListListingsQueryEncoding` 等 | passing |
| UC-MKT-005 | `MARKET_BASE_URL` 空/https/非生产 http/生产 http/ftp/file/无协议/缺主机名；`MARKET_DOWNLOAD_TIMEOUT_SECONDS` 未设置/显式正整数/0/负数/非整数 | `config.Load()` + `Config.Validate()`；`marketclient.New(base, timeout, downloadTimeout, maxBytes)` 并发起元数据请求与下载 | 生产 http 与 ftp/file/无协议/缺主机名被拒绝，空/https/非生产 http 通过；下载超时默认 `max(30, HTTP)`、显式正整数独立生效、非正/非法被拒绝；元数据与下载超时互不干扰 | `niceshoply/api/internal/platform/config/config_w51_test.go`（`TestConfigValidateMarketBaseURLWhitelist`、`TestLoadMarketBaseURLWhitelist`、`TestLoadMarketDownloadTimeout`）与 `niceshoply/api/internal/platform/marketclient/client_w51_test.go`（`TestMarketClientNewDownloadTimeoutConfig`、`TestMarketClientDownloadTimeoutIndependentOfMetadataTimeout`） | passing |

## 11. 测试与证据

- 单元测试：
  - `niceshoply/api/internal/platform/marketclient/client_test.go`：`TestMarketClientListListingsQueryEncoding`、`TestMarketClientGetListingAndVersion`、`TestMarketClientDownloadAndChecksum`、`TestMarketClientErrorsAndLimits`（URL/query 编码、404/410/400/429/503/超时/异常 JSON/超大响应、`X-Market-Checksum` 头缺失/非法/不一致、`VerifyArtifact` 三重校验、`ErrArtifactTooLarge`）。
  - `niceshoply/api/internal/platform/marketclient/client_w51_test.go`（W51）：`TestMarketClientNewDownloadTimeoutConfig`、`TestMarketClientDownloadTimeoutIndependentOfMetadataTimeout`（下载超时/元数据超时相互独立）。
  - `niceshoply/api/internal/platform/config/config_w51_test.go`（W51）：`TestConfigValidateMarketBaseURLWhitelist`、`TestLoadMarketBaseURLWhitelist`、`TestLoadMarketDownloadTimeout`（协议白名单与下载超时配置）。
  - `niceshoply/api/internal/extension/domain/market_test.go`：`TestValidateMarketPackageRequest`、`TestSatisfiesCurrentCoreRange`。
  - `niceshoply/api/internal/extension/app/market_test.go`：`TestSelectLatestCompatibleMarketVersion`、`TestMarketResolveErrorMapping`。
- 集成/契约/E2E：`niceshoply/api/tests/integration/market_integration_test.go`（假 Market 为 `httptest.NewServer`，可注入 503/429/400/延迟/关闭、checksum 头缺失/错误/非法、元数据 checksum 错误、draft/unpublished 条目）：`TestMarketPackageInstallFromMarket`、`TestMarketPackageErrorsAndDegrade`、`TestMarketThemeInstall`、`TestMarketListingsProxy`；同时验证本地 `zip_file`/multipart 上传与主题上传回归（`extension_packages_test.go`、`theme_management_test.go` 全量通过）。
- 命令与结果：见 `.agents/reports/w37-market-integration.md`（`verify-api.ps1 -Database niceshoply_w37 -Integration`、`verify-arch.ps1`）。
- 手动验证：无。

## 12. 指标与告警

- 业务指标：暂无新增指标。
- 技术指标：复用既有 HTTP 指标/访问日志；新增 `slog.Warn` 事件：`extension_package_market_unavailable`、`extension_package_market_checksum_mismatch`、`theme_market_unavailable`、`theme_market_checksum_mismatch`、`market_listings_proxy_unavailable`。
- 审计日志：扩展 `extension.package.installed` / `extension.package.unsigned_installed` / `extension.upgraded`（after 含 `source_type=market`、`source_ref`）；主题 `theme.version.published`（after 含 `source=market`、`market_listing_id`、`market_version`、`package_format`）；拒绝 `security.access_denied`。
- 告警条件：上述 `Warn` 日志出现频次与 `MARKET_UNAVAILABLE` 响应比例可接运维告警。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| Market 授权/计费校验未实现（Market 当前无付费条目；NiceShoply 侧不做 license/授权校验） | lead | 商业化立项时（DEBT-M5-001） |
| 无 Market 更新检查（`/updates/check`）与自动升级/版本提示；升级需管理员显式指定 `market_listing_id` + `market_version` | lead | 后续波次（DEBT-M5-002） |
| 主题包签名未强制（沿用既有主题管理仅 checksum；Market 主题 `signature` 元数据未消费） | lead | 主题签名波次（DEBT-M2-013、DEBT-M5-003） |
| admin 前端未接入市场浏览/主题市场安装/扩展市场安装 UI（仅 API） | lead | admin 迭代（DEBT-M5-004） |
| 列表代理 `limit` admin 允许 1..100 而 Market 上限 50：51..100 透传后由 Market 返回 400 → 400 `VALIDATION_FAILED`（未在本地截断） | lead | 视 Market 契约调整（DEBT-M5-005） |
| 扩展 `Resolve` 结果不跨请求缓存；同一 Idempotency-Key 的并发首请求由 `idem.Replay` 判 409 `CONFLICT_IDEMPOTENCY`（需重试或复用原键）（DEBT-M5-006 剩余） | lead | 后续优化（DEBT-M5-006） |
| `MARKET_HTTP_TIMEOUT_SECONDS` 命名沿用仓库 `_SECONDS` 约定（RFC 文本提及 `MARKET_HTTP_TIMEOUT`），文档/部署已按 `_SECONDS` 登记 | lead | 合并时确认 |
| ~~下载超时固定 `max(30s, MARKET_HTTP_TIMEOUT_SECONDS)` 不可单独配置~~ 已解决（W51：`MARKET_DOWNLOAD_TIMEOUT_SECONDS`，UC-MKT-005）；~~`MARKET_BASE_URL` 无协议白名单~~ 已解决（W51：`Config.Validate()` 协议白名单，生产必须 https，UC-MKT-005） | lead | 2027-01-01 W51 已关闭，剩余项仍见 DEBT-M5-006 |
