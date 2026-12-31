# 功能规格：扩展包管理与本地 Registry v0.1（package management）

- 需求 ID：`REQ-NICESHOPLY-055`（本地/离线扩展安装）、`REQ-NICESHOPLY-053`（扩展宿主与安装生命周期）
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：In Progress（v0.1 实现完成并通过自动化验证，待 lead 合并 traceability 后转 Verified）
- 版本：v0.1（W22 补齐升级/回滚与 Webhook 订阅、Admin Slot session 同步，见 §5.1）
- 负责人/评审人：W14（实现）/ W22（集成修复）/ lead（评审）
- 关联契约：`niceshoply-admin-v1.yaml`（1.0.0，新增 tag `extension-packages` 8 端点及 schema）、`contracts/rfcs/RFC-2027-005-extension-package-management.md`；`niceshoply-extension-api-v1.yaml` 与 `plugin.schema.json` 未改；plugin-kit 制品格式只读兼容
- 关联 ADR/RFC/TASK：ADR-012（tenant_id）、ADR-013（扩展三层模型）、RFC-2027-005、TASK-M2-05（W14）、`04-插件与主题生态规划.md` §3.7/§5.1/§5.2/§5.3

## 1. 背景与目标

- 用户/业务问题：W6 扩展宿主仅支持直接提交 Manifest 安装，缺少扩展包来源解析、摘要与发布者签名校验、版本历史、升级/回滚和信任公钥管理能力；无法安全分发 Sidecar/WASM 包或从本地 Registry/离线目录安装。
- 本功能目标：
  1. 支持 `local_dir`、`zip_file`、`git`、`registry` 四种包来源，以及后台上传 `multipart/form-data` ZIP（`POST /api/admin/v1/extension-packages/upload`）；
  2. 与 `niceshoply-plugin-kit` 的 `artifact.Package`/`Sign`/`Verify`/`Publish` 字节级兼容：确定性 ZIP、`<id>-<version>.manifest.json`、`<artifact>.sig`、本地 Registry `index.json`；
  3. 统一安全解包 + 复用 `domain.ValidateManifest`；记录最终 ZIP `sha256:<hex>` 摘要；按 runtime × 签名状态策略强制校验 Ed25519 签名；
  4. 租户级发布者信任公钥（Ed25519 PKIX PEM）创建、列表、撤销与验签；
  5. 安装版本历史（active/previous/archived）、升级、回滚（原子、令牌全撤销、能力扩大不得静默扩权）；
  6. 所有写端点需 `extensions:install` + `Idempotency-Key`，读端点需 `extensions:manage`，全部写操作审计。
- 成功度量（可观察）：`niceshoply/api/internal/extension/domain/package_test.go` 7 个单测与 `niceshoply/api/tests/integration/extension_packages_test.go` 7 个集成用例通过；`verify-api.ps1 -Database niceshoply_w14 -Integration` 输出 `verify-api OK`；`verify-arch.ps1` 输出 `verify-arch OK`；`gofmt -l .` 无输出。

## 2. 非目标

- 不实现远程 Market/HTTP Registry 下载（本地目录 Registry 即可离线安装，Market 不可达不影响安装）；
- 不执行包内代码（Sidecar/WASM 运行时、supervisor 属其它波次）；不验证包内除 Manifest 外的业务文件内容；
- 不修改 W6 既有扩展宿主既有文件/断言、冻结的 Extension API、`plugin.schema.json`、`niceshoply-plugin-kit/**`；
- 不修改 W13 既有 Webhook 投递协议/签名/重试退避/DLQ 与 Slot session 校验端点；升级/回滚仅在同一事务内同步/停用 W13 `platform.webhook_subscriptions` 订阅并撤销/保留 `extension.slot_sessions`（语义见 §5.1）；
- 不实现 Admin UI 上传/包管理/版本历史/公钥管理界面；
- 不实现“升级后未显式授权能力”的独立重新授权端点（管理员可在升级请求显式携带 `granted_capabilities`，或后续版本升级时显式授权）；
- 不实现 Registry 索引自身签名、包内容分片、增量升级（整包替换）、多版本并行安装（同租户同 `plugin_id` 仍仅一行 installation）。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 管理员（`extensions:install` / super_admin） | `POST /api/admin/v1/extension-packages`、`POST .../extension-packages/upload`、`POST .../extensions/{id}/upgrade`、`POST .../extensions/{id}/rollback`、`POST /api/admin/v1/extension-publisher-keys`、`DELETE /api/admin/v1/extension-publisher-keys/{keyId}`（均需 `Idempotency-Key`） | 查看版本历史/公钥列表（需 `extensions:manage`） |
| 管理员（`extensions:manage` / super_admin） | `GET /api/admin/v1/extensions/{id}/versions`、`GET /api/admin/v1/extension-publisher-keys` | 安装/上传/升级/回滚/创建或撤销信任公钥（需 `extensions:install`） |
| 无相关权限管理员 | — | 所有包管理端点 403 `AUTH_FORBIDDEN` |
| 未认证 | — | 401 `AUTH_UNAUTHENTICATED` |
| 其它租户管理员 | — | 只能看到/操作本租户 installation、版本历史、公钥；跨租户 `installationId`/`keyId` 404 `NOT_FOUND` |
| 扩展自身（Remote App token） | 不涉及（包管理仅管理端 API） | 不能调用 Admin API |

权限点：复用 `extensions:install`（`domain.PermExtensionInstall`）与 `extensions:manage`（`domain.PermExtensionManage`）；`super_admin` 默认拥有。

## 4. 用户流程与交互

1. 前置条件：管理员已登录（Admin JWT）；服务端配置：
   - `EXTENSION_SOURCE_ROOTS`：允许的本地源根目录（逗号分隔绝对路径），本地来源为空时拒绝本地目录/ZIP/git 本地路径；
   - `EXTENSION_REGISTRY_DIR`：本地 Registry 根目录（含 `index.json`、ZIP、`<base>.manifest.json`、`<artifact>.sig`）；
   - `EXTENSION_ALLOW_UNSIGNED`：默认 `false`，仅自托管本地开发模式显式开启后允许未签名 sidecar/wasm 包。
2. 主流程（信任公钥 + 签名包安装）：
   - 管理员 `POST /api/admin/v1/extension-publisher-keys` 注册发布者 Ed25519 PKIX 公钥 PEM（返回指纹与 key id）；
   - 管理员 `POST /api/admin/v1/extension-packages` 提交 `{source_type:"zip_file", path:"<允许根内 ZIP>", signature:"<.sig JSON 或 base64>"}`（或 `local_dir`/`git`/`registry`，或 `POST .../upload`）；
   - 服务端解析来源 → 安全解包 → `ValidateManifest` → 计算 `sha256:<hex>` → 用租户 active 公钥验签 → 单事务写入 installation（`status=installed`、`source=package:<source_type>`）、版本行 `active`、审计 `extension.package.installed`；
   - 返回 201 `ExtensionPackageResult`（installation 摘要 + `version`、`checksum`、`signature_status`、`signature_key_id`）。
3. 升级/回滚流程：
   - `POST /api/admin/v1/extensions/{installationId}/upgrade` 提交同来源请求体；校验通过后原子切换版本、更新 installation、撤销全部未撤销令牌、按能力规则更新 `granted_capabilities` 与状态、按目标状态同步扩展 Webhook 订阅与 Slot session（§5.1）、审计 `extension.upgraded`；
   - `POST /api/admin/v1/extensions/{installationId}/rollback`（可空 body 或 `{granted_capabilities}`）回滚到最近 `previous` 版本；无 previous 409 `CONFLICT_NO_PREVIOUS_VERSION`；连续回滚在最近两个版本间交替；撤销全部令牌、按目标状态同步扩展 Webhook 订阅与 Slot session（§5.1）、审计 `extension.rolled_back`；
   - `GET /api/admin/v1/extensions/{installationId}/versions` 查看版本历史（`limit`/`cursor` 分页）。
4. 分支/异常流程：
   - 同版本已安装 → 409 `CONFLICT_DUPLICATE`；已安装其它版本 → 409 `CONFLICT_STATE`（应使用 upgrade）；
   - 未签名 sidecar/wasm → 422 `EXT_SIGNATURE_REQUIRED`；签名语意/checksum/验签失败或无匹配 active 公钥 → 422 `EXT_SIGNATURE_INVALID`；
   - 请求 `allow_unsigned=true` 但服务端 `EXTENSION_ALLOW_UNSIGNED=false` → 400 `EXT_UNSIGNED_NOT_ALLOWED`；
   - 允许根外路径/非法 subdir → 400 `EXT_PACKAGE_SOURCE_INVALID` / `VALIDATION_FAILED`；不安全 ZIP/Manifest 失败 → 400 `EXT_PACKAGE_INVALID` / `VALIDATION_FAILED`；
   - Registry 未配置/不可读、git 不可用或 clone 失败 → 503 `EXT_PACKAGE_SOURCE_UNAVAILABLE`；Registry 缺插件/版本 → 404 `EXT_PACKAGE_NOT_FOUND`；索引 checksum 与 ZIP 不符 → 400 `EXT_PACKAGE_CHECKSUM_MISMATCH`。
5. 空态/错误态：版本历史/公钥列表 `items: []`、`next_cursor: null`；响应不包含 token/私钥；错误统一 `ErrorResponse`。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | 请求来源校验：`source_type ∈ local_dir｜zip_file｜git｜registry`；`path` 仅 local_dir/zip_file 且必填；`url` 仅 git 且必填（允许 `https://`/`http://`/`ssh://`/`git@`/`file://`/本地绝对路径）；`ref` 仅 git（≤200 字符、不得以 `-` 开头）；`subdir` 仅 git（干净相对路径，禁止 `..`/反斜杠/绝对路径）；`id` 仅 registry 且必填（反向域名小写）；`version` 仅 registry 且可选（合法 SemVer，省略取最高 SemVer） | `domain/package.go#ValidatePackageRequest` |
| R-002 | 允许根：`path` 必须为绝对路径，经 `CanonicalSourceRoots`（解析根符号链接）+ `ResolveAllowedPath`（解析目标符号链接并用 `filepath.Rel` 判定位于根内）校验；`EXTENSION_SOURCE_ROOTS` 为空时拒绝所有本地来源；`local_dir` 须为存在目录、`zip_file` 须为存在普通文件；git 本地路径/`file://` 同样必须在允许根内 | `domain/package.go#ResolveAllowedPath`、`app/packages.go` |
| R-003 | 确定性打包（local_dir/git）：遍历目录排除 `.git`/`node_modules`/`dist`/`build` 目录，拒绝符号链接/非普通文件；文件相对路径转 `/` 升序排序；每个 entry 用 `zip.Deflate`、固定 `1980-01-01T00:00:00Z` 时间戳、不写目录 entry；单文件 ≤10 MiB、文件数 ≤2000、ZIP ≤64 MiB；与 plugin-kit `artifact.Package` 逐字节一致（固定夹具 checksum 断言） | `domain/package.go#PackDirectory`、单测 `TestPackDirectoryPluginKitCompatible` |
| R-004 | 安全解包：ZIP 原始字节 ≤64 MiB、条目数 1..2000、单文件解压 ≤10 MiB、总解压 ≤50 MiB（按实际写出字节计数）；拒绝空名、绝对路径、盘符、反斜杠、NUL、`.`/`..`/空路径段、规范化后不一致、符号链接/非普通文件、重名/大小写冲突；解压到临时目录并读取根 `plugin.json`（优先）或 `manifest.json` | `domain/package.go#ExtractZipSafe`、`app/packages.go#readRootManifest` |
| R-005 | Manifest 统一复用 `domain.ValidateManifest`（内嵌 `plugin.schema.json` + 语义校验），不放宽；失败 400 `VALIDATION_FAILED` 带 `details`；Registry 还要核对 `<base>.manifest.json` 的 `id/version/checksum/runtime` 与索引/制品一致（不一致 400 `EXT_PACKAGE_INVALID`） | `app/packages.go#prepareFromZip`、`resolveRegistry` |
| R-006 | 摘要：任何来源对最终 ZIP 原始字节计算 `sha256:<lowercase hex>` 并记录到版本行与响应；`local_dir`/`git` 为确定性打包后的 ZIP 字节；`zip_file`/upload 为上传/读取的 ZIP 原始字节；`registry` 必须先校验 `index.json` 记录的 checksum 等于制品实际 checksum（不符 400 `EXT_PACKAGE_CHECKSUM_MISMATCH`） | `domain/package.go#PackageChecksum`、`app/packages.go` |
| R-007 | 签名解析：接受 plugin-kit `.sig` JSON `{algorithm:"Ed25519", artifact, checksum, signature}`（要求 `algorithm=="Ed25519"`、`checksum==实际摘要`、signature 为 base64 标准编码 64 字节 Ed25519 签名）或裸 base64 Ed25519 签名（隐含 algorithm=Ed25519、checksum=实际摘要）；空/非法/算法不符/checksum 不符 → 422 `EXT_SIGNATURE_INVALID` | `domain/package.go#ParsePackageSignature` |
| R-008 | 验签：对最终 ZIP 原始字节用当前租户 `extension.publisher_keys` 中 `status='active'` 的 Ed25519 公钥逐一 `ed25519.Verify`，任一通过即 `verified` 并记录 `signature_key_id`；无 active 密钥或无匹配 → 422 `EXT_SIGNATURE_INVALID`；已撤销公钥不参与验签 | `app/packages.go#verifyPackageSignature` |
| R-009 | 策略矩阵：`sidecar`/`wasm` 无签名默认 422 `EXT_SIGNATURE_REQUIRED`；`remote` 无签名 `not_required`；任何 runtime 只要提供签名就必须验证通过（`allow_unsigned` 不跳过验签）；`allow_unsigned=true` 且服务端 `EXTENSION_ALLOW_UNSIGNED=true` 时未签名 sidecar/wasm 可安装为 `unsigned`（`signature_key_id=null`），写 `slog.Warn("extension_unsigned_package_accepted")` 与审计 `extension.package.unsigned_installed`（含 `risk`、`operation`）；服务端开关关闭时请求 `allow_unsigned=true` → 400 `EXT_UNSIGNED_NOT_ALLOWED` | `app/packages.go#resolvePackage/verifyPackageSignature/auditUnsigned` |
| R-010 | 来源：`zip_file` 读取允许根内普通文件原始字节；`local_dir` 在允许根内按 R-003 现场确定性打包；`git` 本地路径/`file://` 校验允许根后执行 `git clone --depth 1 [--branch ref] <url> <tmp>/repo`（`exec.CommandContext` 30s 超时、`GIT_TERMINAL_PROMPT=0`；git 不存在/clone 失败/超时 503 `EXT_PACKAGE_SOURCE_UNAVAILABLE`），可选 `subdir` 解析后须在 clone 目录内，再按 R-003 打包；`registry` 读 `EXTENSION_REGISTRY_DIR/index.json`，按 `id` + 可选 `version`（缺省最高 SemVer）定位纯 basename 制品与 `<base>.manifest.json`，存在 `<artifact>.sig` 时作为默认签名；未配置/索引不可读 503，无插件/版本 404 `EXT_PACKAGE_NOT_FOUND`；upload 以 `source_type=zip_file`、`source_ref=upload:<checksum>` 入库 | `app/packages.go#resolvePackage/prepareGit/resolveRegistry/InstallUploadedZip` |
| R-011 | 安装语义：全部校验通过后才写 DB（校验失败不建 installation/版本行）；同租户同 `plugin_id` 不存在 → 新 installation `status=installed`、`source=package:<source_type>`，版本行 `active`，审计 `extension.package.installed`；显式 `granted_capabilities` 必须非空且 ⊆ Manifest capabilities（否则 400），省略取全部 capabilities；已存在且非 `uninstalled`：同版本 409 `CONFLICT_DUPLICATE`，不同版本 409 `CONFLICT_STATE`；已 `uninstalled` 复用同一行重装：清理该 installation 的 KV/Records/OAuth 授权码/令牌，旧 active/previous 版本行归档 `archived`，新增 `active` 行，重置状态/时间戳与 `uninstalled_at=null` | `app/packages.go#installPrepared` |
| R-012 | 升级语义：仅 `installed｜enabled｜disabled` 可升级（否则 409 `CONFLICT_STATE`）；新包 `plugin_id` 必须等于当前 installation 的 `plugin_id`（否则 400 `VALIDATION_FAILED`）；新版本 SemVer 必须严格大于当前（相等 409 `CONFLICT_DUPLICATE`，小于 400 `VALIDATION_FAILED`）；事务内：旧 `previous` → `archived`、旧 `active` → `previous`（若无 active 历史行则以当前 installation 快照补一条 `manifest` 来源 previous 行）、新包插入 `active`；installation 更新 version/manifest/runtime_type/capabilities/data_disposition/name/source；同一事务内按目标状态同步扩展 Webhook 订阅与 Slot session（§5.1）；升级失败事务回滚 installation/版本/订阅/session 完全不变；任何成功升级撤销该 installation 全部未撤销令牌；审计 `extension.upgraded`（含 from/to version、checksum、signature_status、from/to status、granted_explicit、revoked_tokens 及同步结果字段等）；unsigned 另写 `extension.package.unsigned_installed`（`operation=upgrade`） | `app/packages.go#Upgrade`、`#syncPackageWebhookStateTx` |
| R-013 | 升级授权规则：显式 `granted_capabilities`（非空且 ⊆ 新 capabilities，否则 400）视为管理员确认新权限 → `granted=请求值`、状态保持；未显式且新 capabilities ⊆ 旧 `granted_capabilities` → `granted` 与状态保持；否则不得静默扩权：`granted = 旧 granted ∩ 新 capabilities`，状态降为 `installed`（`enabled_at`/`disabled_at` 置 NULL）；状态结果决定 Webhook 同步分支（`enabled` 同步订阅，`installed`/`disabled` 停用并撤销 slot session，见 §5.1） | `app/packages.go#Upgrade` |
| R-014 | 回滚语义：仅 `installed｜enabled｜disabled` 可回滚（否则 409 `CONFLICT_STATE`）；须存在 `previous` 版本行，否则 409 `CONFLICT_NO_PREVIOUS_VERSION`；除目标外的旧 previous 归档，当前 active → previous，目标 previous → active（连续回滚在两版本间交替）；installation 恢复目标快照（name/version/runtime_type/manifest/capabilities/granted_capabilities/data_disposition/source/manifest 来源恢复 `source=manifest`）；同一事务内按结果状态同步扩展 Webhook 订阅与 Slot session（§5.1）；撤销全部未撤销令牌；审计 `extension.rolled_back`；授权规则同 R-013（无显式时 `granted=旧 granted ∩ 目标 capabilities`，目标 capabilities 不全属于旧 granted 时状态降 `installed`；显式 granted 须非空且 ⊆ 目标 capabilities，状态保持） | `app/packages.go#Rollback`、`#syncPackageWebhookStateTx` |
| R-015 | 版本状态机：`active`（当前生效）→ 升级/重装时变 `previous`；`previous` → 下次升级/重装或回滚到更早版本时变 `archived`，回滚到它时变 `active`；`archived` 终态只读。每个 installation 至多一个 `active`（部分唯一索引兜底）与至多一个 `previous`（事务保证）。W6 卸载保留版本历史不变；卸载后重装由 R-011 归档旧行并新增 active | migration 000019、`app/packages.go` |
| R-016 | 信任公钥：`name` 1..100 字符；`public_key_pem` 必须为单一 `PUBLIC KEY` PKIX PEM 块且解析为 Ed25519 公钥、无尾随数据；保存规范化 PEM 与 SHA-256(DER) 小写 hex 指纹；同租户重名或重复指纹 409 `CONFLICT_DUPLICATE`；列表按 `created_at DESC, id DESC` 分页；撤销置 `status=revoked` + `revoked_at=now()`，重复撤销幂等返回原记录且不重复写审计；租户隔离（跨租户 keyId 404 / 不可见 / 不可验签）；审计 `extension.publisher_key.created/revoked`（resource_type `extension_publisher_key`） | `app/packages.go#CreatePublisherKey/ListPublisherKeys/RevokePublisherKey` |
| R-017 | 幂等：全部写端点（安装/上传/升级/回滚/创建公钥/撤销公钥）要求 `Idempotency-Key` 并走 `platform.idempotency_keys`；同键不同请求 409 `CONFLICT_IDEMPOTENCY`；缺失 400 `VALIDATION_REQUIRED_FIELD`；严格 JSON 解码未知字段 400 `VALIDATION_FAILED`；rollback 允许空 body | `http/packages.go`、`platform/httpx` |
| R-018 | 兼容与安全边界：git ref 不得以 `-` 开头避免选项注入；subdir 必须干净相对路径且解析后不逃出 clone 目录；Registry artifact 必须为纯 basename（拒绝 `/`、`\`、`.`、`..`）；签名仅在临时目录解压校验，不把未验证包写入持久区；响应不包含私钥/令牌/manifest 原文 | `domain/package.go`、`app/packages.go` |
| R-019 | 升级/回滚与 Webhook / Slot session 同步（W22）：与 installation/版本/令牌更新同一事务执行；按结果状态 `enabled` 走订阅同步，`installed`/`disabled` 走停用订阅 + 取消未完成投递 + 撤销未撤销 slot session；新 manifest 无 `webhooks[]` 时即使保持 `enabled` 也停用全部旧订阅；`adminUi[]` 增删/变化不影响 enabled 目标下已签发 slot session 的 TTL 语义（仅 `installed`/`disabled` 结果撤销）；任一步失败整体回滚；详细语义与 secret 轮换见 §5.1 | `app/packages.go#syncPackageWebhookStateTx`、`app/webhooks.go` |

### 5.1 与 Webhook 订阅 / Slot session 的同步（W22）

`PackageService.Upgrade` / `Rollback` 在**同一数据库事务**内（installation 行、版本行与令牌更新之后，审计写入之前）调用 `syncPackageWebhookStateTx`，按**结果状态**（`newStatus` / `updated.Status`，已包含能力授权收紧后的降级结果）同步 W13 的扩展 Webhook 订阅与 Admin Slot session。任一步失败返回错误并回滚整个事务，installation、版本行、令牌、订阅、投递与会话均不发生部分更新。

| 目标结果状态 | Webhook 订阅 | 未完成投递（pending/retrying） | Admin Slot session |
|---|---|---|---|
| `enabled` | 与 enable 语义一致：调用 `syncExtensionWebhooksTx`，按当前 manifest `webhooks[]` 为每个 topic 复用已有同 topic 订阅行或新建（`source='extension'`、绑定 `installation_id`/`plugin_id`、`event_types=ARRAY[topic]`、`url=TrimRight(runtime.entry,"/")+path`、`active=TRUE`），并**逐 topic 轮换 secret**；未在当前 manifest 声明的历史订阅置 `active=FALSE`；非 remote 或未声明 `webhooks[]` 时停用该 installation 全部扩展订阅并取消未完成投递 | 若 manifest 仍声明 webhooks，仅停用不在新 manifest 中的历史订阅（沿用 enable 语义，不额外取消其历史投递；Dispatcher 过滤 inactive 订阅）；若未声明 webhooks/非 remote，则随停用置 dead（`last_error='subscription_disabled'`） | **不撤销**；已签发 session 仍按 TTL 300s 到期（即使 manifest 不再声明 `adminUi[]` 或 slot 列表变化，也不提前撤销） |
| `installed`（如能力扩大未显式授权降级）或 `disabled` | 调用 `deactivateExtensionWebhooksTx`：该 installation 全部扩展订阅 `active=FALSE` | 该 installation 订阅下 `pending`/`retrying` 投递全部置 `dead`（`last_error='subscription_disabled'`、`next_attempt_at=NULL`），重新启用后不补投 | 调用 `revokeSlotSessionsTx`：该 installation 尚未撤销的 session 全部置 `revoked_at=now()` |

补充规则：

- **升级 secret 轮换**：与 W6/W13 enable 保持一致——升级成功且结果状态为 `enabled` 时按新 manifest 重新同步订阅，每个声明的 topic 均生成新的随机 secret（轮换），即使 URL 与 topic 未变化也不复用旧 secret；结果状态为 `installed`/`disabled` 时不生成新 secret，仅停用并保留旧行供历史审计。
- **回滚语义**：回滚结果的 `enabled` 分支同样按目标 manifest 同步订阅并轮换 secret；`installed`/`disabled` 分支停用订阅、取消未完成投递并撤销未撤销 slot session。版本行本身不持久化 installation 状态，因此「目标快照状态」以回滚授权规则计算出的结果状态 `updated.Status` 为准（如当前 `enabled` 且目标 capabilities 不全属于旧 granted 且未显式授权时，结果为 `installed`，走停用/撤销分支）。
- **Install 保持现状**：包管理安装（含卸载后重装）结果状态为 `installed`，不会创建 Webhook 订阅；启用时由 W6 `Enable` → `syncExtensionWebhooksTx` 按 manifest 创建。
- **审计扩展字段**：`extension.upgraded` / `extension.rolled_back` 保留既有字段，新增 `webhook_subscriptions`（`enabled` 分支同步出的订阅数）与 `deactivated_webhooks` / `cancelled_deliveries` / `revoked_slot_sessions`（非 `enabled` 分支计数）；字段命名与 W13 `extension.enabled` / `extension.disabled` / `extension.uninstalled` 一致。

### 5.2 Market 在线来源 `source_type=market`（W37 / M5-03，RFC-2027-008）

> 本节为 W37 最小增量：R-001 的 `source_type` 枚举扩展为 `local_dir｜zip_file｜git｜registry｜market`（`manifest` 仅历史快照行），其余全部安装/升级/签名/幂等/审计规则沿用 §5（R-002..R-019）。完整流程、列表代理与主题市场安装见 `docs/spec/features/market-integration.md`。

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-020 | 请求字段：`source_type=market` 时 `market_listing_id` 必填（UUID）、`market_version` 可选（SemVer）；`path`/`url`/`ref`/`subdir`/`id`/`version` 不得出现；`market_listing_id`/`market_version` 亦不得用于其它 `source_type`（400 `VALIDATION_FAILED` 带 details） | `domain/package.go#ValidatePackageRequest` |
| R-021 | 解析与下载（事务外）：Market 未配置（`MARKET_BASE_URL` 为空）/不可达/超时/5xx → 503 `MARKET_UNAVAILABLE`；listing 须 `type=plugin`，版本须已发布；`market_version` 省略时在已发布版本中选 `compat_range` 满足当前核心版本（`CurrentCoreVersion="1.0.0"`）的最高 SemVer；listing/版本缺失/类型不符/无兼容版本 → 404 `MARKET_LISTING_NOT_FOUND`；下载上限 `MARKET_MAX_ARTIFACT_BYTES`（默认 16 MiB，超限 400 `EXT_PACKAGE_INVALID`） | `app/packages.go#resolveMarket/selectLatestCompatibleMarketVersion`、`marketclient` |
| R-022 | checksum 三重校验：`X-Market-Checksum` 必须存在且为 `sha256:<64 hex>`、等于下载字节 sha256、并等于版本元数据 `checksum`；不符 → 400 `EXT_PACKAGE_CHECKSUM_MISMATCH`，不写任何本地状态 | `marketclient.VerifyArtifact` |
| R-023 | 签名：请求体 `signature` 优先，否则取 Market 版本元数据 `signature`；之后沿用 R-007..R-009（sidecar/wasm 需租户 active 公钥 Ed25519 验签通过，否则 422 `EXT_SIGNATURE_REQUIRED`/`EXT_SIGNATURE_INVALID`；remote `not_required`；`allow_unsigned` 规则不变） | `app/packages.go#resolvePackage/verifyPackageSignature` |
| R-024 | 归属与入库：解包后 `manifest.id` 必须等于 listing `identifier`、`manifest.version` 等于解析版本（否则 400 `EXT_PACKAGE_INVALID`）；`source_ref=<listing_id>@<version>#<下载字节 sha256>`；版本行 `source_type='market'`（迁移 `20270101000022_extension_market_source.sql` 放开 CHECK）；`installation.source='package:market'`；安装/升级审计沿用既有 action（after 含 `source_type`/`source_ref`） | `app/packages.go`、migration 000022 |
| R-025 | 幂等与事务：先只读幂等回放（`httpx.ReplayIdempotent`），再事务外 `Resolve`（Market HTTP + checksum），最后 `httpx.RunIdempotent` 事务内 `InstallPrepared`/`UpgradePrepared`；失败不写幂等记录；同键同请求回放并带 `Idempotency-Replayed: true`；同键不同请求 409 `CONFLICT_IDEMPOTENCY`。Install 与 Upgrade 均支持 `source_type=market` | `http/packages.go#runMarketPackageWrite` |
| R-026 | 降级/回退：Market 不可用不影响 R-010 的本地来源与上传；Market 故障期间本地 `zip_file`/上传安装仍 201（`source=package:zip_file`） | `tests/integration/market_integration_test.go` |

## 6. 状态机与生命周期

版本行状态（`extension.installation_versions.status`）：

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| （无） | 包安装/上传成功（新安装或卸载后重装） | `active` | 新 installation 或复用已卸载行；旧 active/previous（重装时）→ `archived`；审计 `extension.package.installed` |
| `active` | 升级成功 | `previous` | 新包行插入 `active`；撤销全部令牌；审计 `extension.upgraded` |
| `previous` | 升级成功 | `archived` | 旧 previous 全部归档 |
| `previous` | 回滚成功（选为最近 previous） | `active` | 当前 active → `previous`；撤销全部令牌；审计 `extension.rolled_back` |
| `active` | 回滚成功（被替换） | `previous` | 与目标 previous 交换（连续回滚可交替） |
| `previous` | 回滚到更早 previous / 重装 | `archived` | 保留只读历史 |
| `archived` | — | `archived` | 终态只读 |

Installation 状态与包管理交互：

| 当前状态 | 升级/回滚/重装 | 结果 |
|---|---|---|
| `installed` | 升级成功（能力不扩/显式授权） | 保持 `installed` |
| `installed` | 升级成功（未显式且能力扩大） | 仍 `installed`，`granted=交集` |
| `enabled` | 升级成功（能力不扩或显式授权） | 保持 `enabled`；全部令牌先撤销，需重新 OAuth 授权；同一事务按新 manifest 同步 Webhook 订阅（新增/更新/停用多余、轮换 secret）；不再声明 webhooks 时停用全部旧订阅；slot session 按 TTL 保留 |
| `enabled` | 升级/回滚成功（目标含未授权新 scope 且未显式授权） | 降为 `installed`（清空 enabled_at/disabled_at），`granted=交集`，令牌全撤销；同一事务停用全部扩展 Webhook 订阅、pending/retrying 投递置 dead、撤销未撤销 slot session |
| `disabled` | 升级成功（能力不扩或显式授权） | 保持 `disabled`；令牌全撤销；同一事务停用 Webhook 订阅、取消未完成投递并撤销 slot session |
| `disabled` | 升级/回滚成功（未授权新 scope） | 降为 `installed`；同一事务停用 Webhook 订阅、取消未完成投递并撤销 slot session |
| `enabled` | 回滚成功（结果状态 `enabled`） | 保持 `enabled`；令牌全撤销；按目标 manifest 同步订阅并轮换 secret；slot session 按 TTL 保留 |
| `installed` / `disabled` | 升级/回滚成功（结果状态非 `enabled`） | 保持或降为 `installed`/`disabled`；停用扩展 Webhook 订阅并撤销 slot session（已停用/已撤销则幂等） |
| `uninstalled` | 升级/回滚 | 409 `CONFLICT_STATE` |
| `uninstalled` | 同 `plugin_id` 包安装 | 复用行重装为 `installed`，清空旧 KV/Records/OAuth 码/令牌；版本历史旧 active/previous 归档 + 新 active |
| 任意非 `upgrading` | W6 `DELETE` 卸载 | `uninstalled`；版本历史保留不变；由 W6 处理令牌/授权码/数据 disposition |

## 7. 数据模型

- 新增实体（`extension` schema，迁移 `niceshoply/api/migrations/20270101000019_extension_packages.sql`，`-- owner: extension`，`-- spec: REQ-NICESHOPLY-053, REQ-NICESHOPLY-055, ADR-012, ADR-013`）：
  - `extension.installation_versions`：`tenant_id UUID NOT NULL`、`id UUID NOT NULL`、`installation_id UUID NOT NULL`、`plugin_id TEXT NOT NULL`、`version TEXT NOT NULL`、`manifest JSONB NOT NULL`、`runtime_type TEXT NOT NULL CHECK (remote|sidecar|wasm)`、`checksum TEXT NULL`（`sha256:<hex>`；`manifest` 直装回滚快照为 NULL）、`signature_status TEXT NOT NULL DEFAULT 'none' CHECK (verified|unsigned|not_required|none)`、`signature_key_id UUID NULL`、`source_type TEXT NOT NULL CHECK (local_dir|zip_file|git|registry|manifest)`、`source_ref TEXT NULL`、`status TEXT NOT NULL CHECK (active|previous|archived)`、`created_by UUID NULL`、`created_at TIMESTAMPTZ NOT NULL DEFAULT now()`；PK `(tenant_id, id)`；索引 `installation_versions_tenant_installation_idx (tenant_id, installation_id, created_at DESC, id DESC)`；唯一部分索引 `installation_versions_one_active_idx (tenant_id, installation_id) WHERE status = 'active'`。
  - `extension.publisher_keys`：`tenant_id UUID NOT NULL`、`id UUID NOT NULL`、`name TEXT NOT NULL`、`algorithm TEXT NOT NULL DEFAULT 'Ed25519' CHECK (algorithm = 'Ed25519')`、`public_key_pem TEXT NOT NULL`、`fingerprint TEXT NOT NULL`、`status TEXT NOT NULL DEFAULT 'active' CHECK (active|revoked)`、`created_by UUID NULL`、`created_at TIMESTAMPTZ NOT NULL DEFAULT now()`、`revoked_at TIMESTAMPTZ NULL`；PK `(tenant_id, id)`；`UNIQUE (tenant_id, name)`、`UNIQUE (tenant_id, fingerprint)`；索引 `publisher_keys_tenant_status_idx (tenant_id, status, created_at DESC, id DESC)`。
- 数据所有权/模块归属：`extension` schema，归 extension 模块；全部业务表含 `tenant_id`，唯一约束首列 `tenant_id`（ADR-012）；无跨 schema 外键、无业务 DML。
- 迁移/兼容要求：新增表不与既有 `extension.installations` 等 5 表冲突；`-- +goose Down` 仅删除新增两表；W6 既有安装（无版本行）在首次升级/回滚时由应用层补快照行（source_type=manifest），兼容既有数据。
- 审计/保留/隐私：审计复用 `platform.audit_logs`；版本历史与公钥撤销记录长期保留（`archived`/`revoked` 不删除）；公钥为公开信息，不存私钥，不记录令牌明文。
- 扩展数据是否走 Extension Data API：是（包内业务数据不直接建表；版本表仅存 Manifest 快照与校验元数据）。
- Feature Flag：未新增 feature flag；改用环境配置 `EXTENSION_REGISTRY_DIR`、`EXTENSION_SOURCE_ROOTS`、`EXTENSION_ALLOW_UNSIGNED`（`config.go` 追加字段；`docs/spec/flags.md` 不适用）。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | `POST /api/admin/v1/extension-packages` | admin v1（RFC-2027-005） | 来源安装；`extensions:install`；`Idempotency-Key`；201 `ExtensionPackageResult` |
| API | `POST /api/admin/v1/extension-packages/upload` | admin v1（RFC-2027-005） | multipart 上传 ZIP（`file`/`signature`/`allow_unsigned`）；`extensions:install`；`Idempotency-Key`；201 `ExtensionPackageResult` |
| API | `POST /api/admin/v1/extensions/{installationId}/upgrade` | admin v1（RFC-2027-005） | 升级；`extensions:install`；`Idempotency-Key`；200 `ExtensionPackageResult` |
| API | `POST /api/admin/v1/extensions/{installationId}/rollback` | admin v1（RFC-2027-005） | 回滚到最近 previous（可选 `{granted_capabilities}`，空 body 允许）；`extensions:install`；`Idempotency-Key`；200 `ExtensionPackageResult` |
| API | `GET /api/admin/v1/extensions/{installationId}/versions` | admin v1（RFC-2027-005） | 版本历史；`extensions:manage`；`limit`/`cursor` 分页 |
| API | `GET /api/admin/v1/extension-publisher-keys` | admin v1（RFC-2027-005） | 信任公钥列表；`extensions:manage`；分页 |
| API | `POST /api/admin/v1/extension-publisher-keys` | admin v1（RFC-2027-005） | 创建信任公钥；`extensions:install`；`Idempotency-Key`；201 |
| API | `DELETE /api/admin/v1/extension-publisher-keys/{keyId}` | admin v1（RFC-2027-005） | 撤销信任公钥（幂等 200）；`extensions:install`；`Idempotency-Key` |
| Event | — | — | 无新增事件 |
| Webhook | — | — | 无新增 webhook 类型 |

错误码：`VALIDATION_FAILED`(400)、`VALIDATION_REQUIRED_FIELD`(400)、`VALIDATION_INVALID_FORMAT`(400)、`EXT_PACKAGE_INVALID`(400)、`EXT_PACKAGE_SOURCE_INVALID`(400)、`EXT_UNSIGNED_NOT_ALLOWED`(400)、`EXT_PACKAGE_CHECKSUM_MISMATCH`(400)、`AUTH_UNAUTHENTICATED`(401)、`AUTH_FORBIDDEN`(403)、`NOT_FOUND`(404)、`EXT_PACKAGE_NOT_FOUND`(404)、`CONFLICT_DUPLICATE`(409)、`CONFLICT_STATE`(409)、`CONFLICT_NO_PREVIOUS_VERSION`(409)、`CONFLICT_IDEMPOTENCY`(409)、`EXT_SIGNATURE_REQUIRED`(422)、`EXT_SIGNATURE_INVALID`(422)、`EXT_PACKAGE_SOURCE_UNAVAILABLE`(503)。

## 9. 边界与失败处理

- 幂等/并发：写操作走 `platform.idempotency_keys`（指纹含来源参数/签名/上传内容 checksum/显式授权），同键不同请求 409 `CONFLICT_IDEMPOTENCY`；升级/回滚在事务内 `FOR UPDATE` 锁定 installation 行，版本切换、令牌撤销、Webhook 订阅同步/停用、未完成投递取消与 slot session 撤销在同一事务内完成；部分唯一索引防双 active。
- 超时/重试/补偿/对账：git clone `context.WithTimeout` 30 秒并禁用交互；超时/失败映射 503 `EXT_PACKAGE_SOURCE_UNAVAILABLE` 并记录告警；包校验失败无持久副作用；升级/回滚事务失败完整回滚（installation/版本历史/令牌/订阅/投递/session/审计均不落地）。无后台补偿任务。
- 降级（可选系统不可用时）：Market 不可达不影响本地 `local_dir`/`zip_file`/`git`/`registry` 安装；Registry 未配置或不可读返回明确 503；git 不存在返回 503 不伪造成功；不依赖 Redis/对象存储/Webhook。
- 安全/越权/输入校验：所有本地来源（含 git 本地/file://）限制在 `EXTENSION_SOURCE_ROOTS` 内（符号链接解析 + `filepath.Rel`）；ZIP 条目数/单文件/总解压大小/路径/符号链接/重名/大小写冲突校验；未知请求字段严格解码拒绝；跨租户 404；未授权权限 403；`allow_unsigned` 必须服务端显式开启并写风险审计/告警。
- 依赖系统故障：PostgreSQL 错误原样回传；审计写入失败使事务失败回滚（保证写操作与审计原子）；git/文件系统不可读返回 503 或 400 明确错误码。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态（known_failure/passing） |
|---|---|---|---|---|---|
| UC-EXT-030 | 合法目录（含需排除目录）与恶意 ZIP/非法来源请求 | 调用确定性打包与来源/路径/ZIP 安全校验 | 打包字节两次一致且 checksum 等于 plugin-kit 夹具；符号链接/恶意条目/越界路径被拒 | `niceshoply/api/internal/extension/domain/package_test.go#TestPackDirectoryPluginKitCompatible` 等 | passing |
| UC-EXT-031 | 租户已注册发布者公钥 | POST `/api/admin/v1/extension-packages` 安装已签名 sidecar ZIP，再次安装同版本 | 201 result verified + 版本 active + DB 更新；重复 409 CONFLICT_DUPLICATE | `niceshoply/api/tests/integration/extension_packages_test.go#TestExtensionPackageZipInstallAndSignature` | passing |
| UC-EXT-032 | 服务端 allow_unsigned 关闭/开启两个实例；存在有效/撤销/未注册公钥 | 分别提交未签名、篡改、未注册/撤销签名、remote 无签名/坏签名及 allow_unsigned 请求 | 按策略返回 201 verified/unsigned/not_required 或 422/400，unsigned 写审计与告警 | `niceshoply/api/tests/integration/extension_packages_test.go#TestExtensionPackageSignaturePolicy` | passing |
| UC-EXT-033 | Ed25519 密钥对与 `.sig` JSON/裸 base64/PEM | 解析并验签正常/篡改/错 key/算法不符/checksum 不符/私钥 PEM | 合法通过，非法全部拒绝；PKIX PEM 指纹正确 | `niceshoply/api/internal/extension/domain/package_test.go#TestPackageSignatureParseAndVerify`、`#TestParsePublisherKeyPEM` | passing |
| UC-EXT-034 | 配置允许根、Registry 目录与上传 | 提交 local_dir（含签名/未签名/越界）、Registry（最新版/缺版本/坏 checksum/未配置）、multipart 上传 | 合法 201 且 checksum/签名状态正确，非法按错误码拒绝 | `niceshoply/api/tests/integration/extension_packages_test.go#TestExtensionPackageLocalRegistryUploadSources` | passing |
| UC-EXT-035 | 本地 git 仓库含 main/release/tag 与子目录 | 提交 git 来源（本地路径/`file://`、ref 分支/tag、subdir）及非允许根/subdir 遍历/不存在 ref | 合法安装 201 且版本正确；越界 400；不存在 ref 503 | `niceshoply/api/tests/integration/extension_packages_test.go#TestExtensionPackageGitSource` | passing |
| UC-EXT-036 | 已安装并启用 v1、已发令牌 | 升级 v2（同能力、能力扩大未授权、显式授权、非法 granted、降级、跨插件） | 同能力保持 enabled 但旧令牌 401、新令牌可用；扩大未授权降 installed+交集；显式授权保持 enabled；非法 400 | `niceshoply/api/tests/integration/extension_packages_test.go#TestExtensionPackageUpgradeAndGrantedCapabilities` | passing |
| UC-EXT-037 | 已安装 v1 或已升级 v2 | 回滚（无 previous、正常、连续交替、权限扩大不扩权）与坏签名/跨插件升级 | 回滚恢复版本/manifest/能力并撤销令牌；无 previous 409；连续回滚交替；失败升级原子不变 | `niceshoply/api/tests/integration/extension_packages_test.go#TestExtensionPackageRollbackAndAtomicity` | passing |
| UC-EXT-038 | 管理员/受限管理员/租户 B；已安装并升级的扩展 | 信任公钥 CRUD/权限/审计/租户隔离；W6 卸载后重装同版本 | 权限 403/401；重名/指纹 409；撤销幂等；跨租户不可见/404/不可验签；卸载保留历史，重装归档旧行并仅一 active | `niceshoply/api/tests/integration/extension_packages_test.go#TestExtensionPackagePublisherKeysIsolationAndReinstall` | passing |
| UC-EXT-039 | remote 扩展包管理安装 v1（`order.paid→/webhooks/v1` + adminUi）并启用；租户 B 有同构扩展与 session | 升级 v2（显式授权，webhooks 变更）→ 升级 v3（能力扩大未授权降 installed）→ 重新启用 → 回滚 v2 → 回滚 v3；另测升级/回滚到无 webhooks、无 adminUi 的 enabled 版本 | v2 订阅更新 url/轮换 secret 且新 path 收到合法投递；v3 降级时订阅全 inactive、pending/retrying 投递 dead(`subscription_disabled`)、slot session 撤销；重新启用按 v3 manifest 重建并轮换 secret；回滚 v2 恢复订阅；目标非 enabled/无 webhooks 停用订阅，enabled 无 webhooks 不撤销已有 session；租户 B 不受影响 | `niceshoply/api/tests/integration/extension_packages_webhooks_test.go#TestExtensionPackageUpgradeRollbackWebhookSlotSync`、`#TestExtensionPackageUpgradeRollbackNoWebhooks` | passing |

## 11. 测试与证据

- 单元测试：`niceshoply/api/internal/extension/domain/package_test.go` 7 个顶层用例（打包/排除/排序/固定时间戳、symlink 拒绝、签名解析与验签、Ed25519 PEM、来源请求与允许根、ZIP 安全解包、SemVer/公钥名）；含 plugin-kit 实际产出夹具固定 checksum `sha256:0ff5dd02b1bdf53970cdd6c04621c303ce0cfe09332426941808475961c13d16`。
- 集成/契约/E2E：`niceshoply/api/tests/integration/extension_packages_test.go` 7 个顶层用例（ZIP 签名安装、签名策略、local_dir/Registry/上传、git、升级/授权、回滚/原子、公钥隔离/重装），使用 `env` harness 共享 DB，并按需复制 `config.Config` + `server.New` + `httptest.NewServer` 构造带 `ExtensionSourceRoots`/`ExtensionRegistryDir`/`ExtensionAllowUnsigned` 的测试服务；git 夹具在 `t.TempDir()` 内 `git init/commit`。
- W22 集成/契约/E2E：`niceshoply/api/tests/integration/extension_packages_webhooks_test.go` 2 个顶层用例（`TestExtensionPackageUpgradeRollbackWebhookSlotSync`、`TestExtensionPackageUpgradeRollbackNoWebhooks`），覆盖升级/回滚订阅同步、secret 轮换、新 path 实际投递、未完成投递 dead、slot session 撤销/保留、无 webhooks/无 adminUi 及租户隔离。
- Parity fixture：确定性打包与 plugin-kit `Package` 字节级一致由固定夹具 checksum 守护（`TestPackDirectoryPluginKitCompatible`）；`.sig` JSON、`<artifact>.manifest.json`、`index.json` 字段与 plugin-kit `internal/artifact` 对齐。
- 安全/性能/可访问性：安全负例覆盖路径逃逸/前缀绕过/symlink 逃逸/ZIP 恶意条目/未授权签名/已撤销密钥/跨租户；无前端界面。
- 手动验证（如有）：无。
- 命令：`verify-api.ps1 -Database niceshoply_w14 -Integration`（W14）、`verify-api.ps1 -Database niceshoply_w22 -Integration`（W22）、`verify-arch.ps1`、`gofmt -l .`。

## 12. 指标与告警

- 业务指标：暂无新增指标。
- 技术指标：复用既有 HTTP 指标/访问日志；git clone 失败/超时与 unsigned 安装 `slog.Warn`。
- 审计日志：`extension.package.installed`、`extension.package.unsigned_installed`、`extension.upgraded`、`extension.rolled_back`、`extension.publisher_key.created`、`extension.publisher_key.revoked`。
- 告警条件：`extension_package_git_unavailable`/`extension_package_git_clone_failed`/`extension_unsigned_package_accepted` 日志出现频次可接运维告警；`EXT_PACKAGE_SOURCE_UNAVAILABLE` 比例。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| ~~与 W13 Webhook 订阅在升级/回滚后的订阅同步/停用集成~~（W22 已补齐，见 §5.1 与 UC-EXT-039） | W22 / lead | 已完成 |
| Admin UI 扩展包上传/版本历史/信任公钥管理界面 | lead 安排前端波次 | M2 后续 |
| `deploy/.env.example` 与生产配置补充 3 个 env 变量 | lead | 合并时 |
| 升级能力扩大未显式授权后缺少独立重新授权端点（可通过更高版本升级显式授权） | lead | 后续波次 |
| Registry 远端 HTTP 拉取与索引签名（仅本地目录 Registry v0.1） | lead | 后续波次 |
