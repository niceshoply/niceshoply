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
- 服务端静态校验仅覆盖 storefront `loader.ts`/`validate.ts` 的静态规则子集：不做模板结构 DSL 深度校验、不要求 11 个白名单模板全部存在、不校验 SVG 内容安全、不做 locale 键一致性检查（非默认语言的缺失/多余键回退告警）；全局 `config/settings_schema.json` / `config/settings_data.json` 的深度校验及 `labelKey` 在默认语言中的存在性校验（`LABELKEY_MISSING`）见 §7.1。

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

错误码：400 `VALIDATION_FAILED`（details 为 `[{field, reason}]`；含 settings_data 深度校验失败，字段 `settings_data.<key>`，§7.1）/ `VALIDATION_REQUIRED_FIELD`（缺 `file`/`version`/`Idempotency-Key`）/ `VALIDATION_INVALID_FORMAT`（非法 JSON、非 UUID、非法 multipart）；401 `AUTH_UNAUTHENTICATED`；403 `AUTH_FORBIDDEN`；404 `NOT_FOUND`；409 `CONFLICT_DUPLICATE` / `CONFLICT_NO_PREVIOUS_VERSION` / `CONFLICT_IDEMPOTENCY` / `THEME_CHECKSUM_MISMATCH`；503 `THEME_STORAGE_UNAVAILABLE`。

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
- 必需与语义：`theme.json`（`schemaVersion=="1"`、`id` 匹配 `^[a-z0-9]+(\.[a-z0-9-]+)+$`、SemVer、`name`/`vendor` 非空且无 `<>`、`compatibility.themeApi=="1"`、`compatibility.niceshoply` 非空、`locales` 非空 BCP47 数组且包含 `"en"`、`tokens` 五组基本结构）；`config/settings_schema.json`（JSON 对象，按 `theme-settings.schema.json` 校验结构，§7.1）；`config/settings_data.json` 可选（JSON 对象，按 `settings_schema` 深度校验，§7.1；`image` 资源按包内文件判断存在）；`templates/*.json`（直接子级、JSON 对象、至少 1 个，仅 v1 白名单 11 个：index/product/collection/search/cart/page/blog/article/404/order-lookup/order-status；拒绝锁定交易页 checkout/payment/payment-result/payment-callback/login/register/admin 与未知模板）；`locales/*.json`（直接子级、JSON 对象、必须含 `en.default.json`，其余为 BCP47 代码）。
- 任何错误聚合为 400 `VALIDATION_FAILED`（`details` 列出字段级原因），不写对象存储与数据库。

### 7.1 settings_schema 与 settings_data 深度校验（DEBT-M2-013 / UC-THEME-021、UC-THEME-022、UC-THEME-023）

服务端在主题包解析（`ParseBundle`）与设置更新入口（`preview` / `activate` / `rollback` 携带 `settings_data`）按目标版本的 `config/settings_schema.json` 对 `settings_data` 做深度校验；`Publish` 的默认设置即包内 `config/settings_data.json`，由 `ParseBundle` 校验。`storefront` 的 `resolveSettings` 仍负责「schema default ← settings_data」合并；**服务端不填充 default**，保存并返回调用方提交的 `settings_data`（省略时写入 `{}`，与既有语义及 UC-THEME-014 兼容）。

#### 7.1.1 校验入口与错误格式

| 入口 | schema 来源 | image 资源存在性来源 | 失败响应 |
|---|---|---|---|
| `POST /api/admin/v1/themes`（`ParseBundle`） | 包内 `config/settings_schema.json` | 包内文件树 `Bundle.Files` | 400 `VALIDATION_FAILED`，`details[{field, reason}]`；字段 `config/settings_schema.json` / `config/settings_schema.json.properties.<key>…` / `config/settings_data.json.<key>` |
| `POST .../preview`、`POST .../activate` | 目标版本对象存储中的 `config/settings_schema.json`（单文件读取 + 登记摘要校验；activate 复用完整性读回的文件树） | 版本 `theme_versions.manifest.files` 文件清单 | 400 `VALIDATION_FAILED`，`details[{field, reason}]`，字段 `settings_data.<key>`（schema 自身异常时 `config/settings_schema.json…`） |
| `POST .../rollback` 带 `settings_data` 覆盖 | previous 版本（即将成为 active）的 `config/settings_schema.json` | previous 版本文件树 | 同上；省略 `settings_data` 时恢复 previous 指针快照（写指针时已校验，不重复校验） |

- 深度校验在任何指针/对象/数据库写入之前执行；失败不改变 `theme.theme_pointers` 中 `settings_data`。
- `Preview` 读取 schema 对象失败（缺失/被篡改）→ 409 `THEME_CHECKSUM_MISMATCH`；存储故障 → 503 `THEME_STORAGE_UNAVAILABLE`。
- 既有非对象错误保持：`settings_data` 非 JSON 对象 → 400 `VALIDATION_FAILED`（field `settings_data`，reason `must be a JSON object`）。

#### 7.1.2 字段类型规则（对齐 theme-kit `checkFieldValue`）

| 类型 | 允许值 | 约束 | 失败原因示例 |
|---|---|---|---|
| `text` | string | 长度 ≤ `maxLength`（缺省 200，按 UTF-16 code unit）；禁止 HTML | `expected string` / `longer than maxLength 200` / `HTML is not allowed` |
| `textarea` | string | 长度 ≤ `maxLength`（缺省 2000）；禁止 HTML | 同上 |
| `richtext` | string | 长度 ≤ `maxLength`（缺省 4000）；禁止 HTML；markdown 链接 `[label](url)` 的 URL 须满足 URL 允许集合 | `richtext link URL "javascript:alert(1" is not allowed` |
| `boolean` | bool | — | `expected boolean` |
| `number` | 有限数字 | `min` ≤ v ≤ `max` | `expected number` / `below min 1` / `above max 6` |
| `range` | 整数（有限） | `min` ≤ v ≤ `max`；`step>0` 时 `(v-min)/step` 为整数（容差 1e-9，`min` 缺省 0） | `expected integer` / `not aligned to step 5` |
| `select` | string | 必须属于 `options[].value` | `not in options [grid, list]` |
| `color` | string | `^#[0-9a-fA-F]{6}$` | `expected #RRGGBB color` |
| `image` | string | 空串允许；非空须匹配 `IMAGE_SETTING_RE`、`isSafeRelPath`、不含 `..`；含 `/` 视为主题相对路径（不自动加 `assets/` 前缀），不含 `/` 在 `assets/<value>` 查找；目标文件须存在于主题包内 | `expected string path` / `image "missing.svg" not found in package assets` |
| `url` | string | 空、站内根相对路径（拒绝 `//host` 与空白/尖括号）、`https://`、`mailto:`、`tel:`（协议前缀大小写不敏感） | `URL must be empty, root-relative, https://, mailto: or tel:` |

#### 7.1.3 未知字段、缺省与 required

- 有效 `settings_schema.json` 顶层 `additionalProperties` 必为 `false`（`theme-settings.schema.json` 明确要求，无缺省默认），因此 `settings_data` 中未在 `properties` 声明的 key 一律拒绝：`unknown settings key "<key>"`（与 theme-kit `SETTINGS_DATA_UNKNOWN_KEY` 一致）。
- 未声明 `default` 的可选字段可缺省；`settings_data` 省略时写入 `{}`。
- 顶层可选 `required`（`["key", ...]`）为服务端兼容扩展：列出的 key 在 `settings_data` 中必须出现，缺失报 `required settings key is missing`；`required` 必须引用已声明的 `properties`。

#### 7.1.4 settings_schema 形状校验（对齐 `theme-settings.schema.json`）

- 顶层必须为 JSON 对象：`type == "object"`、`additionalProperties === false`、`properties` 为对象（≤100 项）；除 `type`/`additionalProperties`/`properties` 及兼容扩展 `required` 外不允许其他顶层属性。
- 字段定义必须为对象且 `type` 属于 10 种之一；仅允许该类型声明的属性（`text`/`textarea`：`type/default/maxLength/labelKey/info`；`number`：`type/default/min/max/labelKey/info`；`range` 另加 `step`；`select`：`type/default/options/labelKey/info`；其余：`type/default/labelKey/info`）。
- `labelKey` 1..120 字符；`info` ≤500 字符；`text.maxLength` 整数 1..200、`textarea.maxLength` 整数 1..2000；`min`/`max` 须为数字且 `min ≤ max`；`range.step > 0`；`select.options` 1..50 项且每项 `{value, label}` 为非空字符串（≤100 字符）。
- 字段 `default` 必须通过同类型字段值规则（含 HTML/URL/颜色/图片路径/枚举/范围/步长）；`image` default 额外 ≤300 字符且（主题包场景）必须指向包内存在的资源；`url` default 额外 ≤500 字符且协议前缀区分大小写（`https://`/`mailto:`/`tel:` 小写，与 schema pattern 一致）。
- schema 形状非法时提前返回（不再校验 `settings_data`，也不做 labelKey 检查，与 theme-kit `validateSettings` 一致）；schema 形状合法时对声明了 `labelKey` 的字段做默认语言存在性校验（§7.1.6）。

#### 7.1.5 与 theme-kit 规则对照

| theme-kit（`sdk/validate.ts` / `sdk/util.ts` / `sdk/schemas/theme-settings.schema.json`） | 服务端 Go 实现（`api/internal/theme/domain/settings_validate.go`） | 说明 |
|---|---|---|
| `containsHtml` 正则 | `containsHTMLRe`（`containsHTML`） | 同一正则（含 JS `\s` 字符类）；用于 text/textarea/richtext |
| `isAllowedUrl` / `URL_PROTOCOL_RE` | `isAllowedURL` / `urlDefaultPatternRe` | data 值用 `isAllowedURL`；schema default 另施加区分大小写协议前缀的 pattern |
| `findDisallowedRichTextLink` | `findDisallowedRichTextLink` | 同链接正则与 URL 允许集合 |
| `HEX_COLOR_RE` | `hexColorRe`（`bundle.go` 既有） | `^#[0-9a-fA-F]{6}$` |
| `IMAGE_SETTING_RE` / `resolveImageSetting` / `isSafeRelPath` | `settingsImageRe` / `matchSettingsImage` / `isSafeRelPath` | 同一正则、同一「含 `/` 用原路径，否则 `assets/<value>`」候选规则 |
| `checkFieldValue`（10 种类型 + maxLength 缺省 200/2000/4000） | `checkSettingsFieldValue` | 同错误文案；字符串长度按 UTF-16 code unit（JS `.length`） |
| `validateSettings`：schema 校验 → 提前返回 → data 未知 key/值校验 | `ValidateSettingsSchemaShape` → `ValidateSettings` / `ValidateSettingsData` | schema 形状校验字段集合同 `theme-settings.schema.json` |
| `validateSettings` 的 `labelKey` 在 `en.default.json` 存在性检查（`LABELKEY_MISSING`） | `FlattenLocaleKeys` + `ValidateSettingsLabelKeys`（在 `ParseBundle`/`validatePackageFiles` 接入） | 对齐 theme-kit Rule 8：嵌套对象与点号 key 展开、仅非空且不含 HTML 的文案值计入；schema 形状非法时跳过；字段 `config/settings_schema.json.properties.<key>.labelKey`，原因同 theme-kit 消息（§7.1.6） |
| `SettingsFieldDef` / `ThemeSettingsSchema` 类型 | `SettingsField` / `SettingsSchema` | Go 侧只保留校验所需字段 |
| `default` 合并（storefront `resolveSettings` / `defaultSettings`） | 不在服务端实现 | 服务端原样保存 `settings_data`；`PublicActive` 同时返回 `settings_schema` 与 `settings_data` 由 storefront 合并 |

#### 7.1.6 labelKey 存在性校验（对齐 theme-kit Rule 8 `LABELKEY_MISSING`）

- 仅当 `config/settings_schema.json` 形状合法时执行（形状非法时提前返回、不做 labelKey 检查，与 theme-kit `validateSettings` 一致）；在 `ParseBundle`/`validatePackageFiles` 中与 schema/data 校验一起执行，失败时主题包整体被拒绝（400 `VALIDATION_FAILED`，不产生 `Bundle`）。
- 默认语言 `locales/en.default.json` 解析为扁平 key 集合（`FlattenLocaleKeys`，对齐 theme-kit `sdk/util.ts flattenLocale` + `validateLocales` 的 `defaultLocale`）：
  - 嵌套对象以 `.` 递归展开（storefront 默认主题 `{"schema":{"announcement_text":{"label":"..."}}}` → `schema.announcement_text.label`）；父对象自身不产生 key；
  - 点号 key 原样保留（theme-kit starter `{"schema":{"brand_name.label":"..."}}` → `schema.brand_name.label`；顶层 `"schema.brand_name.label"` 等价）；
  - 数组视为叶子值不展开；仅「非空字符串且不含 HTML」的叶子计入集合（与 theme-kit `validateLocales` 的 `good` 映射一致）；JSON 非法或根不是对象时为空集合。
- schema 中声明了 `labelKey` 的字段其 `labelKey` 必须在上述集合中；未声明 `labelKey` 的字段 / 无 labelKey 的 schema 不检查；locale 中多余 key 不影响。
- 缺失报 issue：字段 `config/settings_schema.json.properties.<key>.labelKey`，原因 `labelKey "<labelKey>" not found in locales/en.default.json`（按字段 key 排序聚合；schema prefix 可定制）。`locales/en.default.json` 缺失/非法时集合为空，声明了 labelKey 的字段仍报缺失（同时保留既有 locale 缺失错误，对齐 theme-kit 测试同时断言 `LOCALE_MISSING` 与 `LABELKEY_MISSING`）。
- 该检查仅作用于主题包静态校验（`ParseBundle`）；`preview`/`activate`/`rollback` 设置更新沿用已发布版本的 schema，不重新读取 locale 文件。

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

- 单元测试：`niceshoply/api/internal/theme/domain/bundle_test.go`（真实 theme-kit 产物夹具 checksum 复刻、普通 ZIP 规范化、JS `stableStringify`/数字语义、非法包/锁定模板/禁止扩展名/限超/路径穿越拒绝）、`niceshoply/api/internal/theme/domain/settings_validate_test.go`（10 种字段类型合法/非法、HTML/富文本链接/URL/图片路径规则、未知 key 与 required、schema 形状畸形、ParseBundle 默认 settings_data 校验、storefront 默认主题与 starter 样例；UC-THEME-021）、`niceshoply/api/internal/theme/domain/labelkey_test.go`（locale 嵌套对象/点号 key 展开、labelKey 缺失报错、无 labelKey 字段通过、schema 形状非法跳过、ParseBundle 集成；UC-THEME-023）、`niceshoply/api/internal/theme/app/service_test.go`（store 为 nil 全操作 503）。
- 集成测试：`niceshoply/api/tests/integration/theme_management_test.go`（`//go:build integration`），映射 UC-THEME-013~018；`niceshoply/api/tests/integration/theme_settings_validation_test.go`（`//go:build integration`），映射 UC-THEME-022（发布合法/非法 settings_data 与畸形 schema 的主题包、preview/activate/rollback 提交非法/合法 settings_data、DB 持久化与不变断言）；真实夹具 `api/tests/integration/testdata/theme-kit-starter-theme.zip`（sha256 `8b42a8abe4e9b23badbe2bd1516767cf7c0a66a2449ffa9ca16a29820cc2a7d0`，checksum `sha256:e8c348a91d6c946eb56688c3ca16902039770c6ecffdb786b2a8d3682b65423a`）。
- 验证命令：`verify-api.ps1 -Database niceshoply_w21 -Integration`、`verify-arch.ps1`、`gofmt -l niceshoply/api`。
