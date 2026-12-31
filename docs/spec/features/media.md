# 功能规格：媒体库与图片上传（media 模块）

- 需求 ID：`REQ-NICESHOPLY-017`
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：In Progress（实现完成、验证通过，待 lead 审查与 traceability 集成后置 Verified）
- 版本：v0.1
- 负责人/评审人：W10（实现）/ lead（评审）
- 关联契约：`niceshoply-admin-v1`（`/api/admin/v1/media/assets*`，multipart 上传）；公开文件路由 `GET /media/t/{tenant_id}/media/{asset_id}.{ext}` 不在 OpenAPI JSON API 内（见 RFC-2027-003）
- 关联 ADR/RFC/TASK：RFC-2027-003、ADR-012（多租户）、DEBT-M1-009、任务卡 W10

## 1. 背景与目标

- 用户/业务问题：系统缺少图片上传与媒体库管理能力，品牌 Logo/商品图片等只能引用外部 URL；DEBT-M1-009 要求补齐媒体库上传。
- 本功能目标：
  1. 新建 `api/internal/media/{domain,app,http}` 模块与 `media` schema（`media.assets` 表，迁移 `20270101000016_media_init.sql`）。
  2. 管理端上传 `POST /api/admin/v1/media/assets`（multipart/form-data 字段 `file`）：按魔数白名单识别图片（jpeg/png/webp/gif），拒绝 SVG/HTML/文本；大小上限 `MediaMaxBytes`；计算 SHA-256；jpeg/png/gif 解析尺寸（webp 存 NULL）；租户前缀路径原子落盘。
  3. 管理端列表/详情/删除（权限 `media:write`，租户隔离，删除为硬删除：删行 + 移除文件）。
  4. 公开不可变文件读取 `GET /media/t/{tenant_id}/media/{asset_id}.{ext}`：校验路径参数与 DB 记录后返回文件及 `Content-Type`/`Content-Length`/`ETag`/`Cache-Control: public, max-age=31536000, immutable`。
- 成功度量（可观察）：`verify-api.ps1 -Database niceshoply_w10 -Integration` 输出 `verify-api OK`；`verify-arch.ps1` 通过；`gofmt -l .` 输出为空；UC-MEDIA-001~003 映射测试全部通过。

## 2. 非目标

- 不接 S3/对象存储（文件只落 `MediaRoot` 本地磁盘；后续可替换为对象存储适配器）。
- 不做图片变体/裁剪/压缩/转码、EXIF 清洗、病毒扫描、CDN 签名。
- 不做租户内 SHA-256 去重（允许重复上传相同内容，各自独立 id/URL/生命周期）。
- 不做 SVG/视频/文档上传（白名单仅四种位图图片）。
- 不修改 `api/internal/platform/config/config.go`、`api/go.mod`、`api/go.sum`（无新依赖，不引入 `golang.org/x/image`）；WebP 仅做类型识别与存储，尺寸为 NULL。
- 不提供公开的媒体列表 API（公开访问仅通过不可变 URL）。
- 不写 `deploy/compose.yaml` 与 `.env.example`（`MEDIA_*` 环境变量说明见 RFC 与报告，由 lead 统一接线）。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 游客/前台页面 | 通过不可变 URL `GET /media/...` 获取已上传图片（无鉴权，供 `<img>` 使用） | 列举/查询/删除资产；访问未上传或已删除文件；穿越路径 |
| 管理员（拥有 `media:write`，super_admin 默认拥有） | 上传、列表、详情、删除当前租户媒体资产 | 跨租户读写删；上传非白名单内容或超限文件 |
| 管理员（无 `media:write`） | 其他已授权管理端点 | 访问 `/api/admin/v1/media/assets*`（403 AUTH_FORBIDDEN） |
| 未认证调用方 | 公开 URL 读取 | 管理端媒体端点（401 AUTH_UNAUTHENTICATED） |

权限点/scope：新增 `media:write`（用于全部管理端媒体端点）。

## 4. 用户流程与交互

1. 前置条件：管理员已登录并拥有 `media:write`；服务配置 `MediaRoot`（默认 `./data/media`）、`MediaBaseURL`（默认 `/media`）、`MediaMaxBytes`（默认 10 MiB）。
2. 主流程：
   - 上传：`POST /api/admin/v1/media/assets`，`multipart/form-data`，字段名 `file` → 201 `MediaAsset`（`id`、`filename`、`content_type`、`size_bytes`、`sha256`、`width`、`height`、`url`、`created_at`）。
   - 列表：`GET /api/admin/v1/media/assets?limit=&cursor=`（`created_at DESC, id DESC` 游标分页，默认 20，最大 100）。
   - 详情：`GET /api/admin/v1/media/assets/{assetId}`；删除：`DELETE /api/admin/v1/media/assets/{assetId}` → 204。
   - 公开访问：`GET {url}`（即 `{MediaBaseURL}/t/{tenant_id}/media/{asset_id}.{ext}`），返回文件字节与缓存头。
3. 分支/异常流程：
   - 非 multipart / 缺少 `file` 字段 / 空文件 → 400 `VALIDATION_REQUIRED_FIELD` 或 `VALIDATION_FAILED`。
   - 内容魔数不在白名单（SVG/HTML/文本等伪装图片）→ 400 `VALIDATION_FAILED`（不信任客户端 `Content-Type` 与文件名）。
   - 超过 `MediaMaxBytes` → 400 `VALIDATION_FAILED`（message 含 `exceeds maximum size`）；流式读取用 `http.MaxBytesReader` + `io.LimitReader(max+1)` 防无限读。
   - 公开路径租户前缀不匹配、扩展名不符、文件名非 `{uuid}.{ext}`、含 `..`/编码穿越、已删除 → 404 `NOT_FOUND`。
4. 空态/错误态：列表无资产返回 `items: []`；跨租户访问管理端 404（不泄漏存在性）。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | 内容类型白名单：`image/jpeg`、`image/png`、`image/webp`、`image/gif`，按魔数识别（`http.DetectContentType` + WebP `RIFF....WEBP` 魔数）；其余一律拒绝 | domain.DetectContentType |
| R-002 | 大小限制：`0 < size <= MediaMaxBytes`（默认 10 MiB）；空文件 400 `VALIDATION_REQUIRED_FIELD`，超限 400 `VALIDATION_FAILED` | domain.ValidateSize、http/uploadAsset |
| R-003 | 文件名仅用于展示：去路径分隔符（`/`、`\`）、控制字符、首尾空白与点，runes ≤200，空结果回退 `asset.{ext}`；扩展名由识别出的 content_type 决定，不取用户文件名 | domain.SanitizeFilename |
| R-004 | 存储路径：`storage_key = t/{tenant_id}/media/{asset_id}.{ext}`；`SafeJoin` 拒绝绝对路径、反斜杠、空段/`.`/`..` 段及逃逸 `MediaRoot`；临时文件 + `os.Rename` 原子写入（目录 `0755`、文件 `0644`） | domain.StorageKey/SafeJoin、app.writeFileAtomic |
| R-005 | `sha256` 为内容 SHA-256 小写十六进制，并作为公开访问 `ETag: "<sha256>"` | domain.SHA256Hex |
| R-006 | 尺寸：jpeg/png/gif 用标准库 `image.DecodeConfig` 解码，解码失败按非法图片 400 拒绝；webp 不引入新依赖，`width`/`height` 为 NULL | domain.Dimensions |
| R-007 | 公开访问：仅当 `tenant_id` 与路径参数一致且 `storage_key` 命中 `media.assets` 时读取 `MediaRoot` 内文件；响应头 `Content-Type`、`Content-Length`、`ETag`、`Cache-Control: public, max-age=31536000, immutable`、`X-Content-Type-Options: nosniff`；非法/不存在 404 | http/serveAsset、app.LookupForServe |
| R-008 | 删除为硬删除：事务内删除行（`FOR UPDATE` 锁定校验租户）→ 删除文件（忽略文件不存在）；删除后公开 URL 404 | app.Delete |
| R-009 | 所有管理端查询/写入均带 `tenant_id = context 租户`；跨租户返回 404 | app/service.go |

## 6. 状态机与生命周期

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| （无） | POST 上传成功 | active（不可变） | 文件落盘 + 插入 `media.assets` + 审计 `media.asset.uploaded` |
| active | DELETE | 已删除（硬删） | 删除行 + 移除文件 + 审计 `media.asset.deleted`；公开 URL 与详情 404 |

## 7. 数据模型

- 新增实体：`media.assets`（`tenant_id UUID NOT NULL`、`id UUID`、`filename TEXT`、`content_type TEXT CHECK IN (...)`、`size_bytes BIGINT CHECK > 0`、`sha256 TEXT`、`width INTEGER NULL`、`height INTEGER NULL`、`storage_key TEXT`、`url TEXT`、`status TEXT DEFAULT 'active' CHECK = 'active'`、`uploaded_by UUID NULL`、`created_at`、`updated_at`）；`PRIMARY KEY (tenant_id, id)`；索引 `(tenant_id, created_at DESC, id DESC)`、`(tenant_id, sha256)`（非唯一，未做去重）。
- 数据所有权/模块归属：`media` schema（owner `media`），迁移 `20270101000016_media_init.sql`（`CREATE SCHEMA IF NOT EXISTS media`）。
- 文件布局：`{MediaRoot}/t/{tenant_id}/media/{asset_id}.{ext}`（`ext ∈ {jpg,png,webp,gif}`）；与 `platform/objstore` 本地回退的 `{MediaRoot}/objects` 目录互不干扰。
- 审计：`media.asset.uploaded`、`media.asset.deleted`（resource_type `media_asset`）。
- 扩展数据：不涉及。
- Feature Flag：无。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | `POST /api/admin/v1/media/assets` | admin v1（RFC-2027-003） | multipart/form-data 上传（字段 `file`，201） |
| API | `GET /api/admin/v1/media/assets` | admin v1 | 列表（limit/cursor 游标分页） |
| API | `GET /api/admin/v1/media/assets/{assetId}` | admin v1 | 详情（跨租户 404） |
| API | `DELETE /api/admin/v1/media/assets/{assetId}` | admin v1 | 硬删除（204/404） |
| 公开路由 | `GET /media/t/{tenant_id}/media/{asset_id}.{ext}` | 非 OpenAPI（RFC-2027-003 §4.3） | 无鉴权不可变文件读取；`MediaBaseURL` 可覆盖前缀 |
| Event/Webhook | 无 | — | 本轮不发事件 |

错误码：

- `401 AUTH_UNAUTHENTICATED`：未认证访问管理端媒体端点。
- `403 AUTH_FORBIDDEN`：缺少 `media:write`。
- `400 VALIDATION_FAILED`：非白名单内容类型、超限、畸形 multipart、非法图片数据、非法 cursor。
- `400 VALIDATION_REQUIRED_FIELD`：缺少 `file` 字段或空文件。
- `400 VALIDATION_INVALID_FORMAT`：`assetId` 非 UUID、cursor 非法。
- `404 NOT_FOUND`：资产不存在、跨租户、公开文件不存在或路径非法。
- `500 INTERNAL_ERROR`：磁盘/数据库故障。

## 9. 边界与失败处理

- 幂等/并发：上传每次生成新资产 id（不做内容去重）；`Idempotency-Key` 在 DELETE 契约中声明（沿用既有 admin 约定，未做服务端重放）；删除使用事务 + `FOR UPDATE`；文件先写临时文件再 `os.Rename`，DB 插入失败时尽力删除已落盘文件。
- 超时/重试/补偿：文件与 DB 双写失败时清理文件；无外部服务依赖。
- 降级：`MediaRoot` 不可写返回 500；不阻塞服务启动。
- 安全/越权/输入校验：
  - 不信任客户端 `Content-Type` 与文件名/扩展名；魔数白名单防止 SVG/HTML 存储型 XSS；响应带 `X-Content-Type-Options: nosniff`。
  - 上传请求体用 `http.MaxBytesReader(max+1MiB)` 限制，文件部分用 `io.LimitReader(max+1)`，避免无限读取。
  - 路径防穿越：`storage_key` 由服务端生成（UUID + 白名单扩展名）；`SafeJoin` 做 `filepath.Abs` + `filepath.Rel` 校验；公开路由校验 UUID/文件名正则并查询 DB 命中后才读文件，绝不拼接用户输入路径。
  - 跨租户隔离：管理端 SQL 均带 `tenant_id`；公开 URL 的 tenant 前缀与 `storage_key` 必须同时匹配 DB 记录。
- 依赖系统故障：文件缺失时公开访问 404；数据库故障 500。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态 |
|---|---|---|---|---|---|
| UC-MEDIA-001 | 管理员有 `media:write`；MediaMaxBytes=64KiB | 上传合法 PNG/JPEG/GIF（恶意文件名+伪装类型）、伪装 HTML/SVG/文本、65KiB 超限、空文件、未鉴权/无权限 | 201 元数据正确且文件按租户前缀落盘；非法/超限 400 且无残留；401/403；审计写入 | `niceshoply/api/internal/media/domain/media_test.go#TestDetectContentTypeWhitelist`、`#TestSanitizeFilename`、`#TestValidateSize`、`#TestImageDimensionsDecode`；`niceshoply/api/tests/integration/brand_media_test.go#TestMediaUploadValidationAndStorage` | passing |
| UC-MEDIA-002 | 已上传 PNG 资产并得到公开 URL | 无鉴权 GET URL；错误租户前缀/扩展名/不存在；`..`/`%2e%2e%2f` 等穿越路径 | 200 字节一致 + Content-Type/Content-Length/ETag/Cache-Control 正确；其余 404 且不泄漏 MediaRoot 外文件 | `niceshoply/api/internal/media/domain/media_test.go#TestStorageKeyAndSafeJoinRejectsTraversal`；`niceshoply/api/tests/integration/brand_media_test.go#TestMediaPublicServeSecurity` | passing |
| UC-MEDIA-003 | 租户 A/B 各自有资产 | admin 列表/分页/详情；租户 A 读删租户 B 资产；删除后公开 URL/详情/磁盘文件 | 列表分页推进、详情一致；跨租户 404 且列表不泄漏；删除后 404 且文件移除 | `niceshoply/api/tests/integration/brand_media_test.go#TestMediaAdminLifecycleAndTenantIsolation` | passing |

## 11. 测试与证据

- 单元测试：`api/internal/media/domain/media_test.go`（类型白名单、文件名清洗、存储 key/SafeJoin 穿越拒绝、大小校验、尺寸解码）。
- 集成测试：`api/tests/integration/brand_media_test.go`（上传/落盘/公开读取/安全/管理生命周期/跨租户；`harness_test.go` 设置临时 `MediaRoot`、`MediaMaxBytes=64KiB` 并在测试结束清理）。
- 安全：魔数白名单拒绝 SVG/HTML、路径穿越 404、跨租户 404、上传大小限制。
- 命令：`& ".\.agents\verify-api.ps1" -Database niceshoply_w10 -Integration`；`& ".\.agents\verify-arch.ps1"`；`gofmt -l`。

## 12. 指标与告警

- 业务指标：上传资产数量/字节数（审计日志与 `media.assets` 统计）。
- 技术指标：上传 4xx/5xx 比例、公开文件 404 比例、MediaRoot 磁盘占用。
- 审计日志：`media.asset.uploaded` / `media.asset.deleted`。
- 告警条件：MediaRoot 磁盘占用超阈值、上传 5xx 升高。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| 对象存储（S3）接线：当前仅本地磁盘存储，未接 `platform/objstore`/S3；后续如需多实例共享媒体需迁移存储后端 | lead | v0.2 |
| 图片变体（缩略图/裁剪/格式转换）与 webp 尺寸解析（需引入 `golang.org/x/image/webp`）未实现 | lead | 后续迭代 |
| 未做租户内 sha256 去重（当前重复上传产生独立资产） | lead | 如需 CDN 去重再评估 |
| `media:write` 是否加入 identity 内建角色；本轮禁止修改 identity 模块（super_admin 通过 `*`） | lead | 合并时确认 |
| `deploy` 的 `MEDIA_ROOT`/`MEDIA_BASE_URL`/`MEDIA_MAX_BYTES` 环境变量与卷挂载需 lead 在 compose/env 接线 | lead | 合并时确认 |
