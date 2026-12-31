# 功能规格：主题管理 API 与多租户持久化（theme 模块）

- 需求 ID：`REQ-NICESHOPLY-054`（主题运行时与生命周期）、`DEBT-M2-001`（主题管理服务端化）
- 所属系统/产品目录：`niceshoply` / `niceshoply/api`
- 状态：In Progress（实现完成、验证通过，待 lead 审查与 traceability 集成后置 Verified）
- 版本：v0.1
- 负责人/评审人：W21（实现）/ lead（评审）
- 关联契约：RFC-2027-006；`niceshoply-admin-v1`（tag `themes`，7 个管理端点）、`niceshoply-public-v1`（tag `themes`，2 个公开端点）
- 关联 ADR/RFC/TASK：ADR-012（多租户）、ADR-014（主题受限 DSL 与白名单组件）、RFC-2027-006、DEBT-M2-001、任务卡 W21

## 1. 背景与目标

- 背景：主题预览/激活/回滚此前仅存在于 storefront 本地文件状态（`storefront/lib/theme/state.ts`，`THEME_STATE_DIR`），单实例、无锁、无审计、无 HTTP 入口，无法在多副本部署下共享，也不能按租户隔离。
- 本功能目标：
  1. 在服务端落地主题包发布（theme-kit 产物 ZIP 或普通主题 ZIP）与静态安全校验，版本记录不可变并保存与 theme-kit 同构的规范化 checksum。
  2. 用 PostgreSQL schema `theme` 持久化主题、版本与 `active`/`previous`/`preview` 三槽位指针，用对象存储（`platform/objstore`，S3 或本地回退）保存规范化文件树。
  3. 以与本地状态机一致的语义提供 `preview`/`activate`/`rollback`（含 `settings_data` 快照、previous 交换、无 previous 409）。
  4. 激活/回滚前从对象存储读回全部登记文件复算 checksum，检测篡改/缺失并拒绝（409 且不改指针）。
  5. 管理端 RBAC（`themes:manage`）+ `Idempotency-Key` 幂等 + 事务级 advisory lock 串行化并发 + 审计。
  6. 公开只读端点返回当前租户 active 主题完整配置与 `assets/**` 原始字节（ETag/Cache-Control/If-None-Match）。
- 成功度量（可观察）：`verify-api.ps1 -Database niceshoply_w21 -Integration` 输出 `verify-api OK`；`verify-arch.ps1` 通过；`gofmt -l niceshoply/api` 为空；UC-THEME-013~018 映射测试全部通过。

## 2. 非目标（后续波次）

- 不修改 `storefront/**` 与 `admin/**`：storefront 消费主题 API、admin 主题管理 UI 属后续波次。
- 不实现主题市场/在线安装、在线主题编辑器、签名校验（Ed25519 信任公钥）、配额与版本数上限、灰度/定时发布。
- 公开端点租户解析沿用既有公开路由的默认租户上下文（与媒体公开读取一致），不引入独立域名/头解析。
- 服务端静态校验仅覆盖 storefront `loader.ts`/`validate.ts` 的静态规则子集：不做模板结构 DSL 深度校验、不要求 11 个白名单模板全部存在、不校验 SVG 内容安全、不做 locale 键一致性检查。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 未认证调用方 | 公开 `GET /api/v1/theme/active` 与资产读取 | 访问 `/api/admin/v1/themes*`（401 `AUTH_UNAUTHENTICATED`） |
| 管理员（无 `themes:manage`） | 其他已授权管理端点 | 主题管理全部 7 个端点（403 `AUTH_FORBIDDEN`，并写 `security_denied` 审计） |
| 管理员（拥有 `themes:manage`，`super_admin` 默认 `*` 放行） | 列表/详情/状态查询、上传发布、preview/activate/rollback | 跨租户读写（404）；篡改/非法主题包（400/409） |
| 公开页面/浏览器 | 读取当前租户 active 主题与 `assets/**` | 读取非 active 版本资产、非法路径、未激活租户（404） |

权限点：`themes:manage`（`identity/domain.PermThemeManage`，`theme/domain.PermThemeManage` 同值）。

## 4. 契约

### 4.1 管理端（`niceshoply-admin-v1.yaml`，tag `themes`）

所有写端点要求 `Idempotency-Key` 请求头，通过 `httpx.RunIdempotent` 在事务内占位并回放；请求/响应均 `additionalProperties: false`，JSON 请求体严格解码（未知字段 400）。

| 方法与路径 | operationId | 成功响应 | 说明 |
|---|---|---|---|
| `GET /api/admin/v1/themes?limit=&cursor=` | `adminListThemes` | 200 `ThemeList{items: ThemeSummary[], next_cursor}` | `(updated_at DESC, id DESC)` 游标分页；`limit` 1..100 默认 20 |
| `POST /api/admin/v1/themes` | `adminPublishTheme` | 201 `ThemeVersion`（同版本同 checksum 幂等 200） | `multipart/form-data` 字段 `file`（ZIP ≤15 MiB） |
| `GET /api/admin/v1/themes/{themeId}` | `adminGetTheme` | 200 `ThemeDetail{theme, versions, pointers}` | 版本按 `created_at DESC, id DESC`；未知/跨租户 404 |
| `GET /api/admin/v1/themes/state` | `adminGetThemeState` | 200 `ThemePointers{active, previous, preview}` | 当前租户三槽位指针，空槽位 `null` |
| `POST /api/admin/v1/themes/{themeId}/preview` | `adminPreviewTheme` | 200 `ThemePointers` | body `{version, settings_data?}`；仅改 preview |
| `POST /api/admin/v1/themes/{themeId}/activate` | `adminActivateTheme` | 200 `ThemePointers` | 完整性校验后 active=目标，旧 active 整体转 previous |
| `POST /api/admin/v1/themes/rollback` | `adminRollbackTheme` | 200 `ThemePointers` | 空 body 允许或 `{settings_data?}`；active↔previous 交换 |

错误码：400 `VALIDATION_FAILED`（details 为 `[{field, reason}]`）/ `VALIDATION_REQUIRED_FIELD`（缺 `file`/`version`/`Idempotency-Key`）/ `VALIDATION_INVALID_FORMAT`（非法 JSON、非 UUID、非法 multipart）；401 `AUTH_UNAUTHENTICATED`；403 `AUTH_FORBIDDEN`；404 `NOT_FOUND`；409 `CONFLICT_DUPLICATE` / `CONFLICT_NO_PREVIOUS_VERSION` / `CONFLICT_IDEMPOTENCY` / `THEME_CHECKSUM_MISMATCH`；503 `THEME_STORAGE_UNAVAILABLE`。

### 4.2 公开端（`niceshoply-public-v1.yaml`，tag `themes`）

| 方法与路径 | operationId | 成功响应 | 说明 |
|---|---|---|---|
| `GET /api/v1/theme/active` | `getActiveTheme` | 200 `ActiveTheme` | 无 active 主题 404 `THEME_NOT_ACTIVE`；存储不可用/内容校验失败 503 `THEME_STORAGE_UNAVAILABLE` |
| `GET /api/v1/theme/active/assets/{path}` | `getActiveThemeAsset` | 200 原始字节 | `Content-Type` 按扩展名、`ETag="<sha256>"`、`Cache-Control: public, max-age=31536000, immutable`、`X-Content-Type-Options: nosniff`，支持 `If-None-Match` → 304；非法/不存在/非 active 版本 → 404 |

`ActiveTheme{theme_key, version, checksum, manifest, settings_schema, settings_data, templates: map<string,object>, locales: map<string,object>, assets: [{path, size_bytes, sha256, url}]}`：
- `manifest` 为规范化后的 `theme.json`（剥离 `checksum`/`signature`）。
- `templates` 键为模板名（去掉 `.json`）；`locales` 键为语言代码（`en.default.json` → `en`）。
- `assets[].path` 为相对主题根路径 `assets/...`，按 `path` 升序；`url` 为 `/api/v1/theme/active/assets/<相对 assets/ 的路径>`。

## 5. 数据模型

迁移 `niceshoply/api/migrations/20270101000020_theme_init.sql`（`-- owner: theme`，只操作 `theme` schema，无跨 schema FK，无业务 DML）：

| 表 | 关键列 | 约束 |
|---|---|---|
| `theme.themes` | `tenant_id UUID NOT NULL`、`id UUID NOT NULL`、`theme_key TEXT`、`name TEXT`、`vendor TEXT`、`created_at`、`updated_at` | PK `(tenant_id, id)`；`UNIQUE (tenant_id, theme_key)` |
| `theme.theme_versions` | `tenant_id`、`id`、`theme_id`、`version`、`checksum`、`manifest JSONB`、`file_count INT`、`size_bytes BIGINT`、`source`（`artifact_zip`/`theme_zip`）、`created_by UUID NULL`、`created_at` | PK `(tenant_id, id)`；`UNIQUE (tenant_id, theme_id, version)`；索引 `(tenant_id, theme_id, created_at DESC)`；同 schema FK `(tenant_id, theme_id)` |
| `theme.theme_pointers` | `tenant_id`、`slot`（CHECK `active`/`preview`/`previous`）、`theme_id`、`version_id`、`theme_key`、`version`、`checksum`、`settings_data JSONB DEFAULT '{}'`、`updated_at`、`updated_by UUID NULL` | PK `(tenant_id, slot)`；同 schema FK `(tenant_id, theme_id)` / `(tenant_id, version_id)` |

- `theme_versions.manifest` 保存包装 JSON：`{"manifest": <规范化 theme.json 对象>, "files": [{path, size, sha256(hex)}]}`，作为完整性读回与公开组装的文件清单。
- 对象存储 key：`t/<tenant_id>/themes/<theme_key>/<version>/<relpath>`（`objstore.TenantPrefix` + 主题路径，满足 `objstore.ValidateKey` 字符集）；不保存原始 ZIP，仅保存规范化文件树（theme-kit 产物中 `theme.json` 为规范化字节）。

## 6. 状态机与本地语义一致性对照

三槽位全局指针（每租户一行 `active`、`previous`、`preview`），`ThemePointer` 含 `theme_id/theme_key/version/version_id/checksum/settings_data/updated_at/updated_by`。

| 操作 | 服务端行为 | 与 `storefront/lib/theme/state.ts` 对照 |
|---|---|---|
| `preview(themeId, version, settings_data?)` | 仅 upsert `preview` 指针；`settings_data` 省略为 `{}`；不动 active/previous；审计 `theme.previewed` | 语义一致：仅预览槽位 |
| `activate(themeId, version, settings_data?)` | 先做完整性校验；若当前 active 已同 theme/version/checksum → 幂等返回当前指针（不覆盖 previous、不改 active settings）；否则旧 active 整行（含 `settings_data` 快照与 `updated_at/updated_by`）写 `previous`，新 `active` = 目标（`settings_data` 省略为 `{}`）；审计 `theme.activated` | 与本地 state.ts 的「同版本同 checksum 不覆盖 previous」「旧 active 写 previous」「settings_data 快照」一致 |
| `rollback(settings_data?)` | 无 `previous` → 409 `CONFLICT_NO_PREVIOUS_VERSION`；先对 previous 版本做完整性校验；`active↔previous` 交换：旧 active 整行（含 settings_data 快照）成为 previous，原 previous 成为 active 并恢复其 `settings_data` 快照（请求提供 `settings_data` 时覆盖恢复后的 active 配置）；审计 `theme.rolled_back` | 与本地 state.ts 的 previous→active 交换、恢复 previous 的 settingsData 快照一致；额外提供可选 settings_data 覆盖 |
| 版本不可变 | 同 `theme_key+version` 同 checksum → 幂等返回既有版本（200，不重写对象/不新增审计）；checksum 不同 → 409 `CONFLICT_DUPLICATE` | 与本地版本的不可变/checksum 保护语义一致 |

- 未知 theme/version 一律 404 `NOT_FOUND`（跨租户同样 404，不泄漏存在性）。
- 所有指针写操作在事务内执行，先 `pg_advisory_xact_lock(hashtextextended('theme:'||tenant_id, 0))` 做租户级串行化，并对主题行 `SELECT ... FOR UPDATE`（rollback 额外锁 previous 主题行）。

## 7. 主题包解析与静态校验（`api/internal/theme/domain`）

- 上传大小 ≤15 MiB；内存解包（`archive/zip`），拒绝：NUL/反斜杠/绝对路径/盘符冒号/空段/`.`/`..`/隐藏文件或目录（`.` 开头）/`node_modules`/非法字符（仅 `[A-Za-z0-9._-]` 且不允许 `%`）/重名（含大小写冲突）/符号链接与非常规条目。
- 限制：文件数 ≤500、单文件 ≤2 MiB、`assets/**` SVG ≤100 KiB、总解压 ≤15 MiB、`assets/**` 总量 ≤10 MiB。
- 扩展名：禁止 `.js .mjs .cjs .ts .tsx .jsx .css .html .htm .php .py .go .sh .wasm .so`；`assets/` 仅允许 `.png .jpg .jpeg .webp .avif .svg .woff2` 且文件名匹配 `^[a-z0-9][a-z0-9._-]*$`。
- 两类 ZIP：
  1. theme-kit 产物：根含 `manifest.json` 且 `format=="niceshoply-theme-artifact"`、`formatVersion=="1"`；包体位于 `theme/**`；逐文件核对 `manifest.files[]` 的 `size` 与 `sha256:"sha256:"+hex`；复算 checksum 与 `manifest.checksum` 一致；`manifest.id/version` 必须与 `theme.json` 一致；多余/缺失条目拒绝；`source=artifact_zip`。
  2. 普通主题 ZIP：`theme.json` 位于根或单一顶层目录下，剥离该唯一顶层目录后取包；`source=theme_zip`。
- checksum 算法（与 theme-kit `computeThemeChecksum` 同构）：`theme.json` 删除 `checksum`/`signature` 后以 `stableStringify`（键按 UTF-16 code unit 排序、字符串不做 HTML escaping、数字按 JS `JSON.stringify` 语义）序列化并追加 `\n`；其余文件原样；按相对路径排序拼接 `"<sha256(content)>  <relpath>\n"` 再取 `sha256:` + hex。
- 必需与语义：`theme.json`（`schemaVersion=="1"`、`id` 匹配 `^[a-z0-9]+(\.[a-z0-9-]+)+$`、SemVer、`name`/`vendor` 非空且无 `<>`、`compatibility.themeApi=="1"`、`compatibility.niceshoply` 非空、`locales` 非空 BCP47 数组且包含 `"en"`、`tokens` 五组基本结构）；`config/settings_schema.json`（JSON 对象）；`config/settings_data.json` 可选（JSON 对象）；`templates/*.json`（直接子级、JSON 对象、至少 1 个，仅 v1 白名单 11 个：index/product/collection/search/cart/page/blog/article/404/order-lookup/order-status；拒绝锁定交易页 checkout/payment/payment-result/payment-callback/login/register/admin 与未知模板）；`locales/*.json`（直接子级、JSON 对象、必须含 `en.default.json`，其余为 BCP47 代码）。
- 任何错误聚合为 400 `VALIDATION_FAILED`（`details` 列出字段级原因），不写对象存储与数据库。

## 8. 完整性、并发、幂等与审计

- **发布**：解析校验在事务外完成；事务内租户锁下检查版本：同版本同 checksum 幂等返回既有版本（HTTP 200），不同 409 `CONFLICT_DUPLICATE`；新版本先清理目标前缀残留对象 → 逐文件 `Put` → 插入 `theme_versions` → 更新 `themes`（name/vendor/updated_at）→ 审计；任一对象写入/DB 失败回滚事务并用独立带租户 ctx 清理已写对象，返回 503 `THEME_STORAGE_UNAVAILABLE`。
- **完整性校验**：`loadVersionFiles` 按 `theme_versions.manifest.files` 从对象存储逐个 `Get`，校验大小与单文件 SHA-256，再调用 `ComputeBundleChecksum` 与版本登记 checksum 比对；缺失/被篡改/不符 → 409 `THEME_CHECKSUM_MISMATCH` 且不改变任何指针；存储 I/O 故障 → 503 `THEME_STORAGE_UNAVAILABLE`。`activate` 与 `rollback` 均在写指针前执行该检查。
- **并发**：所有指针写入（preview/activate/rollback）与发布共用租户级 `pg_advisory_xact_lock(hashtextextended('theme:'||tenant_id,0))`，事务内串行；并发 `activate` 不同版本按提交顺序推进，最终 active/previous 成对且无中间态丢失。
- **幂等**：全部管理端写端点经由 `httpx.RunIdempotent`（`platform.idempotency_keys`）；同键同请求回放首次响应并带 `Idempotency-Replayed: true`，同键不同请求 409 `CONFLICT_IDEMPOTENCY`；发布指纹包含上传 ZIP 的 SHA-256，preview/activate 指纹包含 themeId/version/settings_data，rollback 指纹包含 settings_data。
- **审计**（`platform.audit_logs`，复用 `audit.Write`）：`theme.version.published`（after：theme_key/version/checksum/file_count/size_bytes/source）、`theme.previewed`、`theme.activated`、`theme.rolled_back`（含 theme_key/version/checksum 与 from_version/from_theme_key）。

## 9. 公开读取

- `PublicActive` 读取当前租户 `active` 指针（无 → 404 `THEME_NOT_ACTIVE`），从对象存储读回该版本全部文件并复算完整性（失败 → 503 `THEME_STORAGE_UNAVAILABLE`），组装 manifest/settings_schema/settings_data/templates/locales/assets。
- `PublicAsset` 校验 `assets/` 相对路径（`ValidateAssetRelPath`：无空段/`.`/`..`/反斜杠/隐藏段/`%`/非法字符，扩展名白名单），只允许当前 active 版本 `manifest.files` 中登记且摘要一致的 `assets/**` 文件；按扩展名设置 Content-Type、ETag=内容 SHA-256（带引号）、immutable 缓存头、nosniff，支持 `If-None-Match`（含弱 ETag 前缀 `W/` 与 `*`）返回 304；任何非法/缺失/非 active 版本返回 404。

## 10. 限制与未完成项

- 后续波次：storefront 消费 `GET /api/v1/theme/active` 与资产端点替换本地状态；admin 主题管理 UI（上传/版本列表/预览/激活/回滚）。
- 后续波次：主题配额与版本数上限；主题包 Ed25519 签名校验/信任公钥；主题市场在线安装；灰度与定时发布。
- 公开资产端点目前按默认租户上下文解析（与媒体公开读取一致），多租户域名/头解析待统一网关方案。
- 静态校验为 storefront 规则的子集（无模板 DSL 深度校验、不要求 11 模板齐全、不做 SVG 内容安全与 locale 键一致性校验）。
- 无对象存储时（`objstore.New` 失败 / `Store` 为 nil）所有依赖存储的主题操作返回 503 `THEME_STORAGE_UNAVAILABLE`（服务可启动但主题功能降级）。

## 11. 验证与测试映射

- 单元测试：`niceshoply/api/internal/theme/domain/bundle_test.go`（真实 theme-kit 产物夹具 checksum 复刻、普通 ZIP 规范化、JS `stableStringify`/数字语义、非法包/锁定模板/禁止扩展名/限超/路径穿越拒绝）、`niceshoply/api/internal/theme/app/service_test.go`（store 为 nil 全操作 503）。
- 集成测试：`niceshoply/api/tests/integration/theme_management_test.go`（`//go:build integration`），映射 UC-THEME-013~018；真实夹具 `api/tests/integration/testdata/theme-kit-starter-theme.zip`（sha256 `8b42a8abe4e9b23badbe2bd1516767cf7c0a66a2449ffa9ca16a29820cc2a7d0`，checksum `sha256:e8c348a91d6c946eb56688c3ca16902039770c6ecffdb786b2a8d3682b65423a`）。
- 验证命令：`verify-api.ps1 -Database niceshoply_w21 -Integration`、`verify-arch.ps1`、`gofmt -l niceshoply/api`。
