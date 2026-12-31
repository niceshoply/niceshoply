# 功能规格：扩展对象存储 API（extension objects）

- 需求 ID：`REQ-NICESHOPLY-060`、`REQ-NICESHOPLY-017`
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：In Progress（实现完成、验证通过，待 lead 审查与 traceability 集成后置 Verified）
- 版本：v0.1
- 负责人/评审人：W11（实现）/ lead（评审）
- 关联契约：`niceshoply-extension-api-v1`（`presignObjectUpload` / `presignObjectDownload` / `deleteObject`，使用冻结契约现有端点与 schema，本轮不改契约）
- 关联 ADR/RFC/TASK：ADR-013（扩展三层模型与平台数据 API）、ADR-012（多租户 `tenant_id`）、ADR-021（c 项：S3 对象存储适配器）、`04-插件与主题生态规划.md` §3.3/§3.6、M2-01a、任务卡 W11

## 1. 背景与目标

- 用户/业务问题：M1 已完成对象存储抽象 `platform/objstore`（W9），M2 扩展宿主已完成 KV/Records 数据 API（W6），但扩展契约冻结的 `/api/ext/v1/data/objects/*` 对象端点尚未接线，扩展无法在自身命名空间内预签名上传/下载与删除对象。
- 本功能目标：
  1. `extensionapp.Service` 增加可选字段 `Objects objstore.Store`，由组合根 `server.New` 调用 `objstore.New(cfg)` 装配（S3 配置为空时为 `LocalStore` 回退；构造失败仅告警保持 `nil`）。
  2. 在 `extension/http` 注册并实现 3 条扩展对象路由（均要求扩展 access token + `storage:object` scope）：
     - `POST /api/ext/v1/data/objects/presign-upload`（需 `Idempotency-Key`）
     - `POST /api/ext/v1/data/objects/presign-download`
     - `DELETE /api/ext/v1/data/objects?key=...`（需 `Idempotency-Key`）
  3. 对象 key 统一由平台生成：`objstore.ExtensionKey(tenantID, pluginID, key)`，前缀 `t/{tenant_id}/extensions/{plugin_id}/`；租户只来自 `TokenContext`（令牌绑定行），请求不得指定租户/前缀。
  4. 校验契约约束（key 1..500、非 `/` 开头、不含 `..`；`content_type` 枚举；`size_bytes` 1..10485760），错误语义对齐 W6 扩展 API 风格。
  5. 不可覆盖已有对象：预签名上传前 `Stat` 检查，存在返回 409 `CONFLICT_OBJECT_EXISTS`。
  6. 本地磁盘回退（不支持预签名）返回 503 `EXT_OBJECTS_UNAVAILABLE`；`DELETE` 在本地回退仍可用且幂等。
- 成功度量（可观察）：`verify-api.ps1 -Database niceshoply_w11 -Integration` 输出 `verify-api OK`；`verify-arch.ps1` 输出 `verify-arch OK`；`gofmt -l .` 输出为空；`go test ./internal/extension/...` 与 `go test -tags=integration -run TestExtensionObject ./tests/integration/...` 全部通过。

## 2. 非目标

- 不修改冻结契约 `niceshoply-shared/contracts/**`；不运行 `run-gen.ps1`；不修改 `api/go.mod`、`api/go.sum`。
- 不修改 `api/internal/platform/**`（含 `objstore`、`config`、`flags`）、`api/migrations/**`、`server.go` 以外的组合根；不改 W6 既有 `extension_test.go` 断言、不改 `harness_test.go`。
- 不实现分片/断点续传、对象版本化、生命周期策略、桶管理、对象列表 API、配额计量（只做单对象 10 MiB 上限与契约 413）。
- 不实现扩展包（`.nspkg` / ZIP）上传安装流程：本规格只覆盖扩展数据 API 的对象存取；“不可覆盖已发布扩展包”在本轮体现为对象存在即 409 的写入前检查（见 §13 限制）。
- 不实现条件 PUT（S3 `If-None-Match`）或对象存储服务端防覆盖锁；不新增数据库表/迁移、权限点、Feature Flag、事件、Webhook。
- 不新增对象操作业务审计（presign/delete 可选；`requireScope` 的 `security.access_denied` 审计沿用 W6 中间件）。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 扩展（持 `storage:object` scope 的 access token） | 在自身租户+插件前缀下申请预签名上传（新对象）、预签名下载（已存在对象）、删除对象 | 不能读取/覆盖/删除其他插件或其他租户的对象；不能指定租户或完整 key 前缀；不能覆盖已存在对象；不能上传白名单外类型或 >10 MiB 对象 |
| 无对应 scope 的扩展令牌 | — | 三个对象端点均 403 `AUTH_INSUFFICIENT_SCOPE`，并记录安全日志与 `security.access_denied` 审计 |
| 被禁用/卸载或未启用的扩展 | — | 令牌被撤销时 401 `AUTH_UNAUTHENTICATED`；令牌仍有效但 installation 非 enabled 时 403 `EXT_PLUGIN_DISABLED` |
| 管理员 JWT | 仅在管理端安装/启用/禁用扩展、批准 OAuth 授权 | 不能直接调用 `/api/ext/v1/data/objects/*`（401 `AUTH_UNAUTHENTICATED`） |
| 平台/运维 | 通过 `S3_*` 配置启用 S3 预签名；未配置时自动回退本地磁盘（仅 DELETE 可用） | 不能绕过前缀校验；不能在本地回退下获得预签名 URL |

权限点/scope：`storage:object`（`domain.ScopeStorageObject`，白名单与 Manifest `capabilities`/`oauth.scopes` 一致）。

## 4. 用户流程与交互

1. 前置条件：管理员安装并启用声明 `storage:object` capability 的 remote 扩展；扩展经 OAuth 授权（scope 含 `storage:object`）换取 access token；服务端已装配对象存储（S3 或本地回退）。
2. 预签名上传主流程：
   - 扩展 `POST /api/ext/v1/data/objects/presign-upload`，Header `Authorization: Bearer nsat_...`、`Idempotency-Key: <uuid>`，Body `{key, content_type, size_bytes}`；
   - 服务端严格 JSON 解码 → 校验 key/类型/大小 → 生成 `t/{tenant_id}/extensions/{plugin_id}/{key}` → `Stat` 确认不存在 → `PresignPut(fullKey, contentType, 300s)`；
   - 返回 200 `{url, method:"PUT", headers, object_key, expires_at}`；扩展按 `headers`（至少 `Content-Type`）向 `url` 真实 `PUT` 上传；对象存储校验签名/类型/有效期后落盘。
3. 预签名下载主流程：
   - 扩展 `POST /api/ext/v1/data/objects/presign-download`，Body `{key}`；
   - 服务端校验 key → 生成完整 key → `Stat` 确认存在（不存在 404 `NOT_FOUND`）→ `PresignGet(fullKey, 300s)`；
   - 返回 200 `{url, expires_at}`；扩展客户端 `GET url` 下载。
4. 删除主流程：
   - 扩展 `DELETE /api/ext/v1/data/objects?key=<urlencoded>`，Header `Idempotency-Key`；
   - 服务端校验 `Idempotency-Key`、query `key` → 生成完整 key → `Delete(fullKey)`；无论是否存在均返回 204（幂等）。
5. 分支/异常流程：
   - 请求体未知字段/畸形 JSON/类型错误 → 400 `VALIDATION_INVALID_FORMAT`（未知字段为 400 `VALIDATION_FAILED`）；
   - 必填字段缺失 → 400 `VALIDATION_REQUIRED_FIELD`；字段值非法 → 400 `VALIDATION_FAILED`；
   - `size_bytes > 10485760` → 413 `EXT_QUOTA_EXCEEDED`；
   - 目标对象已存在（presign-upload）→ 409 `CONFLICT_OBJECT_EXISTS`；
   - 本地回退或未装配对象存储（presign-upload/presign-download）→ 503 `EXT_OBJECTS_UNAVAILABLE`；
   - 缺失/无效/过期令牌 → 401（`AUTH_UNAUTHENTICATED` / `AUTH_TOKEN_EXPIRED`）；缺 scope → 403 `AUTH_INSUFFICIENT_SCOPE`；installation 非 enabled → 403 `EXT_PLUGIN_DISABLED`；缺 `Idempotency-Key` → 400 `VALIDATION_REQUIRED_FIELD`。
6. 空态/错误态：无对象列表端点；空对象/不存在对象语义见上。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | 三个对象端点均需扩展 access token（`nsat_`）且 scope 含 `storage:object`；中间件链与 KV/Records 一致：`requireExtension` + `requireScope(domain.ScopeStorageObject)` | 契约 security、规划 §3.3、W6 既有行为 |
| R-002 | 完整对象 key 只能由 `objstore.ExtensionKey(tokenCtx.TenantID, tokenCtx.PluginID, key)` 生成，前缀固定 `t/{tenant_id}/extensions/{plugin_id}/`（租户 UUID 小写规范化）；租户/插件只来自令牌绑定的 `TokenContext`，请求体/query 中的任何租户或前缀信息均不被信任 | ADR-012、ADR-013、规划 §3.6 |
| R-003 | 请求 `key` 校验：长度 1..500；不以 `/` 开头；不包含 `..`；且通过 `objstore.ValidateKey`（仅 `[A-Za-z0-9._/-]`，拒绝反斜杠、`%` 编码变体、控制字符、空段、`.`/`..` 段、尾随 `/`）；失败 → 400 `VALIDATION_FAILED`（字段 `key`） | 契约 `PresignUploadRequest.key` / `PresignDownloadRequest.key` / `deleteObject` query key、W9 `ValidateKey` |
| R-004 | `content_type` 必须精确命中契约枚举：`image/png`、`image/jpeg`、`image/webp`、`application/json`、`text/plain`、`application/pdf`（不接受参数、大小写变体或尾随空格）；失败 → 400 `VALIDATION_FAILED`（字段 `content_type`） | 契约 `PresignUploadRequest.content_type` |
| R-005 | `size_bytes`：`< 1` → 400 `VALIDATION_FAILED`（字段 `size_bytes`）；`> 10485760`（10 MiB）→ 413 `EXT_QUOTA_EXCEEDED`；`1..10485760` 合法 | 契约 `size_bytes` minimum/maximum、413 响应 |
| R-006 | 不可覆盖已存在对象：presign-upload 在签发 URL 前调用 `Objects.Stat(fullKey)`；存在 → 409 `CONFLICT_OBJECT_EXISTS`；`ErrNotFound` → 继续；其他错误 → 错误映射（未知后端错误 500 `INTERNAL_ERROR`） | 任务卡 W11、规划 §3.6“不可覆盖已发布扩展包”（契约补充 409，见 §8/§13） |
| R-007 | 预签名 TTL 固定 `domain.ObjectPresignTTL = 300s`（W9 允许范围 `[1s, 7d]` 之内）；presign-upload 响应 `expires_at` 取 `PresignedRequest.ExpiresAt`（UTC），`method` 恒为 `"PUT"`，`headers` 透传 `PresignedRequest.Headers`（含 `Content-Type`，保证纳入 S3 签名）；presign-download `expires_at = now + 300s`（UTC） | 契约 Presign*Response、W9 `PresignPut/PresignGet` |
| R-008 | presign-download 先 `Stat` 确认对象存在：不存在 → 404 `NOT_FOUND`（跨插件/跨租户的同名 key 因加前缀后不存在，同样 404，不泄露存在性）；存在 → `PresignGet`；本地回退 `ErrPresignUnsupported` → 503 `EXT_OBJECTS_UNAVAILABLE` | 任务卡 W11、W6 数据隔离语义 |
| R-009 | DELETE 幂等：`Objects.Delete(fullKey)` 不存在也返回 nil（W9 语义）→ 204；`key` 非法 → 400；后端故障 → 500 `INTERNAL_ERROR`；`Idempotency-Key` 必填（契约公共参数 required: true，缺失 400 `VALIDATION_REQUIRED_FIELD`），与 W6 KV/Records DELETE 一样仅做必填校验（不写幂等表，删除本身天然幂等） | 契约 `deleteObject`、W6 风格 |
| R-010 | presign-upload 使用 `httpx.RunIdempotent`：幂等 scope 为 `ext.object.presign-upload:{installation_id}`（DB 层再按租户隔离），身份/指纹由 `installation_id + key + content_type + size_bytes` 组成；同 `Idempotency-Key` 同请求重放返回首次 200 响应（不重复 Stat/签名）；错误响应不落幂等记录（事务回滚） | 契约 `Idempotency-Key`、W6 KV PUT 写法 |
| R-011 | 本地磁盘回退（`S3Endpoint`/`S3Bucket` 为空 → `LocalStore`）：presign-upload/presign-download 返回 503 `EXT_OBJECTS_UNAVAILABLE`；DELETE 仍可用（幂等删除本地对象）；`Service.Objects == nil`（objstore.New 失败）同样返回 503 且不影响 DELETE 之外的其它扩展 API | 任务卡 W11、W9 回退设计 |
| R-012 | 错误映射：`objstore.ErrNotFound`→404 `NOT_FOUND`；`ErrInvalidKey`→400 `VALIDATION_FAILED`；`ErrPresignUnsupported`→503 `EXT_OBJECTS_UNAVAILABLE`；`ErrInvalidTTL`/`ErrInvalidArgument`→400 `VALIDATION_FAILED`；context 取消/超时与未知后端错误原样交由 `httpx.WriteError`（500 `INTERNAL_ERROR`，日志记录） | W9 哨兵错误、`apperr`/`httpx` 约定 |

## 6. 状态机与生命周期

本功能不新增持久化状态机。对象生命周期：`不存在` →（presign-upload + 客户端 PUT）→ `已存在` →（DELETE）→ `不存在`；预签名 URL 自身 300s 过期，过期后对象存储返回 403/404（S3 语义），服务端不追踪 URL。

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| 不存在 | presign-upload（合法新 key） | 不存在（待上传） | 200 返回预签名 URL；不写数据库 |
| 不存在（待上传） | 客户端按 URL+headers PUT | 已存在 | 对象存储写入，Content-Type 与签名一致 |
| 已存在 | presign-upload 同 key | 已存在 | 409 `CONFLICT_OBJECT_EXISTS` |
| 已存在 | presign-download | 已存在 | 200 返回 300s 下载 URL |
| 已存在 | DELETE | 不存在 | 204；重复 DELETE 仍 204 |

## 7. 数据模型

- 新增/修改实体与字段：无；不新增数据库表或迁移。
- 数据所有权/模块归属：扩展数据对象存储于 S3 兼容桶（或本地回退目录），路径前缀 `t/{tenant_id}/extensions/{plugin_id}/`；元数据由对象存储（S3 对象元数据 / LocalStore 侧路 `_meta`）维护。
- 迁移/兼容要求：无。
- 审计/保留/隐私要求：无对象操作审计表；scope 拒绝审计沿用 `platform.audit_logs`（`security.access_denied` + `resource_type=extension_scope`，`after_summary.scope=storage:object`）。对象保留/删除随扩展数据处置策略（W6 installation disposition）另行处理，本轮不自动清理。
- 扩展数据是否走 Extension Data API：是（本规格即该 API 的对象存储部分，不分配插件 schema）。
- Feature Flag：无。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | `POST /api/ext/v1/data/objects/presign-upload`（`presignObjectUpload`） | `niceshoply-extension-api-v1` | scope `storage:object`；`Idempotency-Key` 必填；200 `PresignUploadResponse` |
| API | `POST /api/ext/v1/data/objects/presign-download`（`presignObjectDownload`） | `niceshoply-extension-api-v1` | scope `storage:object`；200 `PresignDownloadResponse` |
| API | `DELETE /api/ext/v1/data/objects?key=...`（`deleteObject`） | `niceshoply-extension-api-v1` | scope `storage:object`；`Idempotency-Key` 必填；204 无响应体 |

请求/响应字段严格使用生成类型语义（`PresignUploadRequest`：`key`/`content_type`/`size_bytes`；`PresignUploadResponse`：`url`/`method=PUT`/`headers`/`object_key`/`expires_at`；`PresignDownloadRequest`：`key`；`PresignDownloadResponse`：`url`/`expires_at`）。

错误码：

| HTTP | code | 场景 | 来源 |
|---|---|---|---|
| 400 | `VALIDATION_REQUIRED_FIELD` | 缺必填字段（`key`/`content_type`/`size_bytes`、DELETE query `key`）或缺失 `Idempotency-Key` | 契约公共错误约定 + 参数 required |
| 400 | `VALIDATION_FAILED` | key 非法（空/长度 >500/`/` 开头/含 `..`/穿越/编码变体/反斜杠/非法字符）、`content_type` 不在枚举、`size_bytes < 1`、未知 JSON 字段 | 契约 schema 约束（契约端点未显式声明 400，属契约补充，见 §13） |
| 400 | `VALIDATION_INVALID_FORMAT` | 畸形 JSON / 字段类型错误 / 尾随内容 | 通用约定 |
| 403 | `AUTH_INSUFFICIENT_SCOPE` | 令牌无 `storage:object` scope（附安全日志 + 审计） | 契约 403、W6 |
| 403 | `EXT_PLUGIN_DISABLED` | 令牌所属 installation 非 `enabled`（兜底；API disable 会同时撤销令牌 → 401） | 契约 403、W6 |
| 401 | `AUTH_UNAUTHENTICATED` / `AUTH_TOKEN_EXPIRED` | 缺失/伪造/管理员 JWT/已撤销令牌；过期令牌 | 通用约定 |
| 404 | `NOT_FOUND` | presign-download 对象不存在或不属于当前插件/租户命名空间 | 契约 404 |
| 409 | `CONFLICT_OBJECT_EXISTS` | presign-upload 目标对象已存在（不可覆盖） | **契约补充**（契约 presign-upload 仅声明 200/403/413；待 RFC 纳入） |
| 413 | `EXT_QUOTA_EXCEEDED` | `size_bytes > 10485760`（10 MiB） | 契约 413 |
| 503 | `EXT_OBJECTS_UNAVAILABLE` | 本地回退不支持预签名，或 `Service.Objects == nil`（未装配对象存储） | **契约补充**（契约错误码清单未列；待 RFC 纳入） |
| 500 | `INTERNAL_ERROR` | 未知对象存储后端故障 | 通用约定（任务卡允许 500/503） |

## 9. 边界与失败处理

- 幂等/并发：
  - presign-upload 经 `httpx.RunIdempotent`：同 `Idempotency-Key` 同请求重放缓存响应；同 key 不同请求 409 `CONFLICT_IDEMPOTENCY_KEY`（W6 中间件既有行为）；错误不缓存。
  - 不可覆盖为“先 `Stat` 后签名”的写入前检查，不是对象存储原子条件写：两个并发 presign-upload 可能都看到不存在并各自获得 URL；同一 URL 在 300s 内可被重复 PUT 覆盖。见 §13 待确认。
  - DELETE 与对象存储删除天然幂等；不占用幂等表。
- 超时/重试/补偿/对账：预签名 URL 300s 过期；`Stat`/`PresignPut`/`PresignGet`/`Delete` 使用请求 context，受 HTTP 超时约束；无补偿任务（未成功上传不留元数据）。
- 降级（可选系统不可用时）：S3 未配置 → `LocalStore`（仅 DELETE 生效，预签名 503）；`objstore.New` 失败 → `Service.Objects=nil`，仅对象端点 503，其余扩展 API 不受影响。
- 安全/越权/输入校验：租户/插件来自令牌绑定行；key 经严格校验并由平台加前缀；跨插件/跨租户同名 key 读取 404；严格 JSON 解码拒绝未知字段；请求体大小上限 1 MiB（`decodeStrict`）。
- 依赖系统故障：对象存储/网络错误 → 500 `INTERNAL_ERROR`（日志含 request_id）；预签名能力缺失 → 503 `EXT_OBJECTS_UNAVAILABLE`。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态 |
|---|---|---|---|---|---|
| UC-EXT-009 | S3 配置的 server；已启用扩展持 `storage:object` 令牌；对象不存在 | 调 presign-upload（合法 body + Idempotency-Key）并按返回 headers 真实 PUT；再对同名 key 调 presign-upload；提交各类非法 body / 超限 size / 缺 Idempotency-Key | 200 且 url/method=PUT/headers/object_key 带 `t/{tenant}/extensions/{plugin}/` 前缀/expires_at 为未来 300s 内；PUT 成功且 Stat 内容一致；同 Idempotency-Key 重放返回同一响应；已存在 409 `CONFLICT_OBJECT_EXISTS`；非法字段 400 `VALIDATION_FAILED`/缺字段 400 `VALIDATION_REQUIRED_FIELD`；size>10485760 413 `EXT_QUOTA_EXCEEDED`；缺 Idempotency-Key 400 `VALIDATION_REQUIRED_FIELD` | `niceshoply/api/tests/integration/extension_objects_test.go#TestExtensionObjectPresignUpload`、`niceshoply/api/internal/extension/domain/objects_test.go#TestObjectKeyValidationAndExtensionPrefix`、`.../objects_test.go#TestObjectContentTypeAndSizeRules`、`niceshoply/api/internal/extension/app/objects_test.go#TestMapObjectStoreError`、`.../objects_test.go#TestObjectServiceValidationAndLocalFallback` | passing |
| UC-EXT-010 | S3 配置的 server；扩展持 `storage:object` 令牌；对象经 presign-upload + PUT 写入 | 调 presign-download 并真实 GET；DELETE 该 key 后再 presign-download；重复 DELETE；DELETE 不存在 key；缺 Idempotency-Key / 非法 query key / 非法 body | presign-download 200 返回 url 与未来 expires_at，GET 内容与 Content-Type 一致；不存在对象下载 404 `NOT_FOUND`；DELETE 204、删除后下载 404、再次 DELETE 仍 204、删除不存在也 204；请求参数错误 400（`VALIDATION_REQUIRED_FIELD`/`VALIDATION_FAILED`） | `niceshoply/api/tests/integration/extension_objects_test.go#TestExtensionObjectPresignDownloadAndDelete`、`niceshoply/api/internal/extension/app/objects_test.go#TestObjectServiceValidationAndLocalFallback`、`.../objects_test.go#TestMapObjectStoreError` | passing |
| UC-EXT-011 | S3 配置的 server 与默认 LocalStore server；插件 A/B、租户 B、仅 `storage:kv` 令牌、过期令牌、disabled installation | 跨插件/跨租户同名 key 调 presign-download/upload/delete；无 scope/无令牌/伪造令牌/管理员 JWT/过期/禁用后调用；本地回退调 presign-upload/presign-download 与 DELETE | 跨插件/跨租户 404 且互不影响、object_key 前缀含各自租户+插件；无 scope 403 `AUTH_INSUFFICIENT_SCOPE` 且写安全审计；无效/管理员/撤销 401 `AUTH_UNAUTHENTICATED`；过期 401 `AUTH_TOKEN_EXPIRED`；禁用 403 `EXT_PLUGIN_DISABLED`；本地回退 presign 503 `EXT_OBJECTS_UNAVAILABLE`、缺对象下载 404、DELETE 不存在与本地对象均 204 | `niceshoply/api/tests/integration/extension_objects_test.go#TestExtensionObjectAuthAndIsolation`、`.../extension_objects_test.go#TestExtensionObjectLocalFallback`、`niceshoply/api/internal/extension/app/objects_test.go#TestObjectServiceStoreMissing`、`.../objects_test.go#TestObjectServiceValidationAndLocalFallback` | passing |

## 11. 测试与证据

- 单元测试：
  - `go test ./internal/extension/domain/...`：key 规则与 `ExtensionKey` 前缀、content_type 枚举、size 边界、TTL 常量。
  - `go test ./internal/extension/app/...`：`objstore` 哨兵错误映射、`Objects==nil` 503、请求校验、LocalStore 回退（presign 503 / delete 幂等）。
- 集成/契约/E2E：`api/tests/integration/extension_objects_test.go`（`//go:build integration`）使用 `env.db` + 复制 `env.cfg` 并注入 `TEST_S3_*` 的第二个 `server.New` 实例连接 MinIO 桶（`niceshoply-test`），真实 HTTP PUT/GET 预签名 URL；覆盖上传/下载/删除、校验、鉴权、跨插件/跨租户隔离、本地回退。
- 安全/性能/可访问性：scope 拒绝审计计数断言；跨命名空间 404；无性能基准（对象存储由 W9 覆盖）。
- 手动验证（如有）：无。
- 命令：`verify-api.ps1 -Database niceshoply_w11 -Integration`、`verify-arch.ps1`、`gofmt -l .`。

## 12. 指标与告警

- 业务指标：无新增。
- 技术指标：现有 HTTP 访问日志/指标中间件覆盖 3 条路由（method/path/status/duration_ms）。
- 审计日志：`security.access_denied`（scope 缺失，沿用 W6 `recordScopeDenied`）；pre sign/delete 操作未新增业务审计（任务卡标注可选）。
- 告警条件：无新增。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| 409 `CONFLICT_OBJECT_EXISTS`、503 `EXT_OBJECTS_UNAVAILABLE` 与 presign-upload 400 校验响应不在冻结契约端点/错误码清单中，需 RFC 纳入 `niceshoply-extension-api-v1` | lead | M2 契约修订窗口 |
| 不可覆盖检查为先 `Stat` 后签名的非原子检查；并发预签名/同 URL 重复 PUT 仍可覆盖。若需强保证，后续可在 `objstore.PresignPut` 增加条件写头（如 `If-None-Match: *`）或在对象存储桶侧配置防覆盖策略 | lead / W9 后续 | 待确认 |
| S3 预签名 PUT 无法在服务端强制 `size_bytes` 与客户端实际上传字节数一致（`PresignPut` 仅签名 `Content-Type`）；`size_bytes` 目前仅用于契约校验与 10 MiB 上限。如需强制，可改为服务端中转上传或签名 `Content-Length`（需 W9 扩展） | lead / W9 后续 | 待确认 |
| 预签名上传在 `httpx.RunIdempotent` 事务内调用 `Objects.Stat`（S3 网络请求）；如严格遵循“禁止在 DB 事务内同步外部 HTTP”约束，可后续把对象存储调用移出幂等事务（先幂等占位再执行） | lead | 待确认 |
| 扩展卸载/删除数据时对象前缀的自动清理未实现（依赖 installation disposition 流程后续接线） | lead | 待确认 |
