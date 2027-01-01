# 功能规格：Admin 后台品牌管理 + 媒体库界面

- 需求 ID：`REQ-NICESHOPLY-011`（品牌实体）、`REQ-NICESHOPLY-017`（媒体库与图片上传）
- 所属系统/产品目录：`niceshoply` / `niceshoply/admin`
- 状态：已实现（`verify-web.ps1 -App admin -Build` 通过；`pnpm -C niceshoply/admin test` 24 个单测全部通过）
- 版本：W17（管理后台消费端）/ W50（媒体上传上限跟随 `NEXT_PUBLIC_MEDIA_MAX_BYTES` 配置）
- 关联契约：`niceshoply-shared/contracts/openapi/niceshoply-admin-v1.yaml`（`/api/admin/v1/brands*`、`/api/admin/v1/media/assets*`、`AdminBrand*`、`BrandInput`、`BrandUpdateRequest`、`MediaAsset*`）；公开消费端点 `niceshoply-public-v1.yaml`（`GET /api/v1/catalog/brands*`）
- 关联文档：`niceshoply/docs/spec/features/brands.md`、`niceshoply/docs/spec/features/media.md`（W10 后端/契约规范，只读）；本文件只描述 Admin 前端界面与前端库约定。
- 关联 UC：`UC-ADMIN-001`（品牌界面）、`UC-ADMIN-002`（媒体界面）

## 1. 背景与目标

W10 已交付品牌实体（catalog）与媒体库（media）后端与契约。本任务在 `niceshoply/admin` 内补齐管理后台界面：

1. 纯函数 + API 封装层：`admin/lib/brands.ts`、`admin/lib/media.ts`（分页工具 `admin/lib/pagination.ts`、格式化 `admin/lib/format.ts`），可直接单测；
2. 品牌页面：`/brands` 列表（状态筛选、游标加载更多、新建、删除）、`/brands/[id]` 详情与编辑（部分更新 PATCH、复用 `MediaPicker` 选 Logo）；
3. 媒体库页面：`/media`（网格缩略图、拖拽/选择上传、复制公开 URL、删除二次确认、加载更多）；
4. 可复用媒体选择器组件：`admin/components/MediaPicker.tsx`；
5. 顶部导航 `AdminHeader` 新增「品牌」`/brands`、「媒体」`/media` 入口。

## 2. 页面与组件

| 文件 | 类型 | 职责 |
|---|---|---|
| `admin/lib/pagination.ts` | 纯函数 | `withQuery`（跳过空参数构造查询串）、`mergeUniquePage`（游标拼接按 key 去重）、`normalizeNextCursor`（空串/null 归一化为 null） |
| `admin/lib/brands.ts` | 纯函数 + API | 品牌类型、表单草稿转换、`validateBrandDraft`、`buildBrandCreatePayload`、`buildBrandPatch`、`mergeBrands`、`brandErrorMessage`、`listBrands`/`getBrand`/`createBrand`/`updateBrand`/`deleteBrand` |
| `admin/lib/media.ts` | 纯函数 + API | 媒体类型、类型白名单/大小上限前置校验 `validateMediaFile`（上限 `MEDIA_MAX_BYTES` 由构建期环境变量 `NEXT_PUBLIC_MEDIA_MAX_BYTES` 配置、默认 10 MiB；`parseMediaMaxBytes` 解析并回退默认）、`formatBytes`、错误映射 `mapUploadError`/`mediaErrorMessage`、`mergeMediaAssets`、`listMediaAssets`/`getMediaAsset`/`deleteMediaAsset` 与直接 `fetch` 的 `uploadMediaAsset`、401 处理 `redirectToLogin` |
| `admin/components/MediaPicker.tsx` | `'use client'` 组件 | 弹窗选择器：列出媒体资产、上传新文件、点击缩略图选中并回调 `onSelect`、加载更多、ESC/遮罩关闭 |
| `admin/app/brands/page.tsx` | 页面（客户端） | 品牌列表、状态筛选、游标加载更多、新建品牌表单（含媒体库选 Logo）、删除二次确认、空态/错误态 |
| `admin/app/brands/[id]/page.tsx` | 页面（客户端） | 品牌详情（id/handle/status/created_at/updated_at）+ 编辑表单（PATCH 仅提交变更字段）、媒体库选 Logo、删除 |
| `admin/app/media/page.tsx` | 页面（客户端） | 媒体库网格、拖拽/文件选择上传、复制公开 URL、删除二次确认、加载更多、空态/错误态 |
| `admin/components/AdminHeader.tsx` | 共享导航 | 增加「品牌」「媒体」链接（在 W16 已改文件上做最小增量） |
| `admin/app/globals.css` | 共享样式 | 追加品牌/媒体/弹窗所需少量类（`.badge-muted`、`.thumb`、`.logo-preview`、`.media-*`、`.dropzone`、`.modal*`、`.pick-*`） |

## 3. 品牌界面（`/brands`、`/brands/[id]`）

### 3.1 列表页 `/brands`

- 数据加载：`listBrands({ status, limit: 20, cursor })` → `GET /api/admin/v1/brands?status=&limit=&cursor=`。
- 表格列：Logo 缩略图（无 Logo 显示 `—`）、名称（链接到 `/brands/{id}`）、Handle（`code`）、状态徽标（`active` → 「公开」青色徽标；`hidden` → 「隐藏」灰色 `.badge-muted`）、更新时间、操作（编辑链接 / 删除按钮）。
- 状态筛选：下拉「全部状态 / 公开（active）/ 隐藏（hidden）」；切换后清空当前列表并从第一页重新加载。
- 游标分页：`next_cursor` 非空时显示「加载更多」按钮；点击后带 `cursor` 请求下一页并用 `mergeBrands` 按 `id` 去重拼接；空字符串/null 视为无下一页。
- 新建品牌表单（可折叠）：
  - 字段：`handle`（必填，`pattern="[a-z0-9]+(-[a-z0-9]+)*"`，maxLength 120）、`name`（必填，maxLength 120）、`status`（active/hidden）、`description`（textarea，maxLength 2000）、`logo_url`（maxLength 500，可手填或点「从媒体库选择」）、`seo_title`（maxLength 200）、`seo_description`（maxLength 500）。
  - 提交前本地 `validateBrandDraft` 校验（handle 规则/长度、name 必填/长度、description/seo 长度、`logo_url` 须以 `http(s)://` 或 `/` 开头），不通过时在表单内显示中文提示且不发请求。
  - 提交调用 `createBrand(buildBrandCreatePayload(draft))`：`POST /api/admin/v1/brands`，携带 `Idempotency-Key`（`api(..., { idem: true })`）与管理员 Bearer；成功 201 后提示、重置表单、收起并回到第一页刷新列表；400/409 等显示后端 `message`（例如 handle 重复）。
  - 表单内 `logo_url` 下方实时展示 Logo 预览（`<img className="logo-preview">`）。
- 删除：点击「删除」弹 `window.confirm` 二次确认（提示删除后不可恢复、仍被商品引用的品牌无法删除）；确认后 `deleteBrand(id)` → `DELETE /api/admin/v1/brands/{id}`（带 `Idempotency-Key`）；204 时从本地列表移除并提示；409 `CONFLICT_STATE` 等业务错误显示后端 `message`（`notice.kind = 'error'`）。

### 3.2 详情/编辑页 `/brands/[id]`

- 加载：`getBrand(id)`；404 显示「品牌不存在或已被删除」；其他错误显示错误信息与重试；401 跳转 `/login`。
- 详情卡片展示后端返回字段：品牌 ID、Handle、创建时间、更新时间（`created_at`/`updated_at`，`formatDateTime` 格式化为 zh-CN 本地时间）、状态徽标。说明：W10 契约中的 `AdminBrand` 没有 `version` 字段（不同于商品），因此页面不显示版本号。
- 编辑表单字段与新建一致；保存时：
  - 先 `validateBrandDraft` 前置校验；
  - `buildBrandPatch(brand, draft)` 只包含相对原始品牌变化了的字段：`handle`/`name` 去空白后比较；`status` 变化才提交；`description`/`logo_url`/`seo_title`/`seo_description` 去空白后与 `brand[field] ?? ''` 比较，变化时提交新值，**清空时提交空字符串**（契约约定 PATCH 空字符串清空存 NULL）；
  - patch 为空时提示「没有需要保存的变更」且不发请求；
  - 有变更时 `updateBrand(id, patch)` → `PATCH /api/admin/v1/brands/{id}`（带 `Idempotency-Key` 与 Bearer）；200 后用返回值重置 `brand` 与草稿并提示「品牌已保存」；409/400/403 显示后端 `message`/中文映射；
  - 「重置」恢复为上次保存的 brand 草稿。
- 「从媒体库选择 Logo」：打开 `MediaPicker`；点击缩略图后 `onSelect(asset)` 将 `asset.url` 回填到 `logo_url`；「清除」可置空 `logo_url`（保存时提交空字符串清空）。
- 「删除品牌」：二次确认后调用 `deleteBrand`；204 跳转回 `/brands`；409 等错误显示后端 `message`。

## 4. 媒体界面（`/media`、`MediaPicker`）

### 4.1 媒体库页 `/media`

- 数据加载：`listMediaAssets({ limit: 24, cursor })` → `GET /api/admin/v1/media/assets?limit=&cursor=`；游标加载更多用 `mergeMediaAssets` 按 `id` 去重拼接。
- 上传区（`.dropzone`）：
  - 支持拖拽文件到区域（`onDragOver`/`onDrop`，拖入时高亮）或点击「选择图片上传」打开文件选择框（`accept="image/jpeg,image/png,image/webp,image/gif"`，`multiple`）；
  - 逐个文件先执行 `validateMediaFile` 客户端前置校验：空文件、非白名单 MIME、超过 `MEDIA_MAX_BYTES`（默认 `10 * 1024 * 1024` = 10 MiB；构建期环境变量 `NEXT_PUBLIC_MEDIA_MAX_BYTES` 可配置，`parseMediaMaxBytes` 仅接受正的十进制整数字节，空/非法/非正数回退默认 10 MiB）在本地拒绝并列出「文件名：中文原因」，不发请求；上传区提示文案按 `formatBytes(MEDIA_MAX_BYTES)` 动态展示上限；
  - 通过校验的文件调用 `uploadMediaAsset(file)`：直接 `fetch(`${API_BASE}/api/admin/v1/media/assets`, { method: 'POST', headers: { Accept, Authorization }, body: FormData })`，FormData 字段名为 `file`，**不手动设置 `Content-Type`**（由浏览器生成 multipart boundary）；
  - 成功 201 的资产并入网格（新资产在前，按 id 去重）；失败文件（400/413/500 等）在结果区逐条显示中文错误（`mapUploadError` 映射 `exceeds maximum size` → 超出大小上限、`unsupported media type`/`invalid image data` → 仅支持有效图片等，未知错误保留后端 message）；
  - 上传中禁用按钮并显示「上传中…」。
- 网格卡片：`<img src={asset.url} alt={asset.filename} loading="lazy">` 使用公开不可变 URL 预览；显示文件名（title 完整名）、`formatBytes(size_bytes)`、`content_type`、`width×height`（有值时，webp 可能无尺寸）、创建时间；操作按钮：
  - 「复制公开 URL」：`navigator.clipboard.writeText(asset.url)`，成功后按钮短暂显示「已复制」并提示「已复制公开 URL：…」；剪贴板不可用或失败时提示「复制失败，请手动复制：<url>」；
  - 「删除」：`window.confirm` 二次确认（提示公开 URL 将立即失效）→ `deleteMediaAsset(id)`（`DELETE .../media/assets/{id}`，带 `Idempotency-Key`）；204 从网格移除并提示；404/403/500 等显示后端消息/中文映射。
- 空态：无资产时显示「媒体库暂无图片。拖拽图片到上方区域或点击「选择图片上传」。」
- 错误态：加载失败显示错误信息与「重试」；401 清除 token 并跳转 `/login`。

### 4.2 `MediaPicker` 组件

```ts
interface MediaPickerProps {
  open: boolean;
  onClose: () => void;
  onSelect: (asset: MediaAsset) => void;
}
```

- `open=false` 时不渲染任何内容（`null`）；
- `open=true` 时每次打开重置状态并加载第一页（limit=24）；网格展示缩略图 + 文件名，点击任意缩略图按钮调用 `onSelect(asset)` 后调用 `onClose()`；
- 顶部提供「上传新图片」（单文件，同样先 `validateMediaFile` 再 `uploadMediaAsset`），上传成功后把新资产并入网格供选择；
- 支持「加载更多」（游标拼接去重）；加载中/空态/错误+重试/上传错误提示同媒体库页；
- 弹窗语义：遮罩 `.modal-backdrop` + `role="dialog" aria-modal="true" aria-label="从媒体库选择图片"`；点击遮罩空白处或按 `Escape` 关闭；右上角「关闭」按钮；
- 复用方：`app/brands/page.tsx`（新建品牌 Logo）、`app/brands/[id]/page.tsx`（编辑品牌 Logo）。

## 5. 鉴权、错误态与映射

- 所有管理端请求通过 `admin/lib/api.ts` 的 `api()` 携带 `Authorization: Bearer <token>`（token 存于 `localStorage['niceshoply.admin_token']`）；`api()` 已处理 204 空响应体（返回 `{ status: 204, data: {} }`，不解析 JSON 报错）。
- 写操作（创建/更新/删除品牌、删除媒体）通过 `idem: true` 生成并发送 `Idempotency-Key`；上传媒体为 multipart，不发送 `Idempotency-Key`（契约未声明）。
- 401：`api()`/上传函数清除本地 token；页面与 `MediaPicker` 收到 401 后执行 `window.location.href = '/login'`。
- 403：品牌显示「当前账号没有品牌管理权限（需要 catalog:brand.write）」；媒体显示「当前账号没有媒体库权限（需要 media:write）」。
- 409/业务错误：优先透传后端 `message`（如 `CONFLICT_DUPLICATE`、`CONFLICT_STATE`），不做吞错。
- 网络异常（fetch reject）：`api()` 会抛出异常由页面渲染过程捕获为错误态（上传函数捕获并返回「无法连接 API」）。

## 6. 限制与已知取舍

1. 删除二次确认使用原生 `window.confirm`，未做自定义确认弹窗（与现有 admin 页面风格一致）。
2. 品牌列表新建/详情编辑没有内联行编辑；列表「编辑」与名称链接跳转详情页。
3. `AdminBrand` 契约无 `version` 字段，详情页展示 `id/handle/status/created_at/updated_at`；并发控制依赖后端（契约未要求乐观锁字段）。
4. 上传大小上限 `MEDIA_MAX_BYTES` 默认为 10 MiB（与后端 `MediaMaxBytes` 默认值一致），可通过构建期环境变量 `NEXT_PUBLIC_MEDIA_MAX_BYTES`（字节）配置；`NEXT_PUBLIC_*` 由 Next.js 在构建时内联到客户端包，修改后需重新构建（`admin/Dockerfile` 新增 `ARG NEXT_PUBLIC_MEDIA_MAX_BYTES=10485760`，`deploy/compose.yaml` 以 `${MEDIA_MAX_BYTES:-10485760}` 作为 admin build arg 传入，与 API 的 `MEDIA_MAX_BYTES` 同源）。若仅修改后端 `MEDIA_MAX_BYTES` 而未重新构建 admin，前端前置校验仍按构建时上限（服务端始终校验并返回 400，由 `mapUploadError` 映射提示，提示文案同样基于前端 `MEDIA_MAX_BYTES`）。
5. 图片预览直接使用 `MediaAsset.url`（不可变公开 URL）；当 `MEDIA_BASE_URL` 配置为站内相对路径（默认 `/media`）时，需要部署网关把 `/media` 代理到 API，或配置为绝对 URL（`deploy/compose.yaml` 默认 `${PUBLIC_API_URL}/media`）。
6. 创建/编辑表单的 `description` 等可选文本在创建时为空则省略字段，编辑时清空才发送空字符串；未支持多语言字段。
7. 媒体上传逐文件串行执行，未做并发/进度条；上传失败不自动重试。
8. 未做拖拽排序、图片裁剪/压缩/转码（后端也未提供）。
9. 未改动 `admin/lib/api.ts`（已能处理空体）；未引入新的 npm 依赖。

## 7. 测试与验证

- 单测（真实执行，非伪造）：
  - 工具：因 admin 原先没有测试 runner，且在沙箱外安装 `vitest` 的权限申请被用户拒绝，采用 Node 20 内置 `node:test` + 现有 `typescript` devDependency 编译（`admin/tsconfig.test.json` → `.test-dist/`，不新增依赖、不改 lockfile）。`admin/package.json` 新增 `"test": "tsc -p tsconfig.test.json && node --test .test-dist/tests/brands.test.js .test-dist/tests/media.test.js"`。
  - `admin/tests/brands.test.ts`（10 个用例）：游标查询串与 `next_cursor` 规范化、`mergeBrands` 去重、草稿校验、创建 payload、PATCH 仅变更字段与空字符串清空、POST/PATCH/DELETE 请求方法/路径/鉴权/幂等头、204 空响应体、错误映射、401 清 token。
  - `admin/tests/media.test.ts`（14 个用例）：类型白名单/空文件/大小上限前置校验、字节格式化、`parseMediaMaxBytes` 解析 `NEXT_PUBLIC_MEDIA_MAX_BYTES` 与回退默认 10 MiB、`NEXT_PUBLIC_MEDIA_MAX_BYTES` 环境变量在模块加载时生效（含非法值回退）、`mergeMediaAssets` 去重、上传错误映射、multipart FormData 字段 `file` 且不手动设 `Content-Type`、前置校验失败不发请求、401 清 token 并跳 `/login`、400 映射、列表游标与鉴权头、DELETE 204 空体、错误映射、路径参数编码。
  - 命令与结果：`pnpm -C niceshoply/admin test` → 24 tests / 24 pass / 0 fail（exit 0）。
- 构建与类型：
  - 命令：`powershell -NoProfile -ExecutionPolicy Bypass -File .agents/verify-web.ps1 -App admin -Build`（在工作区根目录执行）
  - 结果：`typecheck OK`；`next build` 编译/TypeScript/静态生成 10/10 通过；路由表包含 `/brands`、`/brands/[id]`、`/media`（以及既有 `/`、`/flags`、`/login`、`/orders`、`/orders/[id]`、`/products`、`/products/[id]`、`/settings`）；`build OK`，exit 0。
- 未执行：浏览器端交互 E2E（无 Playwright 环境，沿用 DEBT-M1-006）；`verify-spec.ps1` 需要 docker（按任务约束不运行），UC 卡的 spec 注释与测试名映射由人工/脚本核对，traceability 合并由 lead 统一处理。

## 8. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| admin 包未安装 vitest（沙箱外安装被拒），当前单测用 Node 内置 `node:test` 运行；如统一迁移到 vitest 需在有权限环境执行 `pnpm --filter @niceshoply/admin add -D vitest` 并调整测试 import 与 `test` 脚本 | lead | 合并时确认 |
| `UC-ADMIN-001`/`UC-ADMIN-002` 未写入 `docs/spec/traceability.yaml`（按任务约束不改，由 lead 统一合并） | lead | 合并时确认 |
| 品牌列表暂无后端按名称搜索/按商品引用数展示，前端仅按 status 过滤 | lead | 后续迭代 |
