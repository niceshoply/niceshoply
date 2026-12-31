# 功能规格：Admin 后台扩展管理 + 包管理 + 发布者公钥界面

- 需求 ID：`REQ-NICESHOPLY-053`（扩展宿主与插件生态）、`REQ-NICESHOPLY-055`（本地/离线扩展安装）
- 所属系统/产品目录：`niceshoply` / `niceshoply/admin`
- 状态：已实现（`verify-web.ps1 -App admin -Build` 通过；`pnpm -C niceshoply/admin test` 64 个单测全部通过）
- 版本：W20（管理后台消费端）
- 关联契约：`niceshoply-shared/contracts/openapi/niceshoply-admin-v1.yaml`（`/api/admin/v1/extensions*`、`/api/admin/v1/extension-packages*`、`/api/admin/v1/extension-publisher-keys*`、`ExtensionInstallation*`、`ExtensionPackageResult`、`ExtensionVersion*`、`ExtensionPublisherKey*`）；`niceshoply-extension-api-v1.yaml`（`POST /api/ext/v1/oauth/authorize`）
- 关联文档：`niceshoply/docs/spec/extensions/extension-host.md`（W6）、`extension-webhooks-slots.md`（W13）、`package-management.md`（W14）、`features/admin-extension-slots.md`（W16，只读参考）
- 关联 UC：`UC-ADMIN-003`（扩展管理界面）、`UC-ADMIN-004`（包管理与发布者公钥界面）；补齐 W16 遗留 `UC-EXT-017`（admin slots 纯函数）

## 1. 背景与目标

W6/W13/W14 已交付扩展宿主、Webhook 订阅摘要/Admin Slot 与包管理/本地 Registry 的后端与冻结契约（RFC-2027-002/004/005）。本任务只在 `niceshoply/admin` 内补齐管理后台消费端：

1. 纯函数 + API 封装层 `admin/lib/extensions.ts`（类型、生命周期动作矩阵、Manifest 解析校验、包来源表单校验与请求体构造、发布者公钥表单校验、OAuth/PKCE 工具、错误码中文映射、游标拼接 helper、全部管理端端点封装与 multipart 上传）；
2. 扩展管理页 `/extensions`：列表/状态筛选/加载更多、Manifest 直装表单、从包安装表单（5 种来源）、行内启用/禁用/升级/回滚/卸载、Webhook 订阅摘要弹层、版本历史弹层、升级弹层、OAuth 授权链接助手弹层；
3. 发布者公钥页 `/extensions/publisher-keys`：列表、新增（name + Ed25519 PEM）、吊销二次确认、加载更多、空态/错误态；
4. `AdminHeader` 新增「扩展」`/extensions` 入口；
5. 补齐 W16 遗留：`admin/lib/slots.ts` 改为相对导入 `./api`、加入 `tsconfig.test.json`、新增 `admin/tests/slots.test.ts`（9 个用例）与 `UC-EXT-017.yaml`。

## 2. 页面与组件

| 文件 | 类型 | 职责 |
|---|---|---|
| `admin/lib/extensions.ts` | 纯函数 + API | 契约类型与标签/徽标映射、`availableActions` 状态矩阵、`extensionErrorMessage`/`extensionResultError`、`parseManifestText`、`validateGrantedSelection`/`buildInstallRequest`、`PackageSourceDraft` 校验/构造、`buildRollbackRequest`、发布者公钥校验/构造、OAuth 表单校验/PKCE 工具、`mergeExtensions`/`mergeExtensionVersions`/`mergePublisherKeys`、全部端点函数与 `uploadExtensionPackage` |
| `admin/components/ExtensionPackageForm.tsx` | `'use client'` 组件 | 包来源受控表单：按 `source_type` 显示对应字段（local_dir/zip_file/git/registry/upload），供「从包安装」面板与「升级」弹层复用 |
| `admin/app/extensions/page.tsx` | 页面（客户端） | 扩展列表、状态筛选、游标加载更多、Manifest 直装、从包安装、行内生命周期动作、Webhook/版本历史/升级/OAuth 弹层、空态/错误态/通知 |
| `admin/app/extensions/publisher-keys/page.tsx` | 页面（客户端） | 发布者公钥列表、新增表单、吊销二次确认、游标加载更多、空态/错误态 |
| `admin/components/AdminHeader.tsx` | 共享导航 | 新增「扩展」`/extensions` 链接（在 W17 已改文件上做最小增量） |
| `admin/app/globals.css` | 共享样式 | 追加 `.badge-info`（蓝）、`.badge-warn`（琥珀）两个徽标类（复用既有 `.badge`/`.badge-muted`/`.card`/`.modal*`/`.row`/`.error`/`.ok`） |
| `admin/lib/slots.ts` | 纯函数（W16 遗留修复） | 顶部 `@/lib/api` 别名改为相对导入 `./api`，使其可在 Node `node:test` 编译运行 |
| `admin/package.json` | 配置 | `test` 脚本追加 `.test-dist/tests/extensions.test.js` 与 `.test-dist/tests/slots.test.js`（保留 brands/media） |
| `admin/tsconfig.test.json` | 配置 | `include` 追加 `lib/extensions.ts`、`lib/slots.ts` |

## 3. 扩展管理页 `/extensions`

### 3.1 列表

- 数据加载：`listExtensions({ status, limit: 20, cursor })` → `GET /api/admin/v1/extensions?status=&limit=&cursor=`；`next_cursor` 空串/null 归一化为 `null`。
- 表格列：名称（`<strong>`，下方 `plugin_id` 用 `code`）、版本（`v{version}`）、运行时徽标（`Remote` 蓝 / `Sidecar` 琥珀 / `WASM` 灰）、状态徽标（见 §5）、已授权能力（`已授权 granted/declared` + 能力 `code` 徽标；为空显示「未授权任何能力」）、安装时间（`formatDateTime`）、操作。
- 状态筛选：下拉「全部状态 + `discovered/installed/enabled/disabled/upgrading/uninstalled` 中文标签」；切换后清空当前列表并从第一页重新加载。
- 游标分页：`next_cursor` 非空时显示「加载更多」，点击后带 `cursor` 请求下一页并用 `mergeExtensions` 按 `id` 去重拼接（复用 `pagination.ts` 的 `mergeUniquePage`）。
- 空态：无筛选时「暂无扩展。点击「安装扩展（Manifest）」或「从包安装」开始。」；有筛选时「该状态下暂无扩展。」。
- 错误态：加载失败显示错误信息与「重试」；401 跳转 `/login`；网络异常显示「无法连接 API」。

### 3.2 安装扩展（Manifest 直装）

- 可折叠面板：文本域粘贴 `plugin.json` 内容，或文件选择 `.json` 读入文本域；每次文本变化调用 `parseManifestText` 做前置校验并展示解析结果（名称/`id`/版本/运行时）。
- `parseManifestText` 规则（轻量前置，完整 Schema 校验仍由服务端执行）：
  - 非空；合法 JSON；必须是对象（非数组/null）；
  - `schemaVersion` 必须为 `"1"`；
  - `id` 为反向域名小写（`^[a-z0-9]+(\.[a-z0-9-]+)+$`）；`name` 非空；`version` 为 SemVer；
  - `runtime` 为对象且 `type ∈ remote|sidecar|wasm`、`entry` 非空；
  - `capabilities` 为非空字符串数组（去重后返回，用于授权勾选）。
- 授权能力：解析成功后按 Manifest 的 `capabilities` 渲染复选框（默认全选）。`buildInstallRequest` 规则：
  - 全选（任意顺序）或未提供选择 → 省略 `granted_capabilities`（契约：省略时授予全部）；
  - 仅勾选部分 → 显式提交子集（按 Manifest 能力顺序）；
  - 勾选为空 → `validateGrantedSelection` 本地拦截「至少需要授予一项能力」，不发请求；即使绕过校验构造，也会提交空数组（由后端 400 拒绝）而**绝不静默变成全部授予**。
- `source` 可选输入（默认 `local`，≤200 字符），去空白后随请求发送。
- 提交：`installExtension(buildInstallRequest(...))` → `POST /api/admin/v1/extensions`（Bearer + `Idempotency-Key`）；201 提示「扩展「name」vX 已安装（状态：installed），启用后才会运行」，重置表单、收起面板并刷新列表第一页；400/409 等显示 `extensionErrorMessage` 中文映射并保留后端 `message`。

### 3.3 从包安装

表单由 `ExtensionPackageForm` 呈现，来源选择与发送字段矩阵：

| 表单来源 | 请求方式 | 发送字段（契约 `additionalProperties:false`，绝不发送其它来源字段） |
|---|---|---|
| `local_dir` | `POST /api/admin/v1/extension-packages` JSON | `source_type` + `path`（必填）+ 公共可选 |
| `zip_file` | 同上 | `source_type` + `path`（必填）+ 公共可选 |
| `git` | 同上 | `source_type` + `url`（必填）+ 可选 `ref`/`subdir` + 公共可选 |
| `registry` | 同上 | `source_type` + `id`（必填）+ 可选 `version` + 公共可选 |
| `upload` | `POST /api/admin/v1/extension-packages/upload` multipart | `file`（必填）、`signature`（可选）、`allow_unsigned`（仅勾选时发送 `"true"`）；不发送 `granted_capabilities` |

- 公共可选：`allow_unsigned`（仅 `true` 时发送）、`signature`（去空白）、`granted_capabilities`（逗号/空白分隔去重，留空省略）。
- 前置校验 `validatePackageDraft`：local_dir/zip_file 的 `path` 必填；git 的 `url` 必填、`ref` 不得以 `-` 开头且 ≤200 字符、`subdir` 必须是干净相对目录（禁止 `..`、`.`、空段、反斜杠、绝对路径）；registry 的 `id` 必须为反向域名、`version` 若填必须为 SemVer；upload 的文件校验交给 `validateExtensionPackageFile`（非空且 ≤64 MiB = `EXTENSION_PACKAGE_MAX_BYTES`）。
- 上传实现 `uploadExtensionPackage`：直接 `fetch(`${API_BASE}/api/admin/v1/extension-packages/upload`)`，`FormData` 字段 `file`（附文件名）、可选 `signature`、可选 `allow_unsigned='true'`；头仅 `Accept`、`Authorization: Bearer <token>`、`Idempotency-Key`，**不手动设置 `Content-Type`**（交给浏览器/运行时生成 multipart boundary）；401 清除本地 token 并跳转 `/login`；其它错误经 `extensionErrorMessage(code, message)` 映射（保留后端 `message`）。
- 成功提示：`已从扩展包安装（或已从上传 ZIP 安装）「name」：版本 vX，签名状态 <signature_status 中文>，校验和 <前 24 位>…`，重置表单并把新 installation 并入列表（筛选不匹配时重新加载第一页）。

### 3.4 行内操作矩阵

`availableActions(status)` 定义可执行的生命周期动作（`webhook 摘要`、`版本历史`、`授权链接` 是常驻辅助入口，不在此列表内）：

| 状态 | 可执行动作（按钮顺序） |
|---|---|
| `installed` | 启用、升级、回滚、卸载 |
| `disabled` | 启用、升级、回滚、卸载 |
| `enabled` | 禁用（Kill Switch）、升级、回滚、卸载 |
| `discovered` / `upgrading` / `uninstalled` / 未知 | 无（仅保留 Webhook / 版本历史；`uninstalled` 不显示授权链接） |

- 启用：`POST …/{id}/enable` → 200 用返回的 installation 更新行（筛选不匹配时重载列表）。
- 禁用（Kill Switch）：`window.confirm` 二次确认（提示会立即撤销全部 access/refresh token、再次启用后旧令牌仍失效、并停用 Webhook 订阅）→ `POST …/{id}/disable`。
- 升级：打开升级弹层（见 3.5），提交 `POST …/{id}/upgrade`（`ExtensionPackageRequest` JSON）。
- 回滚：二次确认（提示会撤销全部令牌、连续回滚会在最近两个版本间交替）→ `POST …/{id}/rollback`（空 body；行内不提交 `granted_capabilities`，授权规则按交集、不静默扩权）→ 200 用 `result.installation` 更新并提示目标版本与 `signature_status`；无上一版本时后端返回 409 `CONFLICT_NO_PREVIOUS_VERSION`，UI 显示「没有可回滚的上一版本」。
- 卸载：二次确认并展示数据处置提示（`data_disposition = delete`：KV/Records 数据永久删除；`retain`：数据保留但卸载后不可再访问，重新安装时清空）→ `DELETE …/{id}`（带 `Idempotency-Key`）：
  - 200 + `ExtensionInstallation`（`status=uninstalled`）→ 更新/重载行并提示「已卸载（数据处置：…）」；
  - 204 空响应 → 重载当前列表并提示「已卸载」。
- 任何生命周期动作失败时，`extensionResultError(r)` 从响应体提取 `code` 与 `message` 映射为中文提示并在顶部通知区展示（`role="status"` 的 `.error`）。

### 3.5 弹层

- **Webhook 订阅摘要**（`GET /api/admin/v1/extensions/{id}/webhooks`）：展示 `topics` 徽标、`url`、`active` 徽标（订阅中/已停用）、`updated_at`；仅展示摘要，契约响应不含签名 secret；空列表提示「该扩展暂无 Webhook 订阅…」；失败显示错误 + 重试（401 跳 `/login`）。
- **版本历史**（`GET /api/admin/v1/extensions/{id}/versions?limit=20&cursor=`）：列 `version`（附 runtime）、`status`（active 绿 / previous 蓝 / archived 灰）、`signature_status`、`source_type`（+ `source_ref`）、`checksum`（前 24 位，`title` 显示完整值）、`created_at`；游标「加载更多」用 `mergeExtensionVersions` 去重拼接；空态/错误态/重试。
- **升级弹层**：显示 `plugin_id` 与当前版本，复用 `ExtensionPackageForm`（不含 upload 来源）；提示「新包 plugin_id 必须一致且版本严格大于当前版本；升级会撤销该扩展的全部令牌」；提交成功提示 `升级成功「name」：版本 vX，签名状态 …，校验和 …`，并用 `result.installation` 更新行（注意：新版本扩大能力且未显式传 `granted_capabilities` 时服务端会把状态降为 `installed`，UI 按返回值展示）。
- **OAuth 授权链接助手**（可选加分项，`POST /api/ext/v1/oauth/authorize`）：
  - 入口：非 `uninstalled` 行内的「授权链接」按钮；预填 `plugin_id`、`scope`（= 当前 `granted_capabilities` 空格拼接）、随机 `state`；
  - 校验 `validateOAuthDraft`：`plugin_id` 反向域名；`redirect_uri` 为绝对 URI 且除 `localhost`/`127.0.0.1`/`::1` 外必须 https；`scope` 至少一项（空格拆分去重）；`state` 长度 8..200；
  - 浏览器端生成 PKCE：`generateCodeVerifier()`（32 字节随机 → 43 字符 base64url）、`pkceChallengeS256(verifier)`（`crypto.subtle.digest('SHA-256', ...)` → base64url）。`crypto.subtle` 仅在安全上下文（HTTPS 或 localhost）可用，不可用时弹层显示中文错误「当前环境不支持 WebCrypto（crypto.subtle 仅在 HTTPS 或 localhost 下可用）」；
  - 成功 201 展示 `code`、`redirect_to`、`expires_in`、`code_verifier`（交给 Remote App 用 PKCE 换取令牌）、`code_challenge`，每项带「复制」按钮（`navigator.clipboard.writeText`，失败提示手动复制）。

## 4. 发布者公钥页 `/extensions/publisher-keys`

- 数据加载：`listPublisherKeys({ limit: 20, cursor })` → `GET /api/admin/v1/extension-publisher-keys?limit=&cursor=`；游标加载更多用 `mergePublisherKeys` 按 `id` 去重拼接。
- 表格列：名称（下方 `id`）、算法（`Ed25519`）、指纹（完整 `fingerprint`，`word-break: break-all`）、状态徽标（`active` 绿 / `revoked` 灰）、创建时间、吊销时间（`revoked_at`，空显示 `—`）、操作（`active` 显示吊销按钮，`revoked` 显示「已吊销」）。
- 新增（可折叠表单）：`name`（1..100 字符）+ `public_key_pem` 文本域；提示 `-----BEGIN PUBLIC KEY-----` … `-----END PUBLIC KEY-----` 与 Ed25519（PKIX）格式；`validatePublisherKeyDraft` 拒绝空名称/超长、缺失 BEGIN/END 块、多个 PUBLIC KEY 块，以及任何 `-----BEGIN PRIVATE KEY-----`/`OPENSSH PRIVATE KEY` 私钥；提交 `createPublisherKey(buildPublisherKeyRequest(draft))` → `POST /api/admin/v1/extension-publisher-keys`（`Idempotency-Key`）；201 提示并刷新列表第一页；409 重复指纹/重名显示中文映射 + 后端 `message`。
- 吊销：`window.confirm` 二次确认（提示吊销后该公钥不再参与验签且不可恢复）→ `DELETE /api/admin/v1/extension-publisher-keys/{keyId}`（幂等，200 返回吊销后的记录）；成功后原位更新该行状态与 `revoked_at` 并提示；失败显示错误通知。
- 空态「暂无发布者公钥。点击「添加公钥」注册 Ed25519 公钥后，才能验证 sidecar/wasm 扩展包签名。」；错误态带「重试」；401 跳 `/login`。

## 5. 标签与徽标

| 字段 | 取值 → 文案 | 徽标类 |
|---|---|---|
| status | `discovered` 已发现 / `installed` 已安装 / `enabled` 已启用 / `disabled` 已禁用 / `upgrading` 升级中 / `uninstalled` 已卸载 | enabled `.badge`；installed/upgrading `.badge.badge-info`；disabled `.badge.badge-warn`；其余 `.badge.badge-muted` |
| runtime_type | `remote` Remote / `sidecar` Sidecar / `wasm` WASM | remote `.badge-info`；sidecar `.badge-warn`；wasm `.badge-muted` |
| signature_status | `verified` 已验证 / `unsigned` 未签名 / `not_required` 无需签名 / `none` 无签名 | verified `.badge`；unsigned `.badge-warn`；not_required `.badge-info`；none `.badge-muted` |
| 版本 status | `active` 当前生效 / `previous` 上一版本 / `archived` 已归档 | active `.badge`；previous `.badge-info`；archived `.badge-muted` |
| source_type | `local_dir` 本地目录 / `zip_file` ZIP 文件 / `git` Git 仓库 / `registry` 本地 Registry / `manifest` Manifest 直装 | — |
| data_disposition | `retain` 保留 / `delete` 删除 | — |
| 公钥 status | `active` 启用中 / `revoked` 已吊销 | active `.badge`；revoked `.badge-muted` |

## 6. 错误码 → 中文提示（`extensionErrorMessage(code, message)`）

规则：命中错误码 → `中文提示：后端 message`（`message` 为空或与提示/错误码相同时只返回中文提示）；未命中错误码 → 原样返回后端 `message`；两者都为空 → 返回 `fallback`（默认「操作失败」）。

| code | 中文提示 |
|---|---|
| `VALIDATION_FAILED` | 请求参数校验失败 |
| `VALIDATION_REQUIRED_FIELD` | 缺少必填字段 |
| `VALIDATION_INVALID_FORMAT` | 参数格式不正确 |
| `EXT_PACKAGE_INVALID` | 扩展包无效（解包失败或 Manifest 校验未通过） |
| `EXT_PACKAGE_SOURCE_INVALID` | 扩展包来源不合法（路径、URL、ref 或 subdir 不在允许范围内） |
| `EXT_UNSIGNED_NOT_ALLOWED` | 服务端未开启允许未签名安装（EXTENSION_ALLOW_UNSIGNED=false） |
| `EXT_PACKAGE_CHECKSUM_MISMATCH` | 扩展包校验和与 Registry 记录不一致 |
| `EXT_PACKAGE_NOT_FOUND` | Registry 中未找到对应的扩展或版本 |
| `EXT_SIGNATURE_REQUIRED` | 该运行时类型必须提供有效签名（sidecar/wasm 默认要求签名） |
| `EXT_SIGNATURE_INVALID` | 扩展包签名无效，或未找到匹配的启用发布者公钥 |
| `EXT_PACKAGE_SOURCE_UNAVAILABLE` | 扩展包来源暂不可用（git 不可用，或 Registry 未配置/不可读） |
| `CONFLICT_STATE` | 当前状态不允许该操作，请刷新列表后重试 |
| `CONFLICT_DUPLICATE` | 已存在重复记录（同 plugin_id、同版本、重名公钥或重复指纹） |
| `CONFLICT_NO_PREVIOUS_VERSION` | 没有可回滚的上一版本 |
| `CONFLICT_IDEMPOTENCY` | 重复请求与首次请求不一致，请刷新后重试 |
| `AUTH_UNAUTHENTICATED` | 登录已失效，请重新登录 |
| `AUTH_FORBIDDEN` | 当前账号没有执行该操作的权限（需要 extensions:install 或 extensions:manage） |
| `NOT_FOUND` | 资源不存在或已被删除 |

## 7. 鉴权与请求约定

- 所有管理端请求通过 `admin/lib/api.ts` 的 `api()` 携带 `Authorization: Bearer <token>`（`localStorage['niceshoply.admin_token']`）；写操作（安装/启停/卸载/包安装/升级/回滚/公钥新增/吊销/OAuth authorize）统一 `idem: true` 生成 `Idempotency-Key`。
- 上传 ZIP 为直接 `fetch` + `FormData`，同样携带 Bearer 与 `Idempotency-Key`（契约声明该参数必填），不手动设置 `Content-Type`。
- 401：`api()` 清除本地 token；`uploadExtensionPackage` 调用 `redirectToLogin()`；页面收到 401 后执行 `window.location.href = '/login'`。
- 请求体构造严格遵循契约 `additionalProperties: false`：`buildPackageRequest` 只发送当前来源允许的字段；`buildInstallRequest` 只在显式勾选子集时发送 `granted_capabilities`。

## 8. W16 遗留补齐（slots）

- `admin/lib/slots.ts` 的 `import { api } from '@/lib/api'` 改为相对导入 `./api`，并可被 `tsconfig.test.json` 编译到 `.test-dist/`（Node 运行期无法解析 `@/` 别名）。
- 新增 `admin/tests/slots.test.ts`（9 个用例，`// spec: UC-EXT-017`）：`slotOrigin` 合法/非法（http/javascript/data/相对/userinfo/非字符串）、`buildInitMessage` 只含协议字段且不含 `entry_url`、`isSlotMessage` ready/resize 校验、`clampSlotHeight` 夹取 80..2000、`slotExpiresAtMs`/`isSlotExpired`、`fetchAdminSlots` 空 resourceId 不发请求、URLSearchParams 编码与 Bearer 头、401 清 token、非 200 透出后端错误与状态码。
- 新增 `niceshoply/docs/spec/uc/UC-EXT-017.yaml`（`status: passing`，tests 指向上述真实用例名与文件）。

## 9. 限制与已知取舍

1. 二次确认（禁用/回滚/卸载/吊销）沿用 admin 现有风格使用原生 `window.confirm`，未做自定义确认弹窗。
2. Client 端 Manifest 校验只做 JSON 结构 + 必填字段 + 常见格式（`schemaVersion`、`id`、`name`、`version`、`runtime.type/entry`、`capabilities` 非空字符串数组）的轻量前置校验，不复制完整 `plugin.schema.json`（枚举取值、兼容性、webhooks/adminUi 语义等仍由服务端校验并返回 `EXT_PACKAGE_INVALID`/`VALIDATION_FAILED`）。
3. `capabilities` 重复项在前端解析时静默去重（服务端仍会按 `uniqueItems` 拒绝，最终以服务端结果为准）。
4. 上传大小上限前端固定为 64 MiB（与契约解包限制一致）；若服务端调整限制，前端前置校验不会同步，服务端错误仍会按 `extensionErrorMessage` 提示。
5. 行内回滚不提交 `granted_capabilities`（空 body）：按后端规则取交集、不悄悄扩权；若管理员需要在回滚时显式确认扩大授权，当前 UI 未提供该输入（可通过 API 直接传 `granted_capabilities`）。
6. 升级弹层只支持 `local_dir`/`zip_file`/`git`/`registry` 四种 JSON 来源（`ExtensionPackageRequest` 定义如此）；升级 ZIP 上传安装需走「卸载后从包安装」（契约未提供 upgrade 的 multipart 端点）。
7. OAuth 授权助手在浏览器本地生成 PKCE verifier/challenge；`crypto.subtle` 仅安全上下文（HTTPS/localhost）可用，非安全上下文会提示错误。`code_verifier` 仅用于开发联调便利展示，生产应由 Remote App 自行生成并保管 verifier（本助手把 verifier 交给管理员临时复制）。
8. 扩展列表无名称/plugin_id 搜索（契约仅支持 `status` 过滤）；未做自动轮询刷新（`upgrading` 状态需手动刷新/重载）。
9. 未改动 `admin/lib/api.ts`、`admin/lib/pagination.ts`、`admin/lib/format.ts`、`admin/lib/media.ts`；未新增 npm 依赖；未运行 `run-gen.ps1`、未修改契约或后端代码。
10. `niceshoply/docs/spec/traceability.yaml` 未修改（按任务约束由 lead 统一合并）。

## 10. 测试与验证

- 单测（真实执行，非伪造）：沿用 W17 的 Node 20 内置 `node:test` + `tsc -p tsconfig.test.json` → `.test-dist/` 方案（admin 无 vitest，不新增依赖）。
  - `admin/tests/extensions.test.ts`（33 个用例，`// spec: UC-ADMIN-003, UC-ADMIN-004`）：列表查询串/游标规范化、合并去重、Manifest 安装请求/鉴权/幂等头、路径编码、启停 POST、卸载 200/204、Webhook 摘要、包请求体按来源裁剪、包表单校验、capability 解析、包安装/升级/回滚（空 body 与显式授权）/版本分页、发布者公钥列表/新增/吊销、错误码与 `ApiResult` 映射、`availableActions` 状态矩阵、Manifest 解析合法/非法、授权选择全/部分/空、公钥 PEM 校验（拒绝私钥）、OAuth 表单校验、base64url + RFC 7636 PKCE S256 测试向量、随机 verifier/state、OAuth 请求构造与 authorize 调用、上传 multipart 字段与 401/422 处理。
  - `admin/tests/slots.test.ts`（9 个用例，`// spec: UC-EXT-017`）：见 §8。
  - 既有 `brands.test.ts`（10）、`media.test.ts`（12）保留并继续通过。
  - 命令与结果：`pnpm -C niceshoply/admin test` → `64 tests / 64 pass / 0 fail`（exit 0）。
- 构建与类型：
  - 命令：`powershell -NoProfile -ExecutionPolicy Bypass -File .agents/verify-web.ps1 -App admin -Build`（在工作区根目录执行）
  - 结果：`typecheck OK`；`next build` 编译/TypeScript/静态生成 12/12 通过；路由表新增 `/extensions`、`/extensions/publisher-keys`（以及既有路由）；`build OK`，exit 0。
- 未执行：浏览器端交互 E2E（无 Playwright 环境，沿用 DEBT-M1-006）；`verify-spec.ps1` 需要 docker（按任务约束不运行），UC 卡与测试名映射由人工核对，traceability 合并由 lead 统一处理。

## 11. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| `UC-ADMIN-003`、`UC-ADMIN-004`、`UC-EXT-017` 未写入 `docs/spec/traceability.yaml`（按任务约束不改，由 lead 统一合并）；W16 文档 `admin-extension-slots.md` 中「vitest 单测待补」的描述已由本轮补齐 `node:test` 单测，未修改该文档（只读参考） | lead | 合并时确认 |
| 升级弹层不支持上传 ZIP（契约无 upgrade multipart 端点）；如需支持应先在契约层新增端点 | lead | 后续迭代 |
| 真实扩展包（Ed25519 签名/Registry/Git）端到端联调未在浏览器中执行，仅通过单测验证请求构造与错误映射 | lead | 集成联调阶段 |
