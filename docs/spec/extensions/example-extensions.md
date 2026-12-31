# 示例扩展：remote-notify（Remote App）与 sidecar-fee（Sidecar）

> 状态：W19 交付（M2-06 示例扩展与隔离测试）。
> 需求 ID：`REQ-NICESHOPLY-052`（Webhook 投递）、`REQ-NICESHOPLY-053`（扩展宿主与插件生态）、`REQ-NICESHOPLY-055`（包管理与签名）、`REQ-NICESHOPLY-060`（扩展数据 API）。
> 关联：`extension-host.md`、`extension-webhooks-slots.md`、`package-management.md`、`sidecar-supervisor.md`、`wasm-host.md`（W18）。

## 1. 背景与目标

仓库此前只有 `niceshoply-plugin-kit/templates/*` 模板，没有**可运行、可安装**的真实示例扩展。本规格对应两个真实示例：

| 示例 | 目录 | 运行时 | 用途 |
| --- | --- | --- | --- |
| A. `remote-notify` | `niceshoply/api/examples/extensions/remote-notify/` | `remote` | 通知/Webhook 渠道：接收 `order.paid`（验签 + 去重），转发下游，并把已处理事件写入扩展 KV 与 `notification_log` Records |
| B. `sidecar-fee` | `niceshoply/api/examples/extensions/sidecar-fee/` | `sidecar` | 费用函数：纯标准库实现 Sidecar RPC v1，`checkout.fee` 对小额订单加收 200（最小货币单位） |

两个示例只依赖 Go 标准库，不 import `niceshoply/api/internal/**` 的非标准库代码（示例代码侧），可作为第三方开发者的最小可运行参考；集成测试直接用**真实示例代码**跑通「包管理安装 → 启用自动订阅 → 投递验签/去重 → KV/Records」与「编译真实示例二进制 → Supervisor 监管 → Hook 调用/故障隔离」。

## 2. 示例 A：`remote-notify`

### 2.1 目录结构

```
niceshoply/api/examples/extensions/remote-notify/
├── plugin.json              # 合法 Remote Manifest（id=com.example.remote-notify, version=1.0.0）
├── main.go                  # 可执行入口：读取 env 启动 handler，slog JSON 日志，SIGINT/SIGTERM 优雅退出
├── README.md                # 原理、运行、安装、OAuth、Webhook、KV/Records、限制
└── handler/
    ├── handler.go           # 可导入包 niceshoply/api/examples/extensions/remote-notify/handler
    └── handler_test.go      # 13 组单测（验签/重放/转发/并发/KV+Records 降级/secret 轮换）
```

### 2.2 Manifest 要点（`plugin.json`）

- `id: com.example.remote-notify`，`version: 1.0.0`，`compatibility: {"niceshoply": ">=1.0.0 <2.0.0", "pluginApi": "1"}`。
- `runtime: {type: "remote", entry: "https://remote-notify.example.com/", timeoutMs: 5000}`。
- `oauth: {authorizeUrl, tokenUrl, scopes: ["storage:kv","storage:records","webhooks:subscribe"]}`。
- `capabilities: ["storage:kv","storage:records","webhooks:subscribe"]`。
- `webhooks: [{topic: "order.paid", eventVersion: "1", path: "/webhooks/order-paid"}]`（订阅 URL = `TrimRight(entry, "/") + path`）。
- `data: {kv: true, disposition: "delete", records: [{collection: "notification_log", schema: {event_id, event_type, order_id, sent_at}}]}`；schema 为 `additionalProperties: false`，`event_id/event_type/sent_at` 非空字符串，`order_id` 字符串。

> 实际部署时把 `runtime.entry`、`oauth.authorizeUrl`、`oauth.tokenUrl` 替换为真实 HTTPS 地址（`entry` 必须以 `/` 结尾或依赖平台 `TrimRight` 拼接）。

### 2.3 handler 行为（`handler.Config` + `New(cfg) http.Handler`）

`Config` 字段：`WebhookSecret`/`WebhookSecretFunc`、`AccessToken`/`AccessTokenFunc`、`PlatformAPIBase`、`KVBase`、`RecordsBase`、`NotifyURL`、`Logger`、`HTTPClient`、`Now`、`MaxBodyBytes`。`New` 返回 `http.Handler`；`NewHandler` 返回 `*Handler`（额外提供 `Sent()`、`DuplicateCount()` 观测方法供测试/嵌入使用）。

| 路由 | 行为 |
| --- | --- |
| `GET /healthz` | 200 `{"status":"ok"}`；非 GET → 405 |
| `POST /webhooks/order-paid` | 平台 Webhook 接收（见下） |

验签与处理规则（全部用标准库实现，不依赖平台内部包）：

1. **必需头**：`X-NiceShoply-Event-Id`、`X-NiceShoply-Delivery-Id`、`X-NiceShoply-Timestamp`、`X-NiceShoply-Signature`、`X-NiceShoply-Event-Type`。任一缺失 → **401** `missing_headers`；时间戳非整数 → 401 `invalid_timestamp`。
2. **签名**：`v1=<hex(HMAC-SHA256(secret, "{ts}." + raw_body))>`，`hmac.Equal` 常数时间比较，支持逗号分隔多签名；时间戳与本地时钟偏差超过 **±300 秒** → 401 `invalid_signature`；secret 未配置 → 401 `secret_not_configured`。
3. **载荷校验**：body 必须是 JSON 事件信封对象；信封 `id`/`type` 若存在必须与请求头一致，否则 **400**（`event_id_mismatch` / `event_type_mismatch` / `invalid_payload`）。`order_id` 取 `data.order_id`（兼容 `data.orderId`）。
4. **幂等去重**：同 `X-NiceShoply-Event-Id` 或同 `X-NiceShoply-Delivery-Id` 已受理/处理中 → **409** `duplicate_delivery`（先预占后处理，失败释放预占允许平台重试）。
5. **下游转发**（可选 `NotifyURL`）：POST JSON `{notification, event_id, event_type, order_id, delivery_id, sent_at, event}`；非 2xx/网络错误 → **502** `notify_failed` 并释放去重预占（平台按重试策略重投）。
6. **持久化**（可选）：配置了 `PlatformAPIBase`（或 `KVBase`/`RecordsBase`）且 `AccessToken` 非空时：
   - KV：`PUT {kvBase}/processed:<eventID>`，`Authorization: Bearer <access token>`，`Idempotency-Key: remote-notify-kv-<eventID>`，body `{"value":{event_id,event_type,order_id,delivery_id,sent_at}}`；
   - Records：`POST {recordsBase}/notification_log`，同样的 Bearer 与 `Idempotency-Key: remote-notify-rec-<eventID>`，body `{"data":{event_id,event_type,order_id,sent_at}}`（与 Manifest schema 一致）。
   - 任一步失败只记录 **warn**（`kv_write_failed` / `record_write_failed`）并降级为内存去重，仍返回 200（响应中 `kv_persisted` / `record_persisted` 为 `false`）；未配置时构造期记录 `kv_persistence_disabled` warn。
7. **成功**：写 JSON 日志 `notification_sent`（字段 `event_id`/`event_type`/`order_id`/`delivery_id`/`sent_at`/`kv_persisted`/`record_persisted`，`main.go` 使用 `slog.JSONHandler`），返回 200 `{"status":"ok","notification":"notification_sent",...}`。
8. **并发与健壮性**：去重表、通知记录均由互斥锁保护；`ServeHTTP` 兜底 `recover` 返回 500 而不 panic。

> **KV key 说明**：平台 `domain.ValidateKVKey` 只允许 `[A-Za-z0-9_.:-]`（不允许 `/`），因此示例记录的 KV 键为 `processed:<eventID>`（`handler.ProcessedKVKey(eventID)`），而不是 `processed/{eventID}`；前缀查询使用 `GET /api/ext/v1/data/kv?prefix=processed:`。

### 2.4 运行方式

```bash
cd niceshoply/api
NOTIFY_ADDR=":8090" \
PLATFORM_API_BASE_URL="http://127.0.0.1:8080" \
WEBHOOK_SECRET="whsec_..." \
EXTENSION_ACCESS_TOKEN="nsat_..." \
NOTIFY_WEBHOOK_URL="http://127.0.0.1:9000/notify" \
go run ./examples/extensions/remote-notify
```

- 不设置 `NOTIFY_ADDR` 默认 `:8090`；`NOTIFY_WEBHOOK_URL` 可选。
- `WEBHOOK_SECRET` 在执行「启用扩展」后从数据库订阅行读取（平台不通过接口返回 secret）；启用/重新启用会轮换 secret，生产部署可通过包装 `WebhookSecretFunc` 从配置中心热加载。
- `EXTENSION_ACCESS_TOKEN` 来自 OAuth 授权码 + PKCE 换取的 `nsat_` access token（需 `storage:kv storage:records` scope）。

### 2.5 安装、OAuth 与订阅自动创建

1. **安装（包管理，W14）**：`POST /api/admin/v1/extension-packages`，`{"source_type":"local_dir","path":"<允许根内的 remote-notify 目录>"}`（remote 运行时免签名，返回 `signature_status=not_required`）；或把改写后的 Manifest 通过 `POST /api/admin/v1/extensions` 直接安装。
2. **启用**：`POST /api/admin/v1/extensions/{id}/enable` → 平台按 `webhooks[]` 自动创建/复用 `platform.webhook_subscriptions`（`source=extension`，`url=entry+/webhooks/order-paid`，`event_types={order.paid}`），并生成/轮换 `whsec_` secret。
3. **OAuth**：管理员 `POST /api/ext/v1/oauth/authorize`（`plugin_id`、`redirect_uri`、`scope`、`code_challenge`、`S256`）→ 拿 `code` → `POST /api/ext/v1/oauth/token`（`grant_type=authorization_code`、`code_verifier`）→ `nsat_` access token。
4. **投递**：`order.paid` 事件进入平台 Outbox，Dispatcher 生成投递并设置 5 个头（`X-NiceShoply-*`）POST 到订阅 URL（测试中把 `srv.Webhooks.Client` 换为 `httptest.NewTLSServer(...).Client()`）。
5. **禁用**：`POST /api/admin/v1/extensions/{id}/disable` → 订阅 `active=false`，未完成投递置 `dead`（`subscription_disabled`），不再产生新投递。

## 3. 示例 B：`sidecar-fee`

### 3.1 目录结构

```
niceshoply/api/examples/extensions/sidecar-fee/
├── plugin.json              # 合法 Sidecar Manifest（id=com.example.sidecar-fee, version=1.0.0）
├── main.go                  # 入口：EXAMPLE_FAULT=crash-on-start 立即 os.Exit(3)；读 SIDECAR_ADDR/PORT、SIDECAR_TOKEN 启动 RPC 服务
├── README.md
└── server/
    ├── server.go            # Sidecar RPC v1 服务端（纯标准库）
    └── server_test.go       # RPC 语义/鉴权/故障注入/并发单测
```

### 3.2 Manifest 要点（`plugin.json`）

- `id: com.example.sidecar-fee`，`version: 1.0.0`，`compatibility` 同示例 A。
- `runtime: {type: "sidecar", entry: "registry.example.com/example-sidecar-fee:1.0.0", healthcheck: "/healthz", timeoutMs: 3000}`。
- `capabilities: ["checkout:fee"]`。
- `hooks: [{name: "checkout.fee", mode: "sync", timeoutMs: 200, onFailure: "use_default"}]`（当前 `plugin.schema.json` 的 hooks 枚举为 `checkout.fee / discount.calculate / shipping.rate / cart.validate / payment.filter`，不包含 `checkout.filter`/`shipping.rates`；`timeoutMs` 与 `onFailure` 均被 schema 接受）。

### 3.3 Sidecar RPC v1 实现

- 路径前缀 `/sidecar.v1.SidecarExtension/`，方法 `Health` / `InvokeHook` / `DeliverEvent` / `Shutdown`（POST JSON）；另有 `GET /healthz` 诊断路径（对应 Manifest `healthcheck`）。
- **鉴权**：`Health`/`Shutdown` 只校验 `Authorization: Bearer <SIDECAR_TOKEN>`（请求体为空对象、无 token 字段）；`InvokeHook`/`DeliverEvent` 同时校验 Bearer 与请求体 `token`（常数时间比较）。不匹配 → 401 `{"code":"UNAUTHENTICATED","message":...}`。
- **Health** → 200 `{"status":"SERVING","version":"example-sidecar-fee/1.0.0"}`。
- **InvokeHook**：
  - `hook == "checkout.fee"`，`deadlineMs` 必须在 `1..2000`，`input.subtotalMinor` 必须为非负整数；否则 400 `{"code":"INVALID_ARGUMENT","message":...}`。
  - `subtotalMinor < 5000` → `output.fees = [{code:"example-sidecar-fee", label:"Small order fee", amountMinor:200}]`，`explanation = [{code:"SMALL_ORDER", message:"subtotal < 5000 minor units"}]`。
  - `subtotalMinor >= 5000` → `amountMinor: 0`，`explanation: []`。
  - 计算在调用 context 内完成；调用方取消（Supervisor 超时）时立即返回，不遗留挂起 goroutine。
- **DeliverEvent**：校验 `deliveryId` 与 `event.id` 非空 → 记录结构化日志 `sidecar_fee_event_received` → 200 `{"accepted":true}`。
- **Shutdown**：200 `{"accepted":true}` 后异步延迟 50ms 退出码 0（`os.Exit(0)`，单测可注入 `Exit`）。
- **故障注入 env（`EXAMPLE_FAULT`，仅测试/演示用）**：
  - `hang`：`InvokeHook` 睡眠 5s（`HangDelay` 默认 5s），用于触发 Supervisor 超时；
  - `crash-on-invoke`：首次 `InvokeHook` 直接 `os.Exit(2)`（之后的进程世代同样在首次调用崩溃，env 会随进程继承）；
  - `crash-on-start`：进程启动后立刻 `os.Exit(3)`；
  - `bad-token`：接受任意令牌（用于令牌注入测试）。

### 3.4 运行方式

```bash
cd niceshoply/api
go build -o /tmp/sidecar-fee ./examples/extensions/sidecar-fee
SIDECAR_ADDR=127.0.0.1:18090 SIDECAR_TOKEN=test-token /tmp/sidecar-fee
# 或：PORT=18090 SIDECAR_TOKEN=test-token /tmp/sidecar-fee
```

实际由平台 Supervisor 启动：Supervisor 注入 `SIDECAR_ADDR`/`PORT`/`SIDECAR_TOKEN`（`Spec.Env` 不可覆盖这三个保留键），通过 RPC `Health` 判定健康（Manifest `healthcheck` 仅记录用于诊断）。示例包经 W14 包管理 `local_dir` + Ed25519 签名可验证安装成功（`TestExampleSidecarPackageSignedInstall`）。

## 4. 测试矩阵

| UC | 测试 | 文件 | 覆盖点 |
| --- | --- | --- | --- |
| UC-EXT-045 | `TestExampleRemoteNotifyEndToEnd`（integration） | `api/tests/integration/extension_examples_test.go` | 真实 `plugin.json` 改写 → `local_dir` 包安装 201（`not_required`）→ 启用自动订阅 + secret 注入 → OAuth PKCE（`storage:kv storage:records`）→ `order.paid` Dispatcher 投递 → 示例 200/`notification_sent`/下游转发 1 次 → DB 投递 `delivered/attempts=1/200` → KV `processed:<eventID>` + Records `notification_log` → 篡改 body/超窗 ±300s/缺头 401 → 同 event+delivery 重放 409 → Dispatcher 重投记 `dead/409/attempts=2` 且不重复通知 → 禁用后新事件不投递 |
| UC-EXT-045/048 | `TestWebhookValidSignatureAccepted` 等 13 组单测 | `api/examples/extensions/remote-notify/handler/handler_test.go` | healthz、验签通过/篡改/错误 secret/±300s 边界/缺头、重放（event/delivery 两类）409、NotifyURL 转发与失败重试、KV+Records 写入与 KV 失败降级、未配置降级、非法载荷、secret 轮换函数、并发不同事件/并发重复事件 |
| UC-EXT-046 | `TestExampleSidecarFeeSupervisorIsolation`（integration） | `api/tests/integration/extension_examples_test.go` | 测试内 `go build` 真实二进制 → `Supervisor.Start` → `Health` SERVING/版本 → `InvokeHook(4000)=200`、`(10000)=0`、未知 hook/非法输入 RPCError 映射 → `DeliverEvent` accepted → `Disable`/`Shutdown` 后进程退出且后续调用 `ErrDisabled`/`ErrNotFound` |
| UC-EXT-046/048 | `TestExampleSidecarPackageSignedInstall`（integration） | `api/tests/integration/extension_examples_test.go` | 真实示例目录 `domain.PackDirectory` + Ed25519 签名 → `local_dir` 安装 201 `verified` + 版本行 active → 启用成功 |
| UC-EXT-046/047/048 | `TestRPCHealthAndAuth`、`TestRPCInvokeHookCheckoutFee`、`TestRPCDeliverEventAndShutdown`、`TestFaultInjectionEnv` | `api/examples/extensions/sidecar-fee/server/server_test.go` | Health/鉴权 401、checkout.fee 阈值边界、未知 hook/非法输入/deadline、DeliverEvent/Shutdown 异步退出、hang（延迟 + context 取消即返回）、crash-on-invoke 仅退出一次、bad-token、未知方法、并发调用 |
| UC-EXT-047 | `TestExampleSidecarFeeSupervisorIsolation`（integration） | `api/tests/integration/extension_examples_test.go` | `hang`：reject → `ErrTimeout`（~120ms，远小于 5s）、use_default → `Fallback=true,err=nil`、超时后进程仍健康；`crash-on-invoke`：调用失败（`ErrUnavailable`）→ 自动重启新 PID/新端口 → Health SERVING → 禁用后干净 Spec 重拉同一 installation 正常调用；`MaxRestarts=1` 两次崩溃耗尽 → `StateFailed`、`Done` 关闭、PID=0、后续调用/Health 返回 `ErrUnavailable`（不回落）；`crash-on-start` → `Start` 返回 `ErrStartFailed` 且不注册实例 |
| UC-EXT-048 | `TestExampleManifestsValid`、`TestExampleManifestsRejectInvalidMutations`（unit） | `api/examples/extensions/manifest_test.go` | 两个真实 `plugin.json` 通过 `domain.ValidateManifest` 且关键字段正确；6 组负例变异（缺 oauth、`..` webhook path、缺 capability、相对 healthcheck、未知 hook、timeoutMs 超限）被拒绝 |

## 5. 与 M2-06 验收项对应

| M2-06 验收点 | 覆盖 |
| --- | --- |
| Remote App 通知/Webhook 渠道 | 示例 A `remote-notify`（真实 handler + 真实 Manifest，`TestExampleRemoteNotifyEndToEnd`） |
| Sidecar 示例（费用函数） | 示例 B `sidecar-fee`（真实二进制 + 真实 Manifest，`TestExampleSidecarFeeSupervisorIsolation` / 单测 / 签名安装） |
| 支付沙箱适配器（或 Sidecar 示例） | 按任务允许以 Sidecar 示例覆盖；未单列支付沙箱适配器（见 §7 限制） |
| OAuth scope 拒绝 | 既有 `extension_remote_e2e_test.go`（W13，UC-EXT-013/004）；示例 e2e 使用最小 scope `storage:kv storage:records` 验证 KV/Records 授权路径 |
| Webhook 重放拒绝 | 既有 `extension_remote_e2e_test.go`（W13）+ 示例 `TestWebhookReplayRejected` / `TestExampleRemoteNotifyEndToEnd`（示例真实返回 409，Dispatcher 记 dead） |
| Sidecar 超时/崩溃隔离 | 既有 `api/internal/extension/sidecar/*_test.go`（W12）+ 示例 `TestExampleSidecarFeeSupervisorIsolation`（真实示例二进制） |
| WASM 沙箱限制 | W18 `api/internal/extension/wasmhost/**` 与 `docs/spec/extensions/wasm-host.md`（本任务不修改） |
| 数据隔离测试 | 既有 `extension_test.go` / `extension_objects_test.go`；本任务示例 e2e 断言 KV/Records 行绑定 `tenant_id + installation_id + plugin_id` |

## 6. 设计取舍与已知约束

1. **KV key 用 `processed:<eventID>`**：任务原始描述为 `processed/{eventID}`，但平台 `domain.ValidateKVKey` 为 `^[A-Za-z0-9_.:-]+$` 且 HTTP 路由 `{key}` 不匹配 `/`；示例统一使用冒号前缀并导出 `handler.ProcessedKVKey`，集成测试同时按该键查 KV API 与 `extension.kv_entries`。
2. **`crash-on-start` 与 `failed` 状态的测试路径**：W12 Supervisor 在 `Start` 阶段进程退出直接返回 `ErrStartFailed` 且不注册实例（不会进入 `StateFailed`）；因此 `failed` 状态用 `crash-on-invoke` + `MaxRestarts=1` 连续两次崩溃触发预算耗尽来验证；`crash-on-start` 单独验证 `ErrStartFailed` + 不注册 + 快速失败。
3. **`crash-on-invoke` 的进程世代语义**：`Spec.Env` 会被重启后的新进程继承，所以示例每个进程的首次 `InvokeHook` 都会崩溃。重启后验证新 PID/新端口与 `Health=SERVING`，随后 `Disable` 并用无故障 env 的干净 `Spec` 重拉同一 `InstallationID` 验证正常调用（每个进程令牌由 Supervisor 重新生成，不在示例 Health 响应中暴露）。
4. **`use_default` 与 `failed`**：触发崩溃的那一次 `InvokeHook` 仍按 `onFailure=use_default` 返回 `HookResult{Fallback:true}, nil`；当实例进入 `StateFailed` 后，后续调用在 `readyProc` 阶段直接返回 `ErrUnavailable`（不应用 `onFailure`）；`Disable` 后一律 `ErrDisabled`。
5. **示例不依赖内部包**：`handler` 与 `server` 包仅用标准库，签名/去重/限流/RPC 线协议按公开规格重新实现，便于第三方复制；平台侧测试（`api/tests/integration`、`manifest_test.go`）才引用 `internal/extension/domain` 与 `internal/extension/sidecar`。
6. **降级策略**：KV/Records 写入失败不影响 Webhook 200（仅 warn），内存去重仍拒绝重放；进程重启后内存去重丢失，依赖平台投递的去重约束（同一 `(subscription_id, event_id)` 唯一）与 KV 中的 `processed:<eventID>` 恢复语义（示例启动时不会主动预载 KV，属最小实现）。

## 7. 限制

- **不实现完整 OAuth 回调前端**：示例 handler 不含 `/oauth/authorize`、`/oauth/token` 与回调页面；`client_id/secret` 交换由部署方/测试完成，示例只消费注入的 `WEBHOOK_SECRET` 与 `EXTENSION_ACCESS_TOKEN`（`WebhookSecretFunc`/`AccessTokenFunc` 预留了热加载入口）。
- **不单列支付沙箱适配器示例**：按任务约定，Remote 与 Sidecar 两侧分别由 `remote-notify` 与 `sidecar-fee` 覆盖；`payment:provider` / 沙箱支付适配器（`payment.filter` hook + 沙箱回调）如后续需要，可按同样结构新增示例，不影响本规格的测试矩阵。
- **WASM 探针不在此处**：WASM 沙箱限制与探针见 W18 的 `wasm-host.md` 与 `api/internal/extension/wasmhost/**`（本任务明确禁止修改该目录）。
- **示例故障注入仅用于测试/演示**：`EXAMPLE_FAULT` 环境变量未设置时进程行为完全正常；生产部署不应设置该变量。
- **示例 KV/Records 仅写最小字段**：`notification_log` 只记录 `event_id/event_type/order_id/sent_at`，未做分页清理与配额管理；需要时由平台数据 API 的配额与卸载 disposition（`delete`）处理。
