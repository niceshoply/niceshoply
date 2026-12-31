# 功能规格：Admin 后台主题管理界面（发布 / 预览 / 激活 / 回滚）

- 需求 ID：`REQ-NICESHOPLY-054`（主题运行时与生命周期）
- 所属系统/产品目录：`niceshoply` / `niceshoply/admin`
- 状态：已实现（`verify-web.ps1 -App admin -Build` 通过；`pnpm -C niceshoply/admin test` 84 个单测全部通过，其中主题新增 20 个）
- 版本：W24（管理后台消费端）
- 关联契约：`niceshoply-shared/contracts/openapi/niceshoply-admin-v1.yaml`（tag `themes`：`GET/POST /api/admin/v1/themes`、`GET /api/admin/v1/themes/state`、`POST /api/admin/v1/themes/rollback`、`GET /api/admin/v1/themes/{themeId}`、`POST /api/admin/v1/themes/{themeId}/preview`、`POST /api/admin/v1/themes/{themeId}/activate`；schema `ThemeList`、`ThemeSummary`、`ThemeVersion`、`ThemePointer`、`ThemePointers`、`ThemeDetail`、`ThemeVersionRequest`、`ThemeRollbackRequest`、`ErrorDetail`）
- 关联文档：`niceshoply/docs/spec/features/admin-extensions-ui.md`（multipart 上传封装范式，W20）、`theme-runtime.md`（主题 DSL 与校验，W11）
- 关联 UC：`UC-ADMIN-005`（主题管理界面）
- 权限：`themes:manage`

## 1. 背景与目标

W21 在服务端落地主题管理（`DEBT-M2-001`：`/api/admin/v1/themes*` 与对象存储/DB 持久化），契约冻结在 `niceshoply-admin-v1.yaml`。本任务只在 `niceshoply/admin` 内补齐管理后台消费端：

1. 纯函数 + API 封装层 `admin/lib/themes.ts`：契约类型、槽位文案/徽标、`pointerBadge`/`canRollback`/`versionSlotMarks`/`sortThemeVersions`/`shortChecksum`/`formatSettingsData`、`parseSettingsDataInput`、`themeErrorMessage`/`themeResultError`、`validateThemePackageFile`、`publishResultMessage`、请求体构造、游标拼接与全部管理端端点封装（含 multipart 发布上传）；
2. 主题管理页 `/themes`：顶部「当前状态」三槽位卡片与回滚（二次确认/禁用提示）、主题列表与游标加载更多、「发布主题版本」区块；
3. 主题详情页 `/themes/[id]`：主题摘要 + 当前 pointers + 版本列表（active 高亮、槽位标记、checksum 简写、大小/文件数/发布信息）与每行「预览」「激活」弹层（`settings_data` JSON 可选校验）；
4. `AdminHeader` 新增「主题」`/themes` 导航入口；
5. 新增 `admin/tests/themes.test.ts`（20 个 `node:test` 用例，mock `global.fetch`）并接入 `tsconfig.test.json` 与 `package.json` 的 `test` 脚本。

## 2. 页面与组件

| 文件 | 类型 | 职责 |
|---|---|---|
| `admin/lib/themes.ts` | 纯函数 + API | 契约类型与常量（`THEME_SLOTS`、`THEME_PACKAGE_MAX_BYTES = 15 MiB`）；槽位/指针/版本展示纯函数；`parseSettingsDataInput` 与请求体构造；错误码中文映射（含 `details` 字段清单）；`validateThemePackageFile`；`mergeThemes`；`listThemes`/`getThemeState`/`getTheme`/`publishTheme`/`previewTheme`/`activateTheme`/`rollbackTheme` |
| `admin/components/ThemePointerCards.tsx` | `'use client'` 只读组件 | 三槽位指针卡片（active/previous/preview）：`theme_key@version`、checksum 简写（`title` 全量）、更新时间、操作者、`settings_data` 折叠 JSON；供列表页与详情页复用 |
| `admin/app/themes/page.tsx` | 页面（客户端） | 当前状态卡片 + 整体回滚（禁用提示/二次确认/刷新）、主题列表（槽位徽标、版本数、更新时间、查看详情/回滚按钮）与加载更多、发布主题版本表单、空态/错误态/通知 |
| `admin/app/themes/[id]/page.tsx` | 页面（客户端） | 主题摘要、当前 pointers、版本列表（active 高亮 + 槽位标记）与「预览」「激活」弹层（`settings_data` JSON 可选输入与校验、二次确认） |
| `admin/components/AdminHeader.tsx` | 共享导航 | 新增「主题」`/themes` 链接（位于「扩展」与「特性开关」之间，最小增量） |
| `admin/tests/themes.test.ts` | 测试 | 20 个 `node:test` 用例（`// spec: UC-ADMIN-005`） |
| `admin/tsconfig.test.json` | 配置 | `include` 追加 `lib/themes.ts` |
| `admin/package.json` | 配置 | `test` 脚本追加 `.test-dist/tests/themes.test.js`（保留既有 brands/media/extensions/slots） |

## 3. 主题管理页 `/themes`

### 3.1 当前状态卡片（三槽位）

- 数据加载：`getThemeState()` → `GET /api/admin/v1/themes/state`；`normalizePointers` 把缺失/未设置槽位统一为 `null`。
- 三个槽位卡片：`active`（「当前生效（active）」绿色 `.badge`）、`previous`（「上一版本（previous）」蓝色 `.badge-info`）、`preview`（「预览中（preview）」琥珀色 `.badge-warn`）。
- 每个已设置槽位展示：`theme_key@version`（`pointerBadge`）、checksum 简写（`shortChecksum`：保留 `sha256:` 前缀并截断 hex 前 12 位，`title` 显示完整值）、更新时间（`formatDateTime`）、操作者（`updated_by` 为空显示 `—`）、`<details>` 折叠展示 `settings_data`（`formatSettingsData` 格式化 JSON）；未设置槽位显示「未设置」。
- 回滚按钮：可用性由 `canRollback(pointers)`（`previous` 槽位非空）决定；无 previous 时按钮 `disabled` 并通过 `title` 与卡片顶部说明提示「没有可回滚的上一版本（previous 未设置）：首次激活新版本后，旧 active 才会进入 previous 槽位」。点击后 `window.confirm` 二次确认（说明将把 `previous` 恢复为 active、与当前 active 交换、恢复 previous 的 `settings_data` 快照，连续回滚交替），确认后调用 `rollbackTheme()`（空 body，带 `Idempotency-Key`）→ 200 更新指针、提示「已回滚：当前生效 theme_key@version」并刷新状态与主题列表；失败经 `themeResultError` 展示中文提示；401 跳转 `/login`。
- 状态加载失败显示错误 + 「重试」；提供「刷新状态」按钮。

### 3.2 主题列表

- 数据加载：`listThemes({ limit: 20, cursor })` → `GET /api/admin/v1/themes?limit=&cursor=`；`next_cursor` 空串/null 归一为 `null`。
- 表格列：主题（`name` + `theme_key` code）、供应商（`vendor`）、槽位徽标（`active_version` 绿 / `previous_version` 蓝 / `preview_version` 琥珀；全空显示「未设置」）、版本数（`version_count`）、更新时间（`updated_at`）、操作。
- 操作：「查看详情」链接 `/themes/{id}`；「回滚到上一版本」按钮按 `canRollback(pointers)` 启用/禁用（全局回滚，确认后刷新）。
- 游标分页：`next_cursor` 非空显示「加载更多」，点击后带 `cursor` 请求下一页并用 `mergeThemes` 按 `id` 去重拼接（复用 `pagination.ts` 的 `mergeUniquePage`）。
- 空态：「暂无主题。点击「发布主题版本」上传主题 ZIP 包发布第一个版本。」；错误态显示错误 + 「重试」；401 跳转 `/login`。

### 3.3 发布主题版本

- 可折叠区块（标题栏「发布主题版本」按钮展开/收起）。
- 文件选择：`<input type="file" accept=".zip,application/zip">`；选择后立即调用 `validateThemePackageFile`：非空、文件名以 `.zip` 结尾（大小写不敏感）、大小 ≤ 15 MiB（`THEME_PACKAGE_MAX_BYTES = 15 * 1024 * 1024`，与后端 `domain.MaxUploadBytes` 一致）；不通过时展示中文错误且提交被拦截（不发请求）。展示已选文件名与 `formatBytes` 大小。
- 提交：`publishTheme(file)` → 直接 `fetch(`${API_BASE}/api/admin/v1/themes`, { method: 'POST', headers, body: FormData })`：
  - `FormData` 仅含字段 `file`（附文件名）；`accept=".zip,application/zip"`；
  - 请求头仅 `Accept: application/json`、`Authorization: Bearer <token>`（localStorage `niceshoply.admin_token`）、`Idempotency-Key`；**不手动设置 `Content-Type`**（由运行时生成 multipart boundary）；
  - 成功：201 提示「已发布 theme_key@version」；200 提示「版本已存在（幂等）：theme_key@version」；随后收起表单、重置文件输入并刷新列表与状态；
  - 400 `VALIDATION_FAILED`：`themeResultError` 输出「请求参数校验失败（field: reason；…）：后端 message」，把 `details` 拼成字段清单在表单内展示（`white-space: pre-wrap`）；
  - 409 `CONFLICT_DUPLICATE`：提示「同一主题版本已存在但内容不同（checksum 不一致），请提升版本号后重新发布：后端 message」；
  - 401：清除 token 并跳转 `/login`；网络异常显示「无法连接 API」。

## 4. 主题详情页 `/themes/[id]`

- 路由参数经 `useParams()` 读取，`getTheme(id)` → `GET /api/admin/v1/themes/{themeId}`（`encodeURIComponent` 编码）；404 显示「主题不存在或已被删除」+ 重试；401 跳转 `/login`。
- 顶部「← 返回主题列表」链接；标题展示主题名称与 `theme_key` code。
- **主题摘要**卡片：`theme_key`、`name`、`vendor`、`version_count`、`updated_at`，提供「刷新」按钮。
- **当前指针**卡片：复用 `ThemePointerCards` 展示 active/previous/preview 三槽位。
- **版本列表**：`sortThemeVersions(detail.versions)` 按 `created_at DESC, id DESC` 排序（返回新数组，不修改入参），列为：
  - 版本：`v{version}`；命中 `active` 槽位的行整行浅绿高亮（`background: #f0fdf4`）并附「当前生效版本」说明；
  - 状态标记：`versionSlotMarks(v, pointers)` 按 `active → previous → preview` 输出徽标（仅当指针 `theme_id` 与 `version` 都与该行一致，避免不同主题同版本号误标；同一版本可同时命中多个槽位）；
  - checksum（`shortChecksum` 简写，`title` 全量）、`file_count`、`size_bytes`（`formatBytes` 人类可读）、`created_at`（`formatDateTime`）、`created_by`（`—` 或 code）。
- 每行操作：
  - **预览**：打开弹层填写 `settings_data`（可选，textarea 占位符 `{"logo":"..."}`），提交前 `parseSettingsDataInput` 校验（空串 → 省略 `settings_data`；否则必须是 JSON 对象）；请求 `POST /api/admin/v1/themes/{themeId}/preview`，body `{version, settings_data?}` + `Idempotency-Key`；200 关闭弹层、提示「已设置预览版本 theme_key@version（仅更新 preview 槽位）」并刷新详情与状态。
  - **激活**：打开弹层（即二次确认步骤：展示版本、checksum 简写、将复算 checksum 且旧 active 转入 previous 的提示），同样可填 `settings_data` JSON；点击「确认激活」后请求 `POST /api/admin/v1/themes/{themeId}/activate`，body `{version, settings_data?}` + `Idempotency-Key`；当前已是 active 的版本行按钮禁用并提示「当前已是生效版本」（后端同版本激活幂等返回，不覆盖 previous）；200 提示「已激活 theme_key@version」并刷新详情与状态。
  - 弹层内错误展示：JSON 校验错误本地提示不发请求；接口错误经 `themeResultError` 展示（400 details、404、409 `THEME_CHECKSUM_MISMATCH`、503 `THEME_STORAGE_UNAVAILABLE` 等）；提交中禁用关闭/取消防重复提交；401 跳转 `/login`。

## 5. 标签与徽标

| 槽位 | 文案（`themeSlotLabel`） | 徽标类（`themeSlotBadgeClass`） |
|---|---|---|
| `active` | 当前生效（active） | `badge`（绿） |
| `previous` | 上一版本（previous） | `badge badge-info`（蓝） |
| `preview` | 预览中（preview） | `badge badge-warn`（琥珀） |

- 指针展示 `pointerBadge(pointer)`：`theme_key@version`；`null/undefined` → 「未设置」。
- checksum 简写 `shortChecksum`：`sha256:<hex>` 展示为 `sha256:<前 12 位>…`（不超长不加省略号）；空值 → `—`。
- `sortThemeVersions`：按 `created_at` 降序，时间相同按 `id` 降序（与契约列表顺序一致），无法解析的时间按 0 处理。

## 6. 错误码 → 中文提示（`themeErrorMessage(code, message, details, fallback)`）

规则：命中错误码 → `中文提示（details 字段清单）：后端 message`（无 details 则无括号段；`message` 为空或等于提示/错误码时只返回中文段）；未命中错误码 → 后端 `message`，其次 details 字段清单，最后 `fallback`（默认「操作失败」）。details 元素支持 `{field?, reason}`（`reason` 缺失时回退 `message`）与纯字符串，格式化为 `field: reason` 并以「；」连接。

| code | 中文提示 |
|---|---|
| `VALIDATION_FAILED` | 请求参数校验失败（附带 details 字段清单，例如 `theme.json: templates.checkout is locked；file: uploaded theme package too large`） |
| `VALIDATION_REQUIRED_FIELD` | 缺少必填字段 |
| `VALIDATION_INVALID_FORMAT` | 参数格式不正确 |
| `NOT_FOUND` | 主题或版本不存在（可能已删除或不属于当前租户） |
| `CONFLICT_DUPLICATE` | 同一主题版本已存在但内容不同（checksum 不一致），请提升版本号后重新发布 |
| `CONFLICT_NO_PREVIOUS_VERSION` | 没有可回滚的上一版本（previous 槽位为空） |
| `CONFLICT_IDEMPOTENCY` | 重复请求与首次请求不一致，请刷新后重试 |
| `THEME_CHECKSUM_MISMATCH` | 主题版本文件校验和不一致（对象存储内容缺失或被篡改），已取消操作 |
| `THEME_STORAGE_UNAVAILABLE` | 主题存储暂不可用，请稍后重试 |
| `AUTH_UNAUTHENTICATED` / `AUTH_TOKEN_EXPIRED` | 登录已失效，请重新登录 |
| `AUTH_FORBIDDEN` | 当前账号没有主题管理权限（需要 themes:manage） |

`themeResultError(r, fallback)` 从 `api()` 返回的 `ApiResult` 中取 `data.code`/`data.message`/`data.details` 统一映射（上传发布失败时 `publishTheme` 把错误响应体保留在 `data` 中，便于同样读取 `details`）。

## 7. 鉴权与请求约定

- JSON 请求统一经 `admin/lib/api.ts` 的 `api()`：携带 `Authorization: Bearer <token>`（`localStorage['niceshoply.admin_token']`）；写操作（preview/activate/rollback）`idem: true` 自动生成 `Idempotency-Key`。
- 发布上传为直接 `fetch` + `FormData`，同样携带 Bearer 与 `Idempotency-Key`（契约必填），不手动设置 `Content-Type`；401 调用 `redirectToLogin()`（清 token + 跳 `/login`）。
- 回滚空 body：`buildThemeRollbackRequest(undefined)` 返回 `undefined`，`rollbackTheme()` 不发送 body 也不发送 `Content-Type`；提供 `settings_data` 时发送 `{settings_data}` 并带 `Content-Type: application/json`。
- 请求体构造遵循契约 `additionalProperties: false`：`buildThemeVersionRequest(version, settings_data?)` 仅在提供 `settings_data` 时发送该字段（省略 = 后端写入 `{}`）。
- 所有页面收到 401 后执行 `window.location.href = '/login'`。

## 8. 限制与已知取舍

1. 回滚是租户级操作（交换全局 `active`/`previous`，不区分主题）；列表行内「回滚到上一版本」按钮按 `canRollback(pointers)` 全局可用性启用，可在任意行触发，确认弹窗会明确展示将被恢复的 `previous` 指针 `theme_key@version`。若需只允许在 previous 所属主题行操作，可在后续迭代收紧。
2. 回滚沿用 admin 现有风格使用原生 `window.confirm` 二次确认；预览/激活使用自定义弹层（含 `settings_data` 输入，「确认激活」按钮即二次确认动作），未额外叠加 `window.confirm`。
3. 前端发布校验只做非空、`.zip` 扩展名与 ≤ 15 MiB 的轻量前置校验；主题包结构与 `theme.json` 语义校验完全由服务端执行，错误通过 400 `VALIDATION_FAILED` + `details` 展示。若服务端调整上传上限，前端常量不会自动同步，服务端错误仍会按错误映射提示。
4. 主题列表无搜索/筛选（契约仅支持 `limit`/`cursor`）；`updated_at` 的变化以主题/版本发布与指针变更后的服务端返回为准，操作成功后统一刷新列表第一页与状态。
5. 版本列表按契约顺序 `created_at DESC, id DESC` 展示，未按 SemVer 排序（例如预发布版本或回填历史版本的先后以发布时间为准）。
6. 未改动 `admin/lib/api.ts`、`admin/lib/pagination.ts`、`admin/lib/format.ts`、`admin/lib/media.ts`、`admin/app/globals.css`；未新增 npm 依赖；未运行 `run-gen.ps1`；未修改 `niceshoply/api/**`、`niceshoply-shared/**`、契约或其它产品目录。
7. `niceshoply/docs/spec/traceability.yaml` 未修改（按任务约束由 lead 统一合并）。

## 9. 测试与验证

- 单测（真实执行）：沿用 Node `node:test` + `tsc -p tsconfig.test.json` → `.test-dist/` 方案（不新增依赖）。
  - `admin/tests/themes.test.ts`（20 个用例，`// spec: UC-ADMIN-005`）：列表查询串/游标规范化、`mergeThemes` 去重、`getTheme` 路径编码与 `getThemeState` 空槽位规范化、发布 multipart 字段 `file`/Bearer/`Idempotency-Key`/不设 `Content-Type`、发布前置校验（空文件/非 ZIP/超 15 MiB 不发请求）、201 与 200 提示区分、400 `details` 映射、preview/activate 路径/方法/请求体/幂等头、rollback 空 body 不发送 `Content-Type` 与携带 `settings_data` 的 JSON 请求体、401 清 token 与上传跳转 `/login`、`parseSettingsDataInput` 各类输入、错误码中文映射与 `details` 字段清单、`themeResultError`、`canRollback`/`pointerBadge`/`normalizePointers`、`versionSlotMarks` 与槽位文案/徽标、`sortThemeVersions`（不改入参）、`shortChecksum`/`formatSettingsData`、`validateThemePackageFile`、`publishResultMessage`/`buildThemeVersionRequest`/`buildThemeRollbackRequest`。
  - 既有 `brands.test.ts`、`media.test.ts`、`extensions.test.ts`、`slots.test.ts` 保留并继续通过。
  - 命令与结果：`pnpm -C niceshoply/admin test` → `84 tests / 84 pass / 0 fail`（exit 0）。
- 构建与类型：
  - 命令：`powershell -NoProfile -ExecutionPolicy Bypass -File .agents/verify-web.ps1 -App admin -Build`（工作区根目录）
  - 结果：`typecheck OK`；`next build` 编译与 TypeScript 检查通过，静态生成 13/13；路由表新增 `/themes`（Static）与 `/themes/[id]`（Dynamic）；`build OK`，exit 0。
- 未执行：浏览器端交互 E2E（无 Playwright 环境，沿用既有债务）；`verify-spec.ps1` 需 docker（按约束不运行），UC 卡测试名映射已人工核对。

## 10. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| `UC-ADMIN-005` 未写入 `docs/spec/traceability.yaml`（按约束不改，由 lead 统一合并） | lead | 合并时确认 |
| 主题管理前后端浏览器端到端联调（真实对象存储/DB 下发布→预览→激活→回滚）未在浏览器中执行，仅通过单测验证请求构造与错误映射 | lead | 集成联调阶段 |
| 主题列表行内回滚为租户级全局操作，是否收紧到 previous 所属主题行待产品确认 | lead | 后续迭代 |
