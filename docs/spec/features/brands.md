# 功能规格：品牌实体（catalog/brands）

- 需求 ID：`REQ-NICESHOPLY-011`
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：In Progress（实现完成、验证通过，待 lead 审查与 traceability 集成后置 Verified）
- 版本：v0.1
- 负责人/评审人：W10（实现）/ lead（评审）
- 关联契约：`niceshoply-admin-v1`（`/api/admin/v1/brands*`）、`niceshoply-public-v1`（`/api/v1/catalog/brands*`、`Product.brand_id/brand_slug`）
- 关联 ADR/RFC/TASK：RFC-2027-003、ADR-012（多租户 `tenant_id`）、DEBT-M1-009、任务卡 W10

## 1. 背景与目标

- 用户/业务问题：商品仅有自由文本 `brand`，无法统一管理品牌信息（Logo、SEO、可见性），也无法按品牌关联商品；DEBT-M1-009 要求补齐品牌实体。
- 本功能目标：
  1. 新增 `catalog.brands` 表（租户内 `handle` 唯一、`status` 控制公开可见性）与 `catalog.products.brand_id` 可空外键，保留既有 `brand` 文本列兼容旧读写。
  2. 提供管理端品牌 CRUD（`GET/POST /api/admin/v1/brands`、`GET/PATCH/DELETE /api/admin/v1/brands/{brandId}`），权限 `catalog:brand.write`。
  3. 提供公开品牌读取（`GET /api/v1/catalog/brands`、`GET /api/v1/catalog/brands/{handle}`），仅返回 `active` 品牌，游标分页，租户隔离。
  4. 商品创建/更新接受可选 `brand_id`（须属于本租户），关联时同步 `brand` 文本为品牌名；公开商品新增可选 `brand_id`、`brand_slug`，不破坏既有 `brand` 语义。
- 成功度量（可观察）：`verify-api.ps1 -Database niceshoply_w10 -Integration` 输出 `verify-api OK`；`verify-arch.ps1` 通过；`gofmt -l .` 输出为空；UC-BRAND-001~004 映射测试全部通过。

## 2. 非目标

- 不做品牌图片/Logo 上传（`logo_url` 仅存 URL，可指向媒体库 URL 或外部 URL）。
- 不做品牌翻译/多语言表（`name`/`description` 单语言文本）。
- 不做商品列表按 `brand`/`brand_id` 过滤（`listProducts` 查询参数本轮不扩展）。
- 不在 identity 模块新增内建角色权限映射（`catalog:brand.write` 仅 super_admin 默认通过；内建角色授权由 lead 后续统一处理）。
- 不做品牌合并、批量导入导出、事件/Webhook。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 游客 | 读取可见（active）品牌列表/详情；读取公开商品上的 `brand_id`/`brand_slug` | 读取 hidden 品牌；读取其他租户数据 |
| 管理员（拥有 `catalog:brand.write`，super_admin 默认拥有） | 品牌创建/列表（可按 status 过滤）/详情/部分更新/删除；商品设置 `brand_id` | 跨租户读写；删除仍被商品引用的品牌 |
| 管理员（无 `catalog:brand.write`） | 其他已授权管理端点 | 访问 `/api/admin/v1/brands*`（403 AUTH_FORBIDDEN） |
| 未认证调用方 | — | 管理端品牌端点（401 AUTH_UNAUTHENTICATED） |

权限点/scope：新增 `catalog:brand.write`（用于全部管理端品牌端点，沿用既有 catalog 模块「读端点复用写权限」风格）。

## 4. 用户流程与交互

1. 前置条件：管理员已登录并拥有 `catalog:brand.write`。
2. 主流程：
   - 创建：`POST /api/admin/v1/brands` 提交 `BrandInput`（`handle`/`name` 必填，可选 `description`/`logo_url`/`status`/`seo_title`/`seo_description`）→ 201 `AdminBrand`。
   - 列表：`GET /api/admin/v1/brands?status=&limit=&cursor=`（`created_at DESC, id DESC` 游标分页，默认 limit=20，最大 100）。
   - 详情/更新：`GET`/`PATCH /api/admin/v1/brands/{brandId}`；PATCH 为部分更新，仅更新提供字段，可选文本字段传空字符串清空（存 NULL）。
   - 删除：`DELETE /api/admin/v1/brands/{brandId}` → 204；被商品引用时 409 `CONFLICT_STATE`。
   - 公开读取：`GET /api/v1/catalog/brands?limit=&cursor=` 与 `GET /api/v1/catalog/brands/{handle}`，仅 `active`，不存在或 `hidden` 统一 404。
   - 商品关联：创建商品 `brand_id`（uuid）或 PATCH 商品 `brand_id`（uuid 字符串，空字符串解除关联）；关联时商品 `brand` 文本同步为品牌名（`brand_id` 优先于 `brand`）。
3. 分支/异常流程：
   - `handle` 重复（创建或更新）→ 409 `CONFLICT_DUPLICATE`；非法 handle/name/status/logo_url → 400 `VALIDATION_FAILED` / `VALIDATION_REQUIRED_FIELD`；`brand_id` 格式非法 → 400 `VALIDATION_INVALID_FORMAT`；`brand_id` 不存在或属于其他租户 → 400 `VALIDATION_FAILED`。
   - 品牌重命名时同步更新已关联商品的 `brand` 文本（不递增商品 `version`）。
4. 空态/错误态：列表无品牌返回 `items: []`；跨租户访问统一 404（不泄漏存在性）。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | `handle` 规则与商品/分类一致：`^[a-z0-9]+(?:-[a-z0-9]+)*$`，最大 120 字符；租户内唯一（`UNIQUE (tenant_id, handle)`） | domain.ValidHandle、migration 015 |
| R-002 | `name` 去空白后 1~120 字符；`status` 仅 `active`/`hidden`（默认 `active`）；`description` ≤2000、`logo_url` ≤500 且须 `http(s)://` 或 `/` 开头、`seo_title` ≤200、`seo_description` ≤500 | domain.ValidBrandName、app.brand.go |
| R-003 | 公开端仅返回 `status='active'` 品牌；`hidden` 与不存在均返回 404 | app.GetPublicBrand |
| R-004 | 商品设置 `brand_id` 时校验品牌属于当前租户，并将 `brand` 文本同步为品牌名；未设置 `brand_id` 时保持原 `brand` 自由文本行为 | service.go CreateProduct/UpdateProduct |
| R-005 | 公开商品仅当关联品牌存在且 `status='active'` 时输出 `brand_id` 与 `brand_slug`（=品牌 handle）；`brand` 文本始终保留 | convert.go pubProductWithBrand |
| R-006 | 删除品牌前检查商品引用：存在引用返回 409 `CONFLICT_STATE`；无引用才可删除 | app.DeleteBrand |
| R-007 | 列表排序与游标：`ORDER BY created_at DESC, id DESC`，游标 base64(`RFC3339Nano|uuid`)；limit 默认 20、范围 1~100 | app.ListBrands/ListPublicBrands |

## 6. 状态机与生命周期

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| active | PATCH status=hidden | hidden | 公开端列表/详情不再可见；公开商品省略 `brand_id`/`brand_slug` |
| hidden | PATCH status=active | active | 重新公开可见 |
| active/hidden | DELETE | 已删除（硬删） | 仅当无商品引用；有引用返回 409 `CONFLICT_STATE` |

## 7. 数据模型

- 新增实体：`catalog.brands`（`tenant_id UUID NOT NULL`、`id UUID`、`handle TEXT`、`name TEXT`、`description TEXT NULL`、`logo_url TEXT NULL`、`status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','hidden'))`、`seo_title TEXT NULL`、`seo_description TEXT NULL`、`created_at`、`updated_at`）；`PRIMARY KEY (tenant_id, id)`、`UNIQUE (tenant_id, handle)`；索引 `(tenant_id, created_at DESC, id DESC)`、`(tenant_id, status, created_at DESC, id DESC)`。
- 修改实体：`catalog.products` 新增 `brand_id UUID NULL`，外键 `(tenant_id, brand_id) REFERENCES catalog.brands (tenant_id, id)`，索引 `(tenant_id, brand_id)`；保留 `brand TEXT` 列。
- 数据所有权/模块归属：`catalog` schema（owner `catalog`），迁移 `20270101000015_catalog_brand.sql`。
- 迁移/兼容要求：向后兼容新增（不改既有列语义，无业务 DML）；旧商品 `brand_id` 为 NULL，行为不变。
- 审计：创建/更新/删除分别写入 `platform.audit_logs`（action `catalog.brand.created`/`catalog.brand.updated`/`catalog.brand.deleted`，resource_type `brand`）。
- 扩展数据：不涉及（非 Extension Data API）。
- Feature Flag：无。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | `GET /api/admin/v1/brands` | admin v1（RFC-2027-003） | 管理端品牌列表（status/limit/cursor） |
| API | `POST /api/admin/v1/brands` | admin v1 | 创建品牌（201） |
| API | `GET /api/admin/v1/brands/{brandId}` | admin v1 | 管理端品牌详情 |
| API | `PATCH /api/admin/v1/brands/{brandId}` | admin v1 | 部分更新品牌 |
| API | `DELETE /api/admin/v1/brands/{brandId}` | admin v1 | 删除品牌（204/409） |
| API | `GET /api/v1/catalog/brands` | public v1 | 公开可见品牌列表（游标分页） |
| API | `GET /api/v1/catalog/brands/{handle}` | public v1 | 公开品牌详情（404 统一） |
| API | 商品 `brand_id` / 公开商品 `brand_id`、`brand_slug` | admin/public v1 | 向后兼容可选字段 |
| Event/Webhook | 无 | — | 本轮不发事件 |

错误码：

- `401 AUTH_UNAUTHENTICATED`：未认证访问管理端品牌端点。
- `403 AUTH_FORBIDDEN`：缺少 `catalog:brand.write`。
- `400 VALIDATION_FAILED` / `400 VALIDATION_REQUIRED_FIELD` / `400 VALIDATION_INVALID_FORMAT`：字段非法、缺少必填、`brand_id`/cursor 格式非法。
- `404 NOT_FOUND`：品牌不存在、跨租户或公开端不可见。
- `409 CONFLICT_DUPLICATE`：handle 重复；`409 CONFLICT_STATE`：品牌仍被商品引用。

## 9. 边界与失败处理

- 幂等/并发：契约声明 `Idempotency-Key`（与既有 catalog 管理端点写法一致）；handle 唯一由数据库唯一约束保证，并发重复创建映射为 409 `CONFLICT_DUPLICATE`；商品更新沿用既有 `version` 乐观锁。
- 超时/重试/补偿：无外部依赖；事务内写库+审计。
- 降级：不涉及。
- 安全/越权/输入校验：所有查询/写入均带 `tenant_id = context 租户` 条件；跨租户一律 404；`logo_url` 限制协议；错误响应不泄漏其他租户存在性。
- 依赖系统故障：数据库错误透传为 500 `INTERNAL_ERROR`。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态 |
|---|---|---|---|---|---|
| UC-BRAND-001 | 管理员有 `catalog:brand.write`；另一管理员仅有 `catalog:product.write` | 品牌 CRUD/重复 handle/非法输入/部分更新/删除/未鉴权/无权限 | 201/200/204、409 `CONFLICT_DUPLICATE`、400、401、403 | `niceshoply/api/internal/catalog/domain/brand_test.go#TestBrandHandleNameStatusValidation`、`#TestBrandHandleConflictMapping`；`niceshoply/api/tests/integration/brand_media_test.go#TestBrandCRUDValidationAndPermissions` | passing |
| UC-BRAND-002 | 租户 A 有 active/hidden 品牌；租户 B 有同 handle 独立品牌 | 公开列表/分页/详情/隐藏/不存在；租户 B 跨租户读改删 | 仅 active 可见、分页推进、隐藏/不存在/跨租户 404、租户 B 只读自己的品牌 | `niceshoply/api/tests/integration/brand_media_test.go#TestBrandPublicReadAndTenantIsolation` | passing |
| UC-BRAND-003 | 品牌 Acme One/Beta Two 与旧商品 | 创建/更新/解除 `brand_id`，非法/未知/跨租户 `brand_id`，品牌隐藏/改名，旧商品读取 | 同步 `brand` 文本、公开 `brand_id`/`brand_slug`、非法 400、旧行为兼容 | `niceshoply/api/tests/integration/brand_media_test.go#TestProductBrandAssociationCompatibility` | passing |
| UC-BRAND-004 | 品牌被商品引用 | 删除品牌；解除引用后删除 | 409 `CONFLICT_STATE`；解除后 204 且商品保留 | `niceshoply/api/tests/integration/brand_media_test.go#TestBrandDeleteReferencedConflict` | passing |

## 11. 测试与证据

- 单元测试：`api/internal/catalog/domain/brand_test.go`（handle/name/status 校验、409 冲突映射）。
- 集成测试：`api/tests/integration/brand_media_test.go`（品牌 CRUD/权限、公开读取/租户隔离、商品关联/兼容、删除引用保护）。
- 安全：跨租户 404、权限 403、未认证 401、非法输入 400。
- 命令：`& ".\.agents\verify-api.ps1" -Database niceshoply_w10 -Integration`；`& ".\.agents\verify-arch.ps1"`。

## 12. 指标与告警

- 业务指标：品牌创建/删除量（审计日志统计）。
- 技术指标：品牌端点 5xx 与 409 比例。
- 审计日志：`catalog.brand.created` / `catalog.brand.updated` / `catalog.brand.deleted`。
- 告警条件：品牌写接口 5xx 持续升高。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| `catalog:brand.write` 是否需要加入 identity 内建角色（`catalog_manager` 等）权限集；本轮因禁止修改 identity 模块未处理（super_admin 通过 `*`） | lead | 合并时确认 |
| 商品列表按品牌过滤（`listProducts?brand=` / `brand_id=`）未实现（任务卡标注为可选加分项） | lead | 后续迭代 |
| `Idempotency-Key` 在品牌写端点仅按既有 catalog 约定声明，未做服务端重放（与商品/分类端点一致） | lead | 统一幂等中间件时处理 |
