# 功能规格：媒体库与图片上传（media 模块）

- 需求 ID：`REQ-NICESHOPLY-017`
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：In Progress（实现完成、验证通过，待 lead 审查与 traceability 集成后置 Verified）
- 版本：v0.2（W42：媒体库接入 `platform/objstore` 对象存储适配器，S3 半配置校验）
- 负责人/评审人：W10（初版）/ W42（对象存储适配）/ lead（评审）
- 关联契约：`niceshoply-admin-v1`（`/api/admin/v1/media/assets*`，multipart 上传）；公开文件路由 `GET /media/t/{tenant_id}/media/{asset_id}.{ext}` 不在 OpenAPI JSON API 内（见 RFC-2027-003）
- 关联 ADR/RFC/TASK：RFC-2027-003、ADR-012（多租户）、ADR-021 c（S3 对象存储适配器）、DEBT-M1-009、DEBT-M1-003（对象存储部分）、DEBT-M2-014、任务卡 W10 / W42

## 1. 背景与目标

- 用户/业务问题：系统缺少图片上传与媒体库管理能力，品牌 Logo/商品图片等只能引用外部 URL；DEBT-M1-009 要求补齐媒体库上传。
- 本功能目标：
  1. 新建 `api/internal/media/{domain,app,http}` 模块与 `media` schema（`media.assets` 表，迁移 `20270101000016_media_init.sql`）。
  2. 管理端上传 `POST /api/admin/v1/media/assets`（multipart/form-data 字段 `file`）：按魔数白名单识别图片（jpeg/png/webp/gif），拒绝 SVG/HTML/文本；大小上限 `MediaMaxBytes`；计算 SHA-256；jpeg/png/gif 解析尺寸（webp 存 NULL）；租户前缀路径原子落盘。
  3. 管理端列表/详情/删除（权限 `media:write`，租户隔离，删除为硬删除：删行 + 移除文件）。
  4. 公开不可变文件读取 `GET /media/t/{tenant_id}/media/{asset_id}.{ext}`：校验路径参数与 DB 记录后返回文件及 `Content-Type`/`Content-Length`/`ETag`/`Cache-Control: public, max-age=31536000, immutable`。
  5. 对象存储（S3）适配（W42）：S3 实际启用（`S3Endpoint` 与 `S3Bucket` 均非空且 `objstore.New` 成功）时，上传/公开读取/删除经 `platform/objstore.Store` 写入/读取/删除 `t/{tenant_id}/media/{asset_id}.{ext}` 对象；未配置 S3 时保持 `MediaRoot` 本地盘行为完全兼容；S3 半配置在装配层报错（不再静默回退本地）。
- 成功度量（可观察）：`verify-api.ps1 -Database niceshoply_w10 -Integration` 输出 `verify-api OK`；`verify-arch.ps1` 通过；`gofmt -l .` 输出为空；UC-MEDIA-001~005 映射测试全部通过（含 MinIO 集成用例 `TestMediaObjstore*`）。

## 2. 非目标

- 未配置 S3（默认）时文件只落 `MediaRoot` 本地磁盘；配置 S3 后经 `platform/objstore` 写入 S3 兼容对象存储（见 §5.1），但媒体库**不提供**预签名直传/下载、分片上传管理、桶管理、对象版本化或跨区域复制（媒体上传/读取仍由服务端中转）。
- 不做图片变体/裁剪/压缩/转码、EXIF 清洗、病毒扫描、CDN 签名。
- 不做租户内 SHA-256 去重（允许重复上传相同内容，各自独立 id/URL/生命周期）。
- 不做 SVG/视频/文档上传（白名单仅四种位图图片）。
- 不新增第三方依赖（不修改 `api/go.mod`/`api/go.sum`，不引入 `golang.org/x/image`）；WebP 仅做类型识别与存储，尺寸为 NULL。W42 复用已有 `github.com/minio/minio-go/v7`（经 `platform/objstore`）。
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
| R-007 | 公开访问（本地盘模式）：仅当 `tenant_id` 与路径参数一致且 `storage_key` 命中 `media.assets` 时读取 `MediaRoot` 内文件；响应头 `Content-Type`、`Content-Length`、`ETag`、`Cache-Control: public, max-age=31536000, immutable`、`X-Content-Type-Options: nosniff`；非法/不存在 404（S3 对象存储模式见 R-012） | http/serveAsset、app.LookupForServe |
| R-008 | 删除为硬删除：事务内删除行（`FOR UPDATE` 锁定校验租户）→ 删除文件（忽略文件不存在）；删除后公开 URL 404 | app.Delete |
| R-009 | 所有管理端查询/写入均带 `tenant_id = context 租户`；跨租户返回 404 | app/service.go |
| R-010 | 对象存储装配：`server.New` 仅当 `S3Endpoint` 与 `S3Bucket` 均非空且 `objstore.New(cfg)` 成功（返回 `*objstore.S3Store`）时设置 `mediaapp.Service.Objects = store`；未配置 S3 时 `Objects` 保持 `nil`，媒体库沿用 `MediaRoot` 本地盘（不写入 `MediaRoot/objects`）。`objstore.New` 失败时仍仅 Warn 并回退本地 | server.New、media/app.New |
| R-011 | 对象存储模式上传：对象 key 仍为 `t/{tenant_id}/media/{asset_id}.{ext}`（`domain.StorageKey`，满足 objstore `ValidateKey` 与租户前缀强制），`Objects.Put(ctx, key, bytes.NewReader(data), len(data), content_type)`（ctx 携带租户）成功后写 DB 事务（`media.assets` + 审计 `media.asset.uploaded`）；事务失败尽力 `Objects.Delete`（独立 10s 超时上下文 + 租户）清理对象；对象存储错误映射为 503 `UPSTREAM_UNAVAILABLE`（固定消息，不透出端点/凭据） | app.Upload、app.putObject、app.cleanupStoredObject |
| R-012 | 对象存储模式公开读取：`serveAsset` 以 `tenant.WithTenant(r.Context(), tenantID)` 调用 `Objects.Get` 读取对象（读取后 `Close`），响应头 `Content-Type`（DB 规范类型）、`Content-Length`（`ObjectInfo.Size`）、`ETag`（`ObjectETag(ObjectInfo.ETag, sha256)`：S3 裸 ETag 规范化为 `"etag"` 强 ETag，弱前缀 `W/` 保留，空 ETag 回退 `"<sha256>"`）、`Cache-Control`、`X-Content-Type-Options: nosniff`；经 `http.ServeContent` 输出，支持 `If-None-Match` 匹配返回 304（不匹配 200）与 Range；对象不存在/非法 key → 404 `NOT_FOUND`，其他存储错误 → 503 `UPSTREAM_UNAVAILABLE` | media/http/serveAsset、app.ReadObject |
| R-013 | 对象存储模式删除：保持原顺序（事务内 `FOR UPDATE` + DELETE 行 + 审计 `media.asset.deleted` 提交成功后），以独立 10s 超时上下文 + 租户调用 `Objects.Delete(ctx, storage_key)`（幂等，忽略 `ErrNotFound`）；失败映射 503 `UPSTREAM_UNAVAILABLE`（此时 DB 行已删除，无法通过重试 DELETE 补偿，对象残留需由桶生命周期策略清理；与本地盘 `os.Remove` 失败语义一致） | app.Delete |
| R-014 | S3 半配置校验：`Config.Validate()` 在 `S3Endpoint` 与 `S3Bucket` 仅设置其一时返回明确错误（`S3_ENDPOINT 与 S3_BUCKET 必须同时配置（两者都为空表示禁用 S3，都非空表示启用）`）；两者都空 = 禁用、都非空 = 启用，不报错。`server.New` 装配前调用 `Validate()`，失败记录 ERROR 日志并 panic 使启动快速失败（不再静默回退本地）；`objstore.New` 保持原兼容语义（仅两非空走 S3，否则本地回退） | config.Config.Validate、server.New |

### 5.1 对象存储（S3）适配（W42）

- **启用条件**：`S3_ENDPOINT`（`cfg.S3Endpoint`）与 `S3_BUCKET`（`cfg.S3Bucket`）均非空（去空白后），且 `objstore.New(cfg)` 成功构造 `*objstore.S3Store`（凭据 `S3_ACCESS_KEY`/`S3_SECRET_KEY`、区域 `S3_REGION` 默认 `us-east-1`、`S3_USE_PATH_STYLE` 默认 true）。`objstore.New` 构造不发起网络请求、不创建桶；桶由部署/运维预先创建。
- **本地回退**：两者都为空 = 禁用 S3 → `media.Objects == nil`，保持既有本地盘 `MediaRoot` 行为（上传 `writeFileAtomic(SafeJoin(Root, key))`、公开读取本地文件、删除 `os.Remove`），行为与 UC-MEDIA-001~003 完全一致。`objstore.New` 失败（如非法 endpoint scheme）时 `server.New` 仅 `logger.Warn`，`ext.Objects`/`media.Objects` 保持 nil，媒体库回退本地盘。
- **S3 半配置校验（DEBT-M2-014）**：`Config.Validate()` 拒绝仅配置 `S3_ENDPOINT` 或仅配置 `S3_BUCKET` 的半配置（明确错误指明两个环境变量）；`server.New` 调用 `Validate()` 并在失败时记录 ERROR 并 panic（启动快速失败），避免"以为启用了 S3 实际静默写本地盘"。`objstore.New` 自身仍保留"仅两者非空才 S3，否则本地回退"的兼容语义（既有单测 `TestNewSelectsAdapterByConfig` 不变）。
- **对象 key 规则**：与本地 `storage_key` 完全一致：`t/{tenant_id}/media/{asset_id}.{ext}`（`domain.StorageKey`，tenant/asset 为小写 UUID，`ext ∈ {jpg,png,webp,gif}`）；位于 objstore 强制租户前缀 `t/{tenant_id}/` 之下，`ObjectInfo.Key` 与 DB `storage_key`、公开 URL 后缀一一对应，DB 的 `storage_key`/`url`/`sha256`/`size_bytes`/`content_type` 字段不变。
- **上传流程**：校验（大小/魔数/尺寸/SHA-256）→ `Objects.Put(ctx, key, bytes.NewReader(data), len(data), content_type)` → DB 事务插入 `media.assets` + 审计 `media.asset.uploaded` → 返回 `Get` 结果。事务失败时用独立 10s 超时 + 租户上下文尽力 `Objects.Delete` 清理已写对象；`Put` 失败返回 503 `UPSTREAM_UNAVAILABLE`（固定消息 `media storage is unavailable`，不泄露 S3 端点/桶名/凭据）。S3 模式下不在 `MediaRoot` 写本地文件。
- **公开读取**：`LookupForServe`（DB 校验租户 + `storage_key`）后以 `tenant.WithTenant(r.Context(), tenantID)` 调 `Objects.Get`，读取对象字节并 `Close`；响应头同本地模式（`Content-Type`、`Content-Length`、`ETag`、`Cache-Control: public, max-age=31536000, immutable`、`X-Content-Type-Options: nosniff`），经 `http.ServeContent` 输出以复用 `If-None-Match` → 304 与 Range 语义。`ETag` 取对象存储 ETag（S3 裸 hex 加双引号；弱 ETag 保留 `W/` 前缀；ETag 缺失回退 `"<sha256>"`）。对象不存在（`ErrNotFound`）或 key 非法 → 404 `NOT_FOUND`；其他存储/读取错误 → 503 `UPSTREAM_UNAVAILABLE`。对象内容按上限 `MediaMaxBytes`（默认 10 MiB）读入内存后输出。
- **删除**：同原流程先事务删行 + 审计，提交后 `Objects.Delete(ctx, storage_key)`（幂等；忽略 `ErrNotFound`）；删除失败返回 503 `UPSTREAM_UNAVAILABLE`（DB 行已删，对象可能残留，由桶生命周期清理）。删除后公开 URL 与详情 404、桶内对象 `Stat` 返回 `ErrNotFound`。
- **错误处理**：对象存储不可用（Put/Get/Delete 失败、读取流失败）统一映射 `503 UPSTREAM_UNAVAILABLE`（`apperr.CodeUpstream`，固定消息，不包裹底层错误）；公开读取不存在 → `404 NOT_FOUND`。公开读取失败不暴露桶名/端点/凭据。
- **未做/限制**：媒体不走预签名直传/下载（仍服务端中转）；不支持 Range 以外的断点续传优化（读入内存后由 `http.ServeContent` 处理 Range）；无 CDN/变体。

## 6. 状态机与生命周期

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| （无） | POST 上传成功 | active（不可变） | 文件落盘 + 插入 `media.assets` + 审计 `media.asset.uploaded` |
| active | DELETE | 已删除（硬删） | 删除行 + 移除文件 + 审计 `media.asset.deleted`；公开 URL 与详情 404 |

## 7. 数据模型

- 新增实体：`media.assets`（`tenant_id UUID NOT NULL`、`id UUID`、`filename TEXT`、`content_type TEXT CHECK IN (...)`、`size_bytes BIGINT CHECK > 0`、`sha256 TEXT`、`width INTEGER NULL`、`height INTEGER NULL`、`storage_key TEXT`、`url TEXT`、`status TEXT DEFAULT 'active' CHECK = 'active'`、`uploaded_by UUID NULL`、`created_at`、`updated_at`）；`PRIMARY KEY (tenant_id, id)`；索引 `(tenant_id, created_at DESC, id DESC)`、`(tenant_id, sha256)`（非唯一，未做去重）。
- 数据所有权/模块归属：`media` schema（owner `media`），迁移 `20270101000016_media_init.sql`（`CREATE SCHEMA IF NOT EXISTS media`）。
- 文件布局：本地盘模式 `{MediaRoot}/t/{tenant_id}/media/{asset_id}.{ext}`（`ext ∈ {jpg,png,webp,gif}`），与 `platform/objstore` 本地回退的 `{MediaRoot}/objects` 目录互不干扰；S3 模式对象 key 同为 `t/{tenant_id}/media/{asset_id}.{ext}`，位于 S3 桶 `S3_BUCKET` 下（不写本地盘）。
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
- `404 NOT_FOUND`：资产不存在、跨租户、公开文件不存在或路径非法、S3 对象不存在。
- `503 UPSTREAM_UNAVAILABLE`：S3 对象存储不可用（上传 Put 失败、公开读取 Get/读取流失败、删除 Delete 失败）；固定消息 `media storage is unavailable`，不透出底层错误细节。
- `500 INTERNAL_ERROR`：本地盘/数据库故障、畸形图片数据。

## 9. 边界与失败处理

- 幂等/并发：上传每次生成新资产 id（不做内容去重）；`Idempotency-Key` 在 DELETE 契约中声明（沿用既有 admin 约定，未做服务端重放）；删除使用事务 + `FOR UPDATE`；本地模式文件先写临时文件再 `os.Rename`，DB 插入失败时尽力删除已落盘文件；S3 模式先 `Objects.Put` 写对象（对象 key 含随机 UUID，天然不覆盖），DB 事务失败时尽力 `Objects.Delete` 清理对象（独立超时上下文）。
- 超时/重试/补偿：本地模式文件与 DB 双写失败时清理文件；S3 模式对象与 DB 双写失败时清理对象；对象删除/清理使用独立 10s 超时上下文（携带租户），不受请求取消影响。DB 行已提交后底层对象删除失败会导致对象残留（无法通过重试 DELETE 补偿），由桶生命周期策略兜底。
- 降级：未配置 S3 保持本地盘；`MediaRoot` 不可写返回 500；S3 构造失败（`objstore.New` 出错）仅 Warn 并回退本地，不阻塞服务启动；但 S3 半配置（仅设 `S3_ENDPOINT` 或仅设 `S3_BUCKET`）在 `server.New` 装配前校验失败并快速失败（panic，DEBT-M2-014）。S3 运行期不可用：上传/删除返回 503 `UPSTREAM_UNAVAILABLE`，公开读取不存在返回 404、其他存储错误返回 503。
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
| UC-MEDIA-004 | S3 启用（MinIO 测试桶）；默认本地盘 harness；管理员 `media:write` | S3 模式上传 PNG → 公开 GET（含 If-None-Match）→ 列表/详情 → 删除；制造 DB 写入失败；默认本地盘上传/读取/删除 | 对象存在且 size/content-type/字节一致、key/url 不变、不写本地盘；公开 GET 200 + ETag/Cache-Control、304/200 条件语义；删除后 DB 与对象消失且 404；DB 失败回滚清理对象；未配置 S3 保持本地盘；错误映射 503 `UPSTREAM_UNAVAILABLE` | `niceshoply/api/tests/integration/media_objstore_test.go#TestMediaObjstoreS3UploadServeAndDelete`、`#TestMediaObjstoreS3UploadDBFailureCleansObject`、`#TestMediaLocalFallbackWithoutS3Config`；`niceshoply/api/internal/media/app/service_test.go#TestPutObjectUsesExpectedKeySizeAndMapsError`、`#TestReadObjectReturnsDataInfoAndMapsErrors`、`#TestCleanupStoredObjectDeletesWithTenantContext`、`#TestObjectETagFormatting` | passing |
| UC-MEDIA-005 | `config.Config` 的 S3Endpoint/S3Bucket 各种组合与环境变量 | 仅 S3_ENDPOINT、仅 S3_BUCKET、空白半配置、都空、都非空调用 `Validate()`；`Load()` 读半配置环境变量后校验；`server.New` 装配半配置 | 半配置返回明确错误（消息含 S3_ENDPOINT 与 S3_BUCKET）；都空/都非空不报错；`server.New` 用半配置启动失败（不静默回退）；`objstore.New` 兼容语义不变 | `niceshoply/api/internal/platform/config/config_test.go#TestConfigValidateS3Config`、`#TestLoadS3HalfConfigFailsValidate`；`niceshoply/api/tests/integration/media_objstore_test.go#TestServerAssemblyRejectsPartialS3Config` | passing |

## 11. 测试与证据

- 单元测试：`api/internal/media/domain/media_test.go`（类型白名单、文件名清洗、存储 key/SafeJoin 穿越拒绝、大小校验、尺寸解码）；`api/internal/media/app/service_test.go`（fake `objstore.Store`：Put 参数/错误映射 503 不泄露底层细节、ReadObject 数据/关闭流/404/503 映射、回滚清理调用、ETag 规范化）；`api/internal/platform/config/config_test.go`（S3 半配置校验）。
- 集成测试：`api/tests/integration/brand_media_test.go`（本地盘模式上传/落盘/公开读取/安全/管理生命周期/跨租户；`harness_test.go` 设置临时 `MediaRoot`、`MediaMaxBytes=64KiB` 并在测试结束清理）；`api/tests/integration/media_objstore_test.go`（S3/MinIO 模式生命周期与删除、ETag/If-None-Match、DB 失败回滚清理对象、未配置 S3 本地盘回归、`server.New` 半配置快速失败；`TEST_S3_ENDPOINT` 为空时 S3 分用例 `t.Skip`，本地回归用例始终运行）。
- 安全：魔数白名单拒绝 SVG/HTML、路径穿越 404、跨租户 404、上传大小限制；S3 模式错误消息固定文案不泄露端点/凭据；对象 key 由服务端生成且受 objstore 租户前缀强制。
- 命令：`& ".\.agents\verify-api.ps1" -Database niceshoply_w10 -Integration`（W42 用 `-Database niceshoply_w40c -Integration -TestRun 'TestMediaObjstore|TestMediaLocalFallback|TestServerAssemblyRejectsPartialS3Config|TestConfigValidateS3Config|TestLoadS3HalfConfigFailsValidate'`）；`& ".\.agents\verify-arch.ps1"`；`gofmt -l`。

## 12. 指标与告警

- 业务指标：上传资产数量/字节数（审计日志与 `media.assets` 统计）。
- 技术指标：上传 4xx/5xx 比例、公开文件 404 比例、MediaRoot 磁盘占用。
- 审计日志：`media.asset.uploaded` / `media.asset.deleted`。
- 告警条件：MediaRoot 磁盘占用超阈值、上传 5xx 升高。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| ~~对象存储（S3）接线：仅本地磁盘存储~~ → **已解决（W42）**：媒体库经 `platform/objstore.Store` 接入 S3 兼容对象存储（S3 启用时写入/读取/删除对象，key 仍为 `t/{tenant_id}/media/{asset_id}.{ext}`），未配置 S3 保持本地盘回退；S3 半配置在 `Config.Validate()`/`server.New` 装配层报错 | W42 / lead | 合并时确认 |
| 媒体库未提供预签名直传/下载（仍服务端中转）；S3 对象删除失败时 DB 行已删除、对象残留依赖桶生命周期清理；对象公开读取按 `MediaMaxBytes` 整对象读入内存（未流式） | lead | 后续按需评估 |
| 图片变体（缩略图/裁剪/格式转换）与 webp 尺寸解析（需引入 `golang.org/x/image/webp`）未实现 | lead | 后续迭代 |
| 未做租户内 sha256 去重（当前重复上传产生独立资产） | lead | 如需 CDN 去重再评估 |
| `media:write` 是否加入 identity 内建角色；本轮禁止修改 identity 模块（super_admin 通过 `*`） | lead | 合并时确认 |
| `deploy` 的 `MEDIA_ROOT`/`MEDIA_BASE_URL`/`MEDIA_MAX_BYTES`/`S3_*` 环境变量与卷挂载需 lead 在 compose/env 接线（`.env.example` 已有 `S3_*` 注释，`S3_ENDPOINT` 与 `S3_BUCKET` 必须同时配置或同时留空） | lead | 合并时确认 |
