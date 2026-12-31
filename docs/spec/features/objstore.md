# 功能规格：对象存储抽象与 S3 兼容适配器（platform/objstore）

- 需求 ID：`REQ-NICESHOPLY-017`、`REQ-NICESHOPLY-060`
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：In Progress（实现完成、验证通过，待 lead 审查与 traceability 集成后置 Verified）
- 版本：v0.1
- 负责人/评审人：W9（实现）/ lead（评审）
- 关联契约：`niceshoply-extension-api-v1`（`PresignUploadRequest` / `PresignUploadResponse` / `PresignDownloadRequest` / `PresignDownloadResponse` 语义对齐；本轮不改契约）
- 关联 ADR/RFC/TASK：ADR-021（c 项：S3 对象存储适配器）、ADR-012（多租户 `tenant_id`）、ADR-013（扩展三层模型与对象前缀）、DEBT-M1-003（对象存储部分）、任务卡 W9

## 1. 背景与目标

- 用户/业务问题：M1 基础设施基线缺对象存储能力，扩展包/媒体等需要统一的对象读写与预签名上传/下载抽象；DEBT-M1-003 记录对象存储尚未落地，S3 兼容后端与本地开发回退均缺失。
- 本功能目标：
  1. 新建平台包 `api/internal/platform/objstore`，提供租户作用域的对象存储抽象 `Store`（`Put`/`Get`/`Stat`/`Delete`/`List`/`PresignPut`/`PresignGet`）、`ObjectInfo`、`PresignedRequest` 与哨兵错误。
  2. 强制 key 约定：租户前缀 `t/{tenant_id}/`、扩展前缀 `t/{tenant_id}/extensions/{plugin_id}/`，`ValidateKey` 拒绝路径穿越/绝对路径/反斜杠/控制字符/百分号编码/重复斜杠/超长 key；所有租户作用域调用从 context 推导租户，跨租户 key 一律 `ErrInvalidKey`。
  3. 实现 S3 兼容适配器 `S3Store`（`github.com/minio/minio-go/v7`，静态 V4 凭据、可配置 region 与 path-style），支持 `Put`/`Get`/`Stat`/`Delete`/`List` 与预签名 PUT/GET；错误映射 `ErrNotFound`，传递 context 取消/超时。
  4. 实现本地磁盘回退 `LocalStore`（S3 未配置时由 `New(cfg)` 自动选择），写入临时文件 + rename 原子落盘、侧路元数据、`filepath.Rel` + 逐段 `Lstat` 防路径穿越与符号链接逃逸、并发安全。
  5. 在本轮不接业务调用方的前提下，以单元测试 + MinIO 集成测试验证全部语义，并沉淀功能规格与 UC 卡。
- 成功度量（可观察）：`verify-api.ps1 -Database niceshoply_w9 -Integration` 输出 `verify-api OK`；`verify-arch.ps1` 通过；`gofmt -l .` 输出为空；`go test ./internal/platform/objstore/...` 与 `go test -tags=integration -run TestObjstore ./tests/integration/...` 全部通过。

## 2. 非目标

- 不接业务调用方：不修改 `server.go` / `server.Server` 字段，不接扩展对象接口（presign、扩展包上传）与媒体模块；下一波由 extension objects presign / media 接线。
- 不修改 `api/internal/platform/config/config.go`（`S3*`/`MediaRoot`/`MediaBaseURL`/`MediaMaxBytes` 字段已预置）、`api/go.mod`、`api/go.sum`。
- 不改 `deploy/compose.yaml`、`.env.example`（`S3_*` 由 lead 统一接线）。
- 不做分片上传管理、桶创建/删除/策略管理 API、生命周期策略、对象版本化、跨区域复制、CDN 签名。
- 不实现对象 key 的不可覆盖/版本化语义（“不可覆盖已发布扩展包”由调用方以版本化 key 或条件写入保证；本轮仅在规格与注释中说明）。
- 本地适配器不实现 HMAC 签名 URL（`PresignPut`/`PresignGet` 返回 `ErrPresignUnsupported`）。
- 不做业务级类型/大小白名单（如扩展包 10 MiB、媒体 `MediaMaxBytes`）：由调用方校验；本包提供 `size` 语义与 `Content-Type` 规范化/控制字符校验。
- 不新增数据库表/迁移、权限点、Feature Flag、事件、Webhook。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 平台调用方（后续接线的 extension objects / media 服务） | 通过 `objstore.Store` 读写当前租户前缀下的对象、生成预签名 URL | 不能读写其他租户前缀；不能绕过 key 校验；不能把 `t/{tenant}/` 之外的对象写入存储 |
| 扩展（经调用方间接使用） | 通过 ExtensionKey 在 `t/{tenant_id}/extensions/{plugin_id}/` 前缀下读写自身对象 | 不能访问其他插件或其他租户前缀（`ExtensionKey` 仅允许合法 pluginID；租户场景由调用方强制） |
| 开发者/运维 | 通过 `S3Endpoint`/`S3Bucket` 等配置切换 S3 或本地磁盘回退；用 MinIO 进行集成验证 | 不能通过本包创建/管理桶、不能读取凭据（本包不输出凭据日志） |
| 游客/会员/管理员 | 不直接使用本包（无 HTTP 入口） | — |

权限点/scope：无新增权限点（平台内部包，无 HTTP/API 入口；租户隔离由 `context` 租户 + 前缀校验强制）。

## 4. 用户流程与交互

本功能为平台内部库，无用户界面；典型调用流程（供后续 HTTP 层接线）：

1. 前置条件：进程启动时以 `config.Config` 调用 `objstore.New(cfg)` 获得 `Store`；请求上下文通过 `tenant.WithTenant(ctx, tenantID)` 携带当前租户（缺省按平台约定回退 `tenant.DefaultTenantID`）。
2. 直接读写流程：
   - 调用方用 `ExtensionKey(tenantID, pluginID, name)` 生成 key（或以 `TenantPrefix(tenantID)` 为前缀自行拼装并经 `ValidateKey`）；
   - `Put(ctx, key, r, size, contentType)` → 返回 `ObjectInfo`（含 size/content-type/ETag/LastModified）；
   - `Stat(ctx, key)` / `Get(ctx, key)` 读取元数据或内容流；`List(ctx, prefix)` 列出前缀下对象；`Delete(ctx, key)` 删除。
3. 预签名上传/下载流程（对齐扩展契约 `PresignUploadResponse` / `PresignDownloadResponse` 语义）：
   - 调用方调用 `PresignPut(ctx, key, contentType, ttl)` → 得到 `{method:"PUT", url, headers:{"Content-Type": ...}, expires_in, expires_at}`，把 URL/headers/expires_at 返回给客户端；
   - 客户端用 HTTP `PUT` 按 `headers` 上传到 `url`（Content-Type 已纳入签名，必须原样发送）；
   - 调用方调用 `PresignGet(ctx, key, ttl)` → 得到下载 URL（调用方自行计算 `expires_at = now + ttl` 返回给客户端）；客户端 HTTP `GET` 下载，过期或不存在由对象存储返回 403/404。
4. 分支/异常流程：
   - key 非法（空/绝对路径/`..`/反斜杠/控制字符/`%2e%2e`/重复斜杠/超长/跨租户）→ 返回包裹 `ErrInvalidKey` 的错误，不触达后端；
   - 对象不存在 → `Stat`/`Get` 返回包裹 `ErrNotFound` 的错误；
   - 本地适配器调用预签名 → `ErrPresignUnsupported`；
   - TTL 不在 `[1s, 7d]` → `ErrInvalidTTL`；畸形 Content-Type → `ErrInvalidArgument`。
5. 空态/错误态：`List` 无命中返回空切片（非 nil 语义由实现保证为长度 0）；错误由调用方按 `errors.Is` 映射为 HTTP 状态/`apperr` 错误码（本包不依赖 `apperr`）。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | 对象 key 一律以 `t/{tenant_id}/` 开头（`TenantPrefix`）；`Store` 的所有租户作用域方法要求 key 属于当前 context 租户前缀，否则 `ErrInvalidKey` | ADR-012、数据与存储架构 §6、UC-OBJ-004 |
| R-002 | 扩展对象 key 前缀为 `t/{tenant_id}/extensions/{plugin_id}/`（`ExtensionPrefix`）；`ExtensionKey` 校验 tenantID 为 UUID（规范化为小写）、pluginID 为小写反向域名标识（`[a-z0-9][a-z0-9._-]{0,127}` 且不含 `..`）、name 经 `ValidateKey` 校验，并保证结果以该前缀开头 | ADR-013、插件与主题生态规划 §3.6、UC-OBJ-001 |
| R-003 | `ValidateKey` 规则：非空、≤1024 字节（`MaxKeyLength`）、非绝对路径（不以 `/` 开头）、不以 `/` 结尾、只允许 `[A-Za-z0-9._/-]`、拒绝反斜杠/百分号（含 `%2e%2e` 等 URL 编码绕过）/控制字符/非 ASCII/空格，禁止空段（`//`）与 `.`/`..` 路径段 | 任务卡 W9、UC-OBJ-001 |
| R-004 | 租户来源唯一：从 `context` 经 `tenant.FromContext` 读取并由 `ids.Normalize` 规范化为小写 UUID；非法租户返回 `ErrInvalidKey`；无租户上下文按平台约定回退 `DefaultTenantID`；接口不接受独立 tenantID 参数，无法用参数绕过前缀校验 | ADR-012、UC-OBJ-004 |
| R-005 | 适配器选择：`cfg.S3Endpoint` 与 `cfg.S3Bucket` 均非空 → `*S3Store`；否则 → `*LocalStore`，根目录 `filepath.Join(cfg.MediaRoot, "objects")`（`MediaRoot` 为空默认 `./data/media`）；构造不发起网络请求、不创建目录 | 任务卡 W9、UC-OBJ-002、UC-OBJ-005 |
| R-006 | `Put`：`contentType` 为空回退 `application/octet-stream`，含控制字符或非合法 media type 返回 `ErrInvalidArgument`；`size >= 0` 表示精确字节数（本地适配器不一致返回 `ErrSizeMismatch` 且不落盘），`size < 0` 表示长度未知（S3 以 `-1` 流式/分片，本地不限）；同 key 覆盖写（原子替换），不做版本化 | 任务卡 W9、UC-OBJ-002、UC-OBJ-005 |
| R-007 | `Get`/`Stat`：对象不存在返回 `ErrNotFound`；S3 以 `minio.ToErrorResponse(err)` 的 `Code`（`NoSuchKey`/`NoSuchBucket`/`NotFound`）或 HTTP 404 判定；`Get` 返回的对象流由调用方 `Close` | 任务卡 W9、UC-OBJ-002 |
| R-008 | `Delete` 幂等：对象不存在返回 nil（与 S3 DELETE 语义一致） | 任务卡 W9、UC-OBJ-002 |
| R-009 | `List`：只允许 `t/{tenant_id}/` 之下的 prefix（`t/{tenant_id}/` 本身允许）；结果按 key 升序，最多返回 `MaxListObjects = 1000` 条，超出截断（无 next token，调用方需收窄前缀）；S3 的 `ContentType` 依赖列举元数据、可能为空，需要时调用 `Stat` | 任务卡 W9、UC-OBJ-002、UC-OBJ-005 |
| R-010 | 预签名 TTL 必须在 `[1s, 7d]`（`MinPresignTTL`/`MaxPresignTTL`），否则 `ErrInvalidTTL`；`PresignPut` 用 minio `PresignHeader` 将 `Content-Type` 纳入签名，返回 `PresignedRequest{Method:"PUT", URL, Headers:{"Content-Type": ct}, ExpiresIn(秒), ExpiresAt}`；`PresignGet` 返回签名 URL（不校验对象存在）；`ExpiresIn` 取整秒（与 `X-Amz-Expires` 对齐） | 任务卡 W9、扩展契约 Presign*、UC-OBJ-003 |
| R-011 | 本地适配器：写入 `os.CreateTemp` + `fsync` + `os.Rename` 原子落盘；元数据（Content-Type/ETag/SHA256）写入 `<root>/_meta/<key>.json`（租户 key 以 `t/` 开头故不冲突），元数据写失败回滚对象文件；`ETag` 为内容 MD5 十六进制、`SHA256` 为内容 SHA-256 十六进制；`Get`/`Stat` 缺失元数据时按扩展名推断 Content-Type，再回退 `application/octet-stream` | 任务卡 W9、UC-OBJ-005 |
| R-012 | 本地适配器路径安全：key 经 `ValidateKey` + `filepath.Rel` 确认位于 root 内，并逐段 `Lstat` 拒绝符号链接组件与把文件当目录；`List` 跳过非常规文件（含符号链接）；限制：root 由受信任部署配置指定，检查与写入之间仍存在本地 TOCTOU 窗口（假定无恶意本地用户） | 任务卡 W9、UC-OBJ-005 |
| R-013 | 本地适配器不支持预签名：参数（key/TTL/Content-Type）校验通过后返回 `ErrPresignUnsupported` | 任务卡 W9、UC-OBJ-005 |
| R-014 | 错误约定：本包默认返回普通 `error`，哨兵错误 `ErrNotFound`/`ErrInvalidKey`/`ErrInvalidTTL`/`ErrPresignUnsupported`/`ErrInvalidArgument`/`ErrSizeMismatch` 均可通过 `errors.Is` 判定；由调用方映射为 `apperr`/HTTP 状态；context 取消/超时保留 `context.Canceled`/`context.DeadlineExceeded` 语义；错误与日志不包含凭据 | 任务卡 W9、UC-OBJ-001~005 |
| R-015 | 并发安全：`S3Store` 复用 `minio.Client`（并发安全）；`LocalStore` 无可变共享状态，临时文件随机命名；同一 `Store` 可被多 goroutine 并发 `Put` 不同 key | 任务卡 W9、UC-OBJ-005 |

## 6. 状态机与生命周期

不适用持久化状态机。对象生命周期约定：

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| 不存在 | `Put` | 存在 | 写入（本地临时文件 + rename 原子可见；S3 单次/分片 PUT） |
| 存在 | `Put` 同 key | 存在（覆盖） | 适配器层允许覆盖；已发布扩展包不可覆盖由调用方以版本化 key 约束 |
| 存在 | `Delete` | 不存在 | 幂等；删除后再删返回 nil |
| 不存在 | `Delete` | 不存在 | 无副作用 |
| 存在 | `PresignGet` 签发 | — | 纯签发，不改变状态；URL 到期后由存储端拒绝（403） |

## 7. 数据模型

- 新增/修改实体与字段：本功能不涉及数据库表/迁移（无 `tenant_id` 表变更）。Go 侧模型：
  - `ObjectInfo{Key string, Size int64, ContentType string, ETag string, SHA256 string, LastModified time.Time}`（JSON 字段 key/size/content_type/etag/sha256/last_modified）。
  - `PresignedRequest{Method string, URL string, Headers map[string]string, ExpiresIn int, ExpiresAt time.Time}`（字段对齐契约 `PresignUploadResponse`：method/url/headers/expires_in/expires_at）。
  - 本地侧路元数据 JSON（`<root>/_meta/<key>.json`）：`{content_type, etag, sha256}`。
- 数据所有权/模块归属：平台层 `api/internal/platform/objstore`（不归属任何业务 schema；对象数据由外部 S3 桶或本地 `MediaRoot/objects` 目录承载）。
- 迁移/兼容要求：无数据库迁移；`api/go.mod` 已预置 `github.com/minio/minio-go/v7 v7.4.1`（无需改动依赖）。
- 审计/保留/隐私要求：本包不写审计日志、不落 PII；对象内容的访问控制与审计由后续接入的业务层（扩展对象接口/媒体接口）负责；错误信息不包含 S3 凭据。
- 扩展数据是否走 Extension Data API：是——扩展对象存储前缀 `t/{tenant_id}/extensions/{plugin_id}/`，本轮提供底层适配器，Extension Data API 的 HTTP 接线在后续任务完成。
- Feature Flag：无。

## 8. 接口与事件

Go 包 API（`api/internal/platform/objstore`）：

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| Go 接口 | `type Store interface` | v0.1（平台内部） | `Put(ctx, key, r, size, contentType) (ObjectInfo, error)`；`Get(ctx, key) (io.ReadCloser, ObjectInfo, error)`；`Stat(ctx, key) (ObjectInfo, error)`；`Delete(ctx, key) error`；`List(ctx, prefix) ([]ObjectInfo, error)`；`PresignPut(ctx, key, contentType, ttl) (PresignedRequest, error)`；`PresignGet(ctx, key, ttl) (string, error)` |
| Go 工厂 | `New(cfg config.Config) (Store, error)` / `NewS3(cfg config.Config) (*S3Store, error)` / `NewLocal(root string) (*LocalStore, error)` | v0.1 | 按 `S3Endpoint`+`S3Bucket` 选择 S3，否则本地回退；`NewLocal` 空 root 默认 `./data/media/objects` |
| Go 函数 | `TenantPrefix(tenantID) string`；`ExtensionPrefix(tenantID, pluginID) string`；`ExtensionKey(tenantID, pluginID, name) (string, error)`；`ValidateKey(key) error` | v0.1 | key 约定与校验（见 R-001~R-004） |
| Go 常量 | `MaxKeyLength=1024`；`MaxListObjects=1000`；`MinPresignTTL=1s`；`MaxPresignTTL=7d`；`DefaultContentType="application/octet-stream"` | v0.1 | 边界常量 |
| API | —（本轮无 HTTP 入口） | — | 后续由扩展对象接口/媒体接口调用并映射契约 `PresignUploadRequest/Response`、`PresignDownloadRequest/Response` |
| Event | — | — | 无新增/变更事件 |
| Webhook | — | — | 无 |

错误码（Go 哨兵错误，调用方映射）：

| 哨兵错误 | 触发条件 | 建议映射（后续接入方） |
|---|---|---|
| `ErrNotFound` | `Get`/`Stat` 对象不存在；S3 `NoSuchKey`/`NoSuchBucket`/`NotFound`/HTTP 404 | 404 `NOT_FOUND` |
| `ErrInvalidKey` | key/prefix 为空、非法字符/路径段/超长/百分号编码/反斜杠/控制字符、跨租户前缀、租户 ID 非法 | 400 `VALIDATION_FAILED`（跨租户按信息隐藏可映射 404） |
| `ErrInvalidTTL` | 预签名 TTL `<1s` 或 `>7d` | 400 `VALIDATION_FAILED` |
| `ErrInvalidArgument` | 空 reader、畸形/超长 Content-Type、空 bucket、非法/不支持的 S3 endpoint scheme | 400 `VALIDATION_FAILED`（配置类为内部装配错误 500） |
| `ErrSizeMismatch` | 本地适配器 `size >= 0` 且实际读取字节数不一致 | 400 `VALIDATION_FAILED` 或 500（取决于来源） |
| `ErrPresignUnsupported` | 本地适配器调用 `PresignPut`/`PresignGet` | 501/503 或由接入方降级为服务端代理上传 |
| context 取消/超时 | 调用方 ctx 取消或超时 | 保留 `context.Canceled`/`context.DeadlineExceeded`（`errors.Is` 可判定） |

## 9. 边界与失败处理

- 幂等/并发：`Delete` 幂等；`Put` 同 key 覆盖（本地原子替换）；`LocalStore` 与 `S3Store` 均并发安全（多 goroutine 并发 `Put` 不同 key 测试覆盖）；`List` 超过 1000 条按 key 升序截断（无分页 token，调用方收窄前缀或后续扩展）。
- 超时/重试/补偿：不内置重试；调用方通过 `context` 传递超时/取消（本地拷贝每 32 KiB 检查一次 ctx；S3 请求透传 ctx）；本地写入失败自动清理临时文件、不留下半成品对象，元数据写失败回滚对象文件。
- 降级：未配置 S3（`S3Endpoint` 或 `S3Bucket` 为空）自动降级本地磁盘适配器，适合开发/测试/单机部署；本地适配器能力差异：无预签名（`ErrPresignUnsupported`）、无跨节点共享、无 S3 生命周期/版本化、`SHA256` 字段仅本地提供。
- 安全/越权/输入校验：租户前缀强制（R-001/R-004）、`ValidateKey` 白名单字符与路径段校验（R-003）、本地 `filepath.Rel` + 逐段 `Lstat` 防路径穿越与符号链接（R-012）、预签名 `Content-Type` 纳入签名防头部篡改、不记录凭据。
- 依赖系统故障：S3 不可达/认证失败/超时返回包裹底层错误的普通 error（非 `ErrNotFound`），由调用方映射 5xx；不吞错误、不自动重试；桶不存在时 `Stat`/`Get` 返回 `ErrNotFound`，`Put`/`List` 返回底层错误（需运维预建桶，测试内 `MakeBucket` 兜底）。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态（known_failure/passing） |
|---|---|---|---|---|---|
| UC-OBJ-001 | 合法/非法 key 样本（`..`、绝对路径、反斜杠、`%2e%2e`、空、超长、控制字符、重复斜杠等）与合法/非法 tenant/plugin/name | 调用 `ValidateKey`、`TenantPrefix`、`ExtensionPrefix`、`ExtensionKey` | 合法 key 通过；非法 key 返回 `ErrInvalidKey`；前缀字符串精确匹配约定；`ExtensionKey` 输出以 `t/{tenant_id}/extensions/{plugin_id}/` 开头，非法 tenant/plugin/name 返回 `ErrInvalidKey` | `niceshoply/api/internal/platform/objstore/key_test.go#TestValidateKeyAcceptsSafeKeys` / `TestValidateKeyRejectsUnsafeKeys` / `TestTenantAndExtensionKeyPrefixes` / `TestExtensionKeyRejectsUnsafeSegments` | passing |
| UC-OBJ-002 | MinIO 测试桶（`TEST_S3_*`）与唯一租户前缀 | 经 `New` 构造 S3 适配器，依次 `Put` 3 个对象（乱序）、`Stat`、`Get`、`List`（前缀/子前缀/租户前缀）、`Delete`；随后 `Stat`/`Get` 已删对象；另验证 `New` 在 S3 配置完整时返回 `*S3Store` | `Put` 返回 size/content-type/ETag/LastModified；`Stat` 与 `Get` 元数据/内容一致；`List` 按 key 升序并正确过滤；`Delete` 后 `Stat`/`Get` 返回 `ErrNotFound` 且重复 `Delete` 幂等；`New` 返回 `*S3Store` | `niceshoply/api/tests/integration/objstore_test.go#TestObjstoreS3PutStatGetListDelete` + `niceshoply/api/internal/platform/objstore/store_test.go#TestNewSelectsAdapterByConfig` | passing |
| UC-OBJ-003 | MinIO 测试桶与唯一租户前缀；已存在/不存在的对象 key | 校验 TTL 边界（0/负/<1s/>7d）；`PresignPut` 生成请求后用 `net/http` 按返回 URL+headers 实际 PUT 上传再 `Get` 校验；`PresignGet` 对存在对象 HTTP GET、对不存在对象 HTTP GET、对 1s TTL 过期 URL HTTP GET；单测校验本地适配器与 S3 适配器的 TTL 规则 | 非法 TTL 返回 `ErrInvalidTTL`；`PresignedRequest` 含 method=PUT/URL/Content-Type header/expires_in/expires_at；预签名 PUT 200 且对象内容与 Content-Type 正确；预签名 GET 200 内容一致；不存在对象 403/404；过期 URL 403；本地适配器返回 `ErrPresignUnsupported` | `niceshoply/api/tests/integration/objstore_test.go#TestObjstoreS3PresignPutAndGet` + `niceshoply/api/internal/platform/objstore/store_test.go#TestPresignTTLValidation` / `TestLocalStorePresignUnsupported` | passing |
| UC-OBJ-004 | 两个不同租户 A/B；A 前缀下已写对象 | 用 B 的租户上下文对 A 的 key 执行 `Put`/`Get`/`Stat`/`Delete`/`PresignPut`/`PresignGet`/`List(A 前缀)`/`List(A 租户前缀)`；A 访问 B 的 key 与无租户前缀 key；非法租户 ID；无租户上下文回退默认租户 | 跨租户调用全部返回 `ErrInvalidKey`，A 对象未被删除/修改；`ExtensionKey` 布局正确；非法租户 ID 返回 `ErrInvalidKey`；无租户上下文按 `DefaultTenantID` 生效；本地与 S3 适配器行为一致 | `niceshoply/api/tests/integration/objstore_test.go#TestObjstoreS3TenantIsolationAndExtensionKeyLayout` + `niceshoply/api/internal/platform/objstore/local_test.go#TestLocalStoreRejectsCrossTenantKeys` | passing |
| UC-OBJ-005 | `t.TempDir()` 作为 `MediaRoot`；S3 配置为空（或仅配置了 endpoint 但 bucket 为空） | `New(cfg)` 构造适配器后执行 `Put`/`Stat`/`Get`/`List`/`Delete` 往返；并发 Put 不同 key；失败/取消/尺寸不一致的 Put；路径穿越与符号链接 key；`List` 超过 1000 条；本地预签名 | `New` 返回 `*LocalStore` 且对象落在 `<MediaRoot>/objects/<key>`；往返一致（含 ETag(MD5)/SHA256）；并发全部成功且无临时文件残留；失败 Put 不落盘；穿越/符号链接返回 `ErrInvalidKey` 且不写到 root 外；`List` 按 key 升序截断到 1000；本地预签名返回 `ErrPresignUnsupported` | `niceshoply/api/tests/integration/objstore_test.go#TestObjstoreLocalFallbackWhenS3Disabled` + `niceshoply/api/internal/platform/objstore/local_test.go#TestLocalStorePutGetStatListDelete` / `TestLocalStoreAtomicWriteAndConcurrentPuts` / `TestLocalStoreRejectsPathTraversalAndSymlinkEscape` / `TestLocalStoreListCapsAtMaxObjects` | passing |

## 11. 测试与证据

- 单元测试（`api/internal/platform/objstore/*_test.go`，均带首行 `// spec: UC-OBJ-...`）：
  - `key_test.go`：`TestValidateKeyAcceptsSafeKeys`、`TestValidateKeyRejectsUnsafeKeys`、`TestTenantAndExtensionKeyPrefixes`、`TestExtensionKeyRejectsUnsafeSegments`。
  - `store_test.go`：`TestNewSelectsAdapterByConfig`、`TestPresignTTLValidation`、`TestLocalStorePresignUnsupported`。
  - `local_test.go`：`TestLocalStorePutGetStatListDelete`、`TestLocalStoreAtomicWriteAndConcurrentPuts`、`TestLocalStoreRejectsPathTraversalAndSymlinkEscape`、`TestLocalStoreRejectsCrossTenantKeys`、`TestLocalStoreListCapsAtMaxObjects`。
- 集成/契约/E2E：`api/tests/integration/objstore_test.go`（`//go:build integration`，`// spec: UC-OBJ-002, UC-OBJ-003, UC-OBJ-004, UC-OBJ-005`）4 个顶层 `TestObjstore*`；读取 `TEST_S3_ENDPOINT`/`TEST_S3_ACCESS_KEY`/`TEST_S3_SECRET_KEY`/`TEST_S3_REGION`/`TEST_S3_BUCKET`（缺失直接 `t.Fatalf`，不 skip），测试前 `BucketExists`/`MakeBucket` 确保测试桶存在，使用唯一租户前缀并在结束时清理自己的对象。
- 契约对齐：`PresignedRequest` 字段语义对齐 `niceshoply-extension-api-v1.yaml` 的 `PresignUploadResponse`（method/url/headers/expires_in/expires_at）；本轮不修改契约文件。
- 架构检查：`verify-arch.ps1`（archcheck 校验模块边界：`platform/objstore` 仅依赖 `platform/config`/`platform/ids`/`platform/tenant` 与第三方 minio-go，不 import 业务模块）。
- 手动验证：无（全部由自动化测试覆盖；MinIO 集成测试内使用真实 HTTP PUT/GET 验证预签名）。
- 命令：
  - `& "E:\projects\niceshoply\niceshoply.com\niceshoply\.agents\verify-api.ps1" -Database niceshoply_w9 -Integration`
  - `& "E:\projects\niceshoply\niceshoply.com\niceshoply\.agents\verify-arch.ps1"`
  - `docker run --rm -v "E:\projects\niceshoply\niceshoply.com\niceshoply\niceshoply\api:/src" -w /src golang:1.26-bookworm sh -c "gofmt -l ."`（输出为空）

## 12. 指标与告警

- 业务指标：无（本轮无业务调用方；后续接入 extension objects/media 后按调用方指标统计）。
- 技术指标：后续接入方建议埋点对象操作延迟、失败率（按 `ErrNotFound`/`ErrInvalidKey`/后端错误分类）、预签名签发量；本包自身不新增埋点。
- 审计日志：本包不写审计日志；后续扩展对象上传/删除审计由 Extension Data API 接线层负责。
- 告警条件：S3 后端错误率/延迟升高、桶不可用或凭据失效（`NoSuchBucket`/`AccessDenied`/网络错误）；本地回退时磁盘空间不足。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| 业务接线：扩展对象预签名/上传接口（extension objects presign）与媒体模块尚未调用本包，`server.go` 字段与路由、`S3_*` 配置在 `deploy/compose.yaml`/`.env.example` 的注入由 lead 下一波统一完成 | lead / 后续 worker | 下一波 |
| `List` 超过 `MaxListObjects=1000` 直接截断且无 continuation token；如后续扩展对象数量可能超限需增加分页游标 | lead（视需求） | 扩展对象 API 接线前评审 |
| 本地适配器不支持预签名（返回 `ErrPresignUnsupported`）；若开发环境需要浏览器直传，可后续用标准库 HMAC 实现签名 URL 或开发环境改走 S3 | lead | 视开发体验需要 |
| “不可覆盖已发布扩展包”未在适配器层强制（无版本化/条件写）；需由扩展对象接口按版本化 key 或先 `Stat` 再拒绝覆盖保证 | 扩展对象接口接线方 | 扩展对象 API 实现时 |
| 本地适配器符号链接检查为逐段 `Lstat` + `Rel` 校验，检查与写入之间存在本地 TOCTOU 窗口（假定无恶意本地用户）；如需强隔离应使用独立系统用户/容器挂载权限 | lead / 运维 | 生产本地部署评审时 |
| `MediaMaxBytes` 与扩展对象 10 MiB 等大小/类型配额未在适配器层强制（`objstore` 为通用层），需由调用方在 `Put`/预签名前校验 | 调用方（media / extension） | 接线时 |
