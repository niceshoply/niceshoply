# remote-notify —— 示例 Remote App 通知渠道

一个可运行、可安装的最小 **Remote App** 扩展示例（Go 标准库，无第三方依赖）：

- 接收平台 `order.paid` Webhook：按平台签名 v1 验签（`v1=<hex(HMAC-SHA256(secret, "{ts}." + body))>`，常数时间比较，±300s 窗口）；
- 对同 `X-NiceShoply-Event-Id` 或同 `X-NiceShoply-Delivery-Id` 的重放返回 `409`；
- 可选转发到下游 `NotifyURL`；
- 把已处理事件写入扩展 KV（`processed:<eventID>`）与 Records（`notification_log`）；
- 输出结构化 JSON 日志 `notification_sent`。

> 规格与测试矩阵见 `niceshoply/docs/spec/extensions/example-extensions.md`。

## 目录

```
remote-notify/
├── plugin.json                    # Manifest（id: com.example.remote-notify, version: 1.0.0）
├── main.go                        # 可执行入口（读取 env 启动 HTTP server）
├── handler/
│   ├── handler.go                 # 可导入包：Config + New(cfg) http.Handler / NewHandler(cfg) *Handler
│   └── handler_test.go            # 单测（验签/重放/转发/并发/KV+Records 降级/secret 轮换）
└── README.md
```

## 原理

### 1. 验签（`POST /webhooks/order-paid`）

平台 Dispatcher 会带 5 个头：

| 头 | 含义 |
| --- | --- |
| `X-NiceShoply-Event-Id` | 事件 ID（Outbox 事件 ID） |
| `X-NiceShoply-Delivery-Id` | 投递 ID（每次投递唯一） |
| `X-NiceShoply-Timestamp` | Unix 秒时间戳 |
| `X-NiceShoply-Signature` | `v1=<hex(HMAC-SHA256(webhookSecret, "{ts}." + rawBody))>` |
| `X-NiceShoply-Event-Type` | 事件类型（如 `order.paid`） |

处理顺序与状态码：

1. 缺任一必需头 → `401 {"error":"missing_headers"}`；时间戳非整数 → `401 invalid_timestamp`。
2. 时间戳超出本地时钟 ±300s 或签名不匹配/secret 未配置 → `401 invalid_signature` / `secret_not_configured`。
3. body 非 JSON 对象，或信封 `id`/`type` 与请求头不一致 → `400`。
4. 同 event id 或同 delivery id 已受理/处理中 → `409 {"error":"duplicate_delivery"}`。
5. `NotifyURL` 非空时 POST 转发；失败 → `502`（释放去重预占，平台重试可再次受理）。
6. 配置了平台数据 API 时写 KV 与 Records；写失败仅 warn 并降级为内存去重（仍返回 200，响应中 `kv_persisted` / `record_persisted` 为 `false`）。
7. 成功 → 写日志 `notification_sent` 并返回 `200 {"status":"ok","notification":"notification_sent",...}`。

处理器并发安全，`ServeHTTP` 对 panic 兜底返回 500。

### 2. `Config`

```go
h := handler.New(handler.Config{
    WebhookSecret:   "whsec_...",          // 或 WebhookSecretFunc: func() string { ... }（secret 轮换时热读取）
    PlatformAPIBase: "http://127.0.0.1:8080",
    AccessToken:     "nsat_...",           // 或 AccessTokenFunc（令牌刷新）
    NotifyURL:       "http://127.0.0.1:9000/notify", // 可选
    Logger:          slog.Default(),       // 可选
})
```

可选字段：`KVBase`（默认 `PlatformAPIBase + "/api/ext/v1/data/kv"`）、`RecordsBase`（默认 `PlatformAPIBase + "/api/ext/v1/data/records"`）、`HTTPClient`、`Now`、`MaxBodyBytes`。`handler.NewHandler(cfg)` 返回 `*handler.Handler`，提供 `Sent()`、`DuplicateCount()` 便于测试/嵌入观测。

## 运行

```bash
cd niceshoply/api
NOTIFY_ADDR=":8090" \
PLATFORM_API_BASE_URL="http://127.0.0.1:8080" \
WEBHOOK_SECRET="whsec_..." \
EXTENSION_ACCESS_TOKEN="nsat_..." \
NOTIFY_WEBHOOK_URL="http://127.0.0.1:9000/notify" \
go run ./examples/extensions/remote-notify
```

环境变量：

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `NOTIFY_ADDR` | `:8090` | HTTP 监听地址 |
| `PLATFORM_API_BASE_URL` | 空 | 平台 API 根地址；配置后启用 KV/Records 持久化 |
| `WEBHOOK_SECRET` | 空 | 平台下发的 Webhook 签名密钥（`whsec_` 前缀） |
| `EXTENSION_ACCESS_TOKEN` | 空 | 扩展 OAuth access token（`nsat_` 前缀，需 `storage:kv storage:records` scope） |
| `NOTIFY_WEBHOOK_URL` | 空 | 可选下游通知接收地址 |

健康检查：`GET /healthz` → `{"status":"ok"}`。进程收到 SIGINT/SIGTERM 会在 5s 内优雅退出。

## 安装（管理端 API / 包管理）

1. 修改 `plugin.json` 的 `runtime.entry`、`oauth.authorizeUrl`、`oauth.tokenUrl` 为实际部署的 HTTPS 地址（`entry` 以 `/` 结尾，订阅 URL 为 `TrimRight(entry,"/") + "/webhooks/order-paid"`）。

2. 方式一：包管理 `local_dir` 安装（把目录放到 `EXTENSION_SOURCE_ROOTS` 允许根内；remote 运行时免签名）：

```http
POST /api/admin/v1/extension-packages
Idempotency-Key: <16-255 chars>
Content-Type: application/json

{"source_type":"local_dir","path":"<允许根内的 remote-notify 目录>"}
```

返回 201，`signature_status` 为 `not_required`，`installation.plugin_id = com.example.remote-notify`。

3. 方式二：直接安装 Manifest：

```http
POST /api/admin/v1/extensions
Idempotency-Key: <...>

{"manifest": { ...plugin.json 内容... }}
```

## OAuth 授权

本示例不含 OAuth 回调前端（见「限制」）。授权流程由管理员/部署方完成，再把 access token 注入 `EXTENSION_ACCESS_TOKEN`：

1. `POST /api/ext/v1/oauth/authorize`（管理员 Bearer + `Idempotency-Key`）：

```json
{
  "plugin_id": "com.example.remote-notify",
  "redirect_uri": "https://remote-notify.example.com/oauth/callback",
  "scope": "storage:kv storage:records",
  "state": "任意随机串",
  "code_challenge": "<BASE64URL(SHA256(code_verifier))>",
  "code_challenge_method": "S256"
}
```

2. 从响应的 `redirect_to`（或 `code`）拿到授权码后换取 token：

```http
POST /api/ext/v1/oauth/token
Content-Type: application/x-www-form-urlencoded

grant_type=authorization_code&client_id=com.example.remote-notify&code=<code>&code_verifier=<verifier>&redirect_uri=<redirect_uri>
```

返回 `access_token`（`nsat_` 前缀）、`refresh_token`、`scope` 等。

## Webhook 订阅自动创建

1. `POST /api/admin/v1/extensions/{installation_id}/enable` → 平台按 `plugin.json` 的 `webhooks[]` 自动创建（或复用）`platform.webhook_subscriptions`：
   - `source = 'extension'`，`plugin_id = com.example.remote-notify`；
   - `event_types = {order.paid}`，`url = https://<entry>/webhooks/order-paid`；
   - 每次启用/重新启用都会生成新的 `whsec_` 签名密钥（平台不通过任何接口返回 secret，只保存在订阅行）。
2. 从数据库读取订阅 `secret` 注入 `WEBHOOK_SECRET`（或通过 `WebhookSecretFunc` 动态读取）。
3. `order.paid` 事件进入平台 Outbox 后，Dispatcher 生成投递（`platform.webhook_deliveries`）并按上面的 5 个头 POST 到订阅 URL；2xx 记 `delivered`，4xx（除 408/429）直接进入 `dead`（DLQ）。
4. `POST /api/admin/v1/extensions/{installation_id}/disable`（Kill Switch）→ 订阅 `active=false`，未完成投递置 `dead`（`last_error=subscription_disabled`），不再投递。

## KV / Records 用法

示例使用扩展 OAuth access token 调用平台数据 API：

- **KV**：`PUT /api/ext/v1/data/kv/processed:<eventID>`，`Authorization: Bearer <access token>`，`Idempotency-Key: remote-notify-kv-<eventID>`，body：

```json
{"value":{"event_id":"...","event_type":"order.paid","order_id":"...","delivery_id":"...","sent_at":"2026-01-01T00:00:00Z"}}
```

  > 平台 KV key 只允许 `[A-Za-z0-9_.:-]`（不允许 `/`），因此键是 `processed:<eventID>` 而非 `processed/{eventID}`。`handler.ProcessedKVKey(eventID)` 返回同样的字符串；列表查询用 `GET /api/ext/v1/data/kv?prefix=processed:`。

- **Records**：`POST /api/ext/v1/data/records/notification_log`，`Idempotency-Key: remote-notify-rec-<eventID>`，body：

```json
{"data":{"event_id":"...","event_type":"order.paid","order_id":"...","sent_at":"2026-01-01T00:00:00Z"}}
```

  字段与 `plugin.json` 中 `data.records[0].schema` 一致（`additionalProperties: false`，四个字段必填）。

命中已处理事件（KV 中已有 `processed:<eventID>`）时示例不会重复写通知；当前实现以内存去重为准，KV 写入用于持久化审计与卸载时按 `disposition: "delete"` 清理。

## 限制

- 不实现完整 OAuth 授权码/回调前端（`authorizeUrl`、`tokenUrl` 仅作为 Manifest 声明；部署方/测试负责交换 token 并注入环境变量）。
- 内存去重表在进程重启后为空，且启动时不从 KV 预加载 `processed:*`（最小示例实现）；平台侧 `(subscription_id, event_id)` 唯一约束与 KV 记录仍是最终依据。
- 未做限流、重试队列与优雅 drain 之外的并发控制；生产使用请按部署规模扩展。
- `NotifyURL` 转发失败返回 502 让平台重投，重试策略由平台 Dispatcher 决定。
- KV/Records 写入失败只降级（warn）不阻断通知。
