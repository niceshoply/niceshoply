# Network Connector 客户端（M4-02 / REQ-NICESHOPLY-056）

> 代码：`api/internal/networkconnector/{domain,app,http}`；迁移：`api/migrations/20270101000021_networkconnector_init.sql`（schema `networkconnector`）；契约：`niceshoply-shared/contracts/openapi/niceshoply-admin-v1.yaml` tag `network-connector`、`contracts/connector/v1/*`（RFC-2027-007）；catalog 只读投影：`api/internal/catalog/app/network_feed.go`。

## 1. 定位与边界

- NiceShoply 内置的 **Network Connector 客户端**：在管理员显式授权绑定后，把本商城的已上架商品 Feed 与上下架/变更事件经 **HMAC 签名** 出站同步到 Network（`niceshoply-network`）。
- **默认关闭**：部署配置 `NETWORK_CONNECTOR_ENABLED=false`（默认）。未启用时管理端点只返回 `enabled=false, state=disabled`，`connect` 返回 409 `NETWORK_CONNECTOR_DISABLED`，`sync` 返回 409 `CONFLICT_STATE`，`disconnect` 幂等返回 disabled 状态。
- **不影响交易路径**：`networkconnector` 模块不被 cart / order / payment 等交易模块引用；Network 不可达、节点被撤销或批次 dead 时只影响 Connector 自身队列与退避，商品/购物车/下单/支付照常。`api/internal/worker` 仅在 `NetworkConnector.Enabled` 时按 `NETWORK_CONNECTOR_WORKER_INTERVAL_SECONDS`（默认 5s）节流调用 `ProcessOnce`，其错误只记日志不阻塞订单超时/Webhook/通知任务。
- **不跨模块查表**：Feed 数据来自 `catalog/app` 新增只读方法 `ListNetworkFeedProducts` / `GetNetworkFeedProduct`（返回商品标题/描述/分类/最低 SKU 价/币种/是否有可售库存/更新时间），Connector 只导入 `catalog/app` 与 `platform/*`。

## 2. 管理 API（`/api/admin/v1/network-connector*`）

鉴权：管理员 JWT + 权限点 `network-connector:manage`（`identity/domain.PermNetworkConnectorManage`，`super_admin` 拥有全部权限）；未认证 401 `AUTH_UNAUTHENTICATED`，无权限 403 `AUTH_FORBIDDEN`。所有写端点 `Idempotency-Key` 必填（16–255 字符，scope `admin.network_connector.connect|disconnect|sync`，24h 保留，同键同请求回放并带 `Idempotency-Replayed: true`，同键不同请求 409 `CONFLICT_IDEMPOTENCY`）。

| 方法 | 路径 | 成功 | 说明 |
|---|---|---|---|
| GET | `/api/admin/v1/network-connector` | 200 `NetworkConnectorStatus` | 显式输出全部字段（null 字段也输出）：`enabled, state, node_id, node_name, network_base_url, connected_at, last_heartbeat_at, last_sync_at, pending_outbox, last_error, full_sync_generation` |
| POST | `/api/admin/v1/network-connector/connect` | 200 `NetworkConnectorStatus` | 请求体 `{network_base_url(^https://), binding_code, node_name, official_domain?}`；见 §3 |
| POST | `/api/admin/v1/network-connector/disconnect` | 200 `NetworkConnectorStatus` | 空请求体允许；本地始终断开并清除凭据，远端撤销尽力而为 |
| POST | `/api/admin/v1/network-connector/sync` | 202 `{queued:true}` | 触发新全量代次（异步，worker 下一轮执行） |

错误码：`VALIDATION_FAILED`(400，details 标明字段)、`CONFLICT_STATE`(409)、`CONFLICT_IDEMPOTENCY`(409)、`NETWORK_CONNECTOR_DISABLED`(409)、`NETWORK_UNAVAILABLE`(503)、`INTERNAL_ERROR`(500，如主密钥未配置)。

## 3. 状态机与 connect / disconnect

状态（`NetworkConnectorStatus.state`）：

- `disabled`：部署未启用。
- `disconnected`：启用但当前没有有效连接（无 active/error 行）；`last_error` 若最近一次断开时远端撤销失败则保留提示。
- `connected`：存在 `status=active` 连接。
- `error`：连接 `status=error`（节点被撤销 / 批次永久失败或重试耗尽 / 主密钥不匹配）；worker 在 error 状态下不再出站，需管理员 disconnect 后重新 connect。

**Connect 流程**（外部 HTTP 一律在事务外）：

1. 幂等只读回放（命中已完成请求直接返回）。
2. 校验输入：`network_base_url` 必须 `https://`、无 userinfo/query/fragment/path（≤2048）；`binding_code` 1..128；`node_name` 1..120；`official_domain` 省略时由 `STOREFRONT_PUBLIC_URL` 主机名推导（要求为公网小写域名，否则需显式传入）。若配置了 `NETWORK_CONNECTOR_BASE_URL`，请求的 `network_base_url` 必须与之一致。
3. 校验 `NETWORK_CONNECTOR_SECRET_KEY`（base64 32 字节）；无效/缺失 → 500 `INTERNAL_ERROR`（提示配置主密钥），不落库。
4. 已存在 active/error 连接 → 409 `CONFLICT_STATE`。
5. 事务外 `POST {network_base_url}/connector/v1/nodes/register`（5s 超时，明文 JSON：`binding_code, node_name, official_domain, protocol_version:"v1", node_url`（`STOREFRONT_PUBLIC_URL` 为 https 时附上））。Network 不可达/超时/5xx → 503 `NETWORK_UNAVAILABLE`；Network 返回 401 `BINDING_CODE_INVALID` → 400 `VALIDATION_FAILED`（details `binding_code`）；注册响应不合法（缺 node_id/secret、状态非 active、心跳间隔越界）→ 503。
6. `node_secret` 用 AES-256-GCM 加密（随机 12 字节 nonce，输出 `nonce || ciphertext`（含认证标签），无 AAD；见 `app/crypto.go` 的 `EncryptSecret`/`DecryptSecret`；密文存 `node_secret_encrypted`，**不落明文、不写日志、不进响应/审计**）。
7. 单事务：二次确认无 active 连接 → 插入 `networkconnector.connections`（`full_sync_generation=1`、新 `full_sync_id`、`full_sync_generated_generation=0`、`outbox_cursor_at=now()`、`outbox_cursor_id=00000000-...`）→ 写审计 `network_connector.connected`（只含 node_id/node_name/network_base_url/official_domain/generation）→ 保存幂等响应。落库失败整体回滚，不留半连接状态。

**Disconnect 流程**：

1. 若配置 `NETWORK_CONNECTOR_NETWORK_ADMIN_TOKEN`，事务外尽力调用 `POST {base}/api/admin/v1/nodes/{nodeId}/revoke`（Bearer 管理令牌、幂等键）；失败仅记录提示，不影响本地断开。
2. 单事务：锁定 active 连接 → `status=disconnected`、`node_secret_encrypted=NULL`、`disconnected_at=now()`、`last_error` 视远端撤销结果写提示或 NULL → 未完成 feed/event 批次与事件队列置 `dead` → 写审计 `network_connector.disconnected`（含 `remote_revoke: skipped|failed|revoked`）→ 返回 disconnected 状态。
3. 未连接或未启用时幂等返回当前状态（200）。

## 4. Worker 同步流程（`ProcessOnce`）

单实例互斥（进程内互斥锁）；仅处理 `status=active` 且有密文凭据的连接；每轮顺序：

1. **Outbox → event_queue**：读取 `platform.outbox` 中连接游标 `(outbox_cursor_at, outbox_cursor_id)` 之后、类型属于 `product.changed / product.unpublished / product.deleted` 的事件（最多 500 条/轮），映射为 Connector 事件写入 `networkconnector.event_queue`（`UNIQUE (tenant_id, event_id)`，`event_id` 复用 Outbox 事件 ID 保证幂等），并推进游标（即使事件被跳过也推进）：
   - `product.changed`：经 `catalog.GetNetworkFeedProduct` 读取商品快照；不存在 → 映射为 `product.deleted`；状态非 `published`（草稿/未上架）→ 跳过；已上架 → `product.changed` 载荷（`node_product_id, title, description?, category?, price_minor?, currency?, availability, official_url?, status:"active", updated_at, sequence`，不含 `item_id`）。
   - `product.unpublished` → `product.unpublished` Tombstone 载荷（`offer_id, node_product_id, reason:"product_unpublished", occurred_at, sequence`）。
   - `product.deleted` → `product.deleted` Tombstone 载荷（reason `product_deleted`）。
   - `sequence` 取事件发生时间毫秒；Tombstone 的 `offer_id` 约定使用节点商品 ID（商品主键为 UUIDv7），非 UUIDv7 时回退生成新 UUIDv7。
2. **全量 Feed 批次生成**：若 `full_sync_generation > full_sync_generated_generation`，锁连接行，按 `max_batch_items`（≤500，配置 `NETWORK_CONNECTOR_SYNC_BATCH_SIZE` 与拉取到的配置取小）分页读取全部已上架商品，构造 `FeedBatch{batch_id, full_sync_id, generation, items}`，每批持久化到 `networkconnector.sync_batches`（`payload_json` 保存原始发送字节、`payload_sha256` 校验；`kind='feed'`），无商品时也生成一个 `items=[]` 的批次以宣告代次完成；更新 `full_sync_generated_generation`。
3. **事件批次打包**：`event_queue` 中 `pending` 事件按 `max_event_items`（≤500）打包为 `EventBatch{batch_id, events:[{event_id,type,occurred_at,payload}]}` 持久化（`kind='events'`），事件置 `batched` 并记录 `batch_id`；单轮最多 20 批。
4. **发送到期批次**：`pending`/`failed` 且 `next_attempt_at <= now` 的批次（每轮最多 100）按 `created_at,id` 发送：
   - 签名头：`X-Nodeshop-Node-Id: <node_id>`、`X-Nodeshop-Timestamp: <Unix 秒>`、`X-Nodeshop-Signature: v1=hex(HMAC-SHA256(secret, "{timestamp}." + raw_body))`，`Content-Type: application/json`，请求体为持久化的 `payload_json` 原始字节。签名实现与 `contracts/connector/v1/signature-vectors/` 向量一致（`domain/sign_test.go` 用复制的 testdata 断言）。
   - 2xx 且 `batch_id` 匹配（`FeedBatchAck`/`EventBatchAck`：`{batch_id, accepted_count, duplicate}`）→ 批次 `sent`；feed 批次更新 `last_sync_at` 并清 `last_error`；事件批次对应 `event_queue` 行置 `sent`。
   - 401 `NODE_REVOKED` → 连接置 `error`，所有未完成批次与事件置 `dead`，`last_error` 记录原因（保留凭据供诊断，重连时替换）。
   - 网络错误 / 408 / 429 / 5xx → 可重试：`attempts+1`，未达 `MaxAttempts`（默认 8）则批次 `failed`、`next_attempt_at = now + Backoff(attempts)`（指数退避 `base * 2^(attempts-1)`，封顶 `max`；基数/上限由 `NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS`（默认 5s）与 `NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS`（默认 300s = 5min）配置，W51 / DEBT-M4-003；`domain.Backoff` 实现）、连接 `last_error` 记录摘要；达到上限置 `dead` 并连接置 `error`。
   - 其他 4xx（400/401 非撤销/409 等）→ 永久失败：批次 `dead`、事件 `dead`、连接 `error`。
5. **配置拉取**：`config_version` 为空（首次连接后）时 `POST /connector/v1/config`（签名，`{protocol_version:"v1", sent_at}`），校验响应（心跳间隔 10..3600 秒、批大小 1..500、config_version 非空）后更新连接的心跳间隔与批上限。失败只 record 瞬时错误（不致命）；401 `NODE_REVOKED` 置 error。
6. **心跳**：距上次心跳 ≥ `heartbeat_interval_seconds`（默认 60s）时 `POST /connector/v1/heartbeat`（签名，`{protocol_version:"v1", node_id, sent_at, pending_outbox}`），成功后更新 `last_heartbeat_at`；失败记录 `last_error`，不致命。

时钟：`Service.Now` 可注入（测试用）；HTTP 客户端：`Service.HTTPClient` 可注入（集成测试使用 `httptest.NewTLSServer` 的受信客户端；connect 的 `^https://` 校验不放宽）。

## 5. 数据模型（schema `networkconnector`，owner `networkconnector`，均已带 `tenant_id` 与 `PRIMARY KEY (tenant_id, id)`）

- `connections`：连接（`network_base_url, node_id, node_name, official_domain, node_secret_encrypted BYTEA, status[active|disconnected|error], heartbeat_interval_seconds, max_batch_items, max_event_items, config_version, full_sync_generation, full_sync_id, full_sync_generated_generation, outbox_cursor_at, outbox_cursor_id, connected_at, disconnected_at, last_heartbeat_at, last_sync_at, last_error, created_at, updated_at`）；部分唯一索引保证每租户最多一条 active/error 连接。
- `sync_batches`：待发送/已发送批次（`connection_id, kind[feed|events], batch_id UNIQUE(tenant_id, batch_id), full_sync_id, generation, payload_sha256, payload_json, item_count, status[pending|sent|failed|dead], attempts, next_attempt_at, last_error, sent_at, created_at, updated_at`）。
- `event_queue`：Outbox 事件映射结果（`event_id UNIQUE(tenant_id, event_id), type, payload_json, sequence, occurred_at, status[pending|batched|sent|dead], batch_id, last_error, created_at, updated_at`）。

## 6. 配置（env）

| 变量 | 默认 | 说明 |
|---|---|---|
| `NETWORK_CONNECTOR_ENABLED` | `false` | 功能开关；只有启用后管理员才能 connect |
| `NETWORK_CONNECTOR_SECRET_KEY` | 空 | base64 编码 32 字节 AES-256-GCM 主密钥（兼容标准/URL 安全/无填充变体）；缺失或无效时服务仍可启动，但 connect 返回 500 且不落库。生成：`openssl rand -base64 32` |
| `NETWORK_CONNECTOR_BASE_URL` | 空 | 可选；配置后 connect 的 `network_base_url` 必须与之一致 |
| `NETWORK_CONNECTOR_NETWORK_ADMIN_TOKEN` | 空 | 可选；配置后 disconnect 尽力调用 Network 管理端撤销节点 |
| `NETWORK_CONNECTOR_HEARTBEAT_INTERVAL_SECONDS` | `60` | 默认心跳间隔（拉取到 Network 配置后以配置为准） |
| `NETWORK_CONNECTOR_SYNC_BATCH_SIZE` | `500` | Feed 批次大小上限（≤500） |
| `NETWORK_CONNECTOR_WORKER_INTERVAL_SECONDS` | `5` | worker 循环中执行 `ProcessOnce` 的最小间隔 |
| `NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS` | `5` | 失败批次指数退避基数（秒；W51 / DEBT-M4-003）；必须为正整数，显式 0/负数/非整数由 `Config.Validate()` 拒绝 |
| `NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS` | `300` | 失败批次指数退避上限（秒，默认 5min；W51 / DEBT-M4-003）；必须为正整数且 `max >= base`，显式 0/负数/非整数或 `max < base` 由 `Config.Validate()` 拒绝 |
| `STOREFRONT_PUBLIC_URL` | `http://localhost:3000` | 生成 `official_url={url}/products/{productId}`；`official_domain` 省略时由其主机名推导（要求公网域名，例如 `https://shop.example.com`） |

退避配置装配：`networkconnectorapp.New(d, cfg, logger)` 读取 `cfg.NetworkConnectorBackoffBase` / `cfg.NetworkConnectorBackoffMax` 注入 `Service.BackoffBase` / `Service.BackoffMax`（零值/`<=0` 回退 5s / 5min；`max < base` 时归一化为 `max = base`）；`worker` 调用 `failBatch` 时 `next_attempt_at = now + domain.Backoff(attempts, s.backoffBase(), s.backoffMax())`。测试可用 `Service.BackoffBase/BackoffMax` 覆盖为毫秒级（既有集成测试 `ncServer` 即如此注入）。

## 7. 测试映射

- 单元测试：`api/internal/networkconnector/domain/sign_test.go`（契约签名向量正向/负向、重放窗口边界）、`feed_test.go`（FeedItem/Tombstone 映射、截断、无 PII）、`backoff_test.go`；`app/batch_test.go`（批次切分/快照映射）；`app/service_w51_test.go#TestNetworkConnectorBackoffFromConfig`（退避 env 配置 → Service → `domain.Backoff`，UC-CONN-006）；`api/internal/platform/config/config_w51_test.go#TestLoadNetworkConnectorBackoff`、`#TestConfigValidateBackoffStructLiteral`（退避 env 默认/校验，UC-CONN-006）。
- 集成测试（`//go:build integration`，`api/tests/integration/networkconnector_test.go`，假 Network 为 `httptest.NewTLSServer`）：`TestNetworkConnectorDisabledByDefault`（UC-CONN-001）、`TestNetworkConnectorConnectAndDisconnect`（UC-CONN-002）、`TestNetworkConnectorFullSync`（UC-CONN-003）、`TestNetworkConnectorEventSync`（UC-CONN-004）、`TestNetworkConnectorRetryAndDegrade`（UC-CONN-005）；UC-CONN-006 为单测（配置 + 退避逻辑）。
- 运行：`.\.agents\verify-api.ps1 -Database niceshoply_w30 -Integration -TestRun 'TestNetworkConnector'`（全量集成：`-Database niceshoply_w30 -Integration`）。

## 8. 限制与债务

见 `docs/ai/debt.md` DEBT-M4-001..004：无节点 secret 轮换/KMS、每租户单连接、无事件重放/死信重放接口、admin 前端尚未接入 Connector 管理端点。DEBT-M4-003 的退避参数已可经 `NETWORK_CONNECTOR_BACKOFF_BASE_SECONDS` / `NETWORK_CONNECTOR_BACKOFF_MAX_SECONDS` 配置（W51，UC-CONN-006）；`MaxAttempts`（默认 8）仍固定，死信/错误恢复仍需管理员 disconnect 后 connect。
