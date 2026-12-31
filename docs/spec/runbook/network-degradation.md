# Runbook：Network Connector 降级与节点撤销

> 关联功能：`niceshoply/docs/spec/features/network-connector.md`（M4-02，RFC-2027-007）；关联端点：`/api/admin/v1/network-connector*`；关联告警：无独立指标（通过 `NiceShoplyApiHighErrorRate`/日志与状态轮询发现，见 DEBT-X-001）；关联任务：TASK-M4-06。

## 1. 现象与影响

- Network 不可达/超时/5xx：Connector worker 的 Feed/Events 批次进入 `failed` 并按退避（5s 起、5min 上限、8 次后 `dead`）重试；`GET /api/admin/v1/network-connector` 的 `last_error` 非空、`pending_outbox` 增长。
- Network 撤销节点（返回 401 `NODE_REVOKED`）：连接 `state=error`，未完成批次/事件置 `dead`，worker 不再出站。
- **对交易无影响**：`networkconnector` 不被 cart/order/payment 引用；Connector 失败期间商品浏览、加购、下单、支付、后台管理照常（Connector 批次失败只写本模块表）。

## 2. 诊断步骤

1. 查询状态：`GET /api/admin/v1/network-connector`（管理员 JWT，权限 `network-connector:manage`）：
   - `state=connected` + `last_error` 非空 → 可重试失败/退避中；
   - `state=error` → 节点被撤销、批次永久失败或主密钥不匹配，worker 已停止出站；
   - `state=disconnected` + `last_error` 含 "remote revoke failed" → 本地已断开但远端撤销未确认。
2. 核对 Network 侧健康：`curl -sS {network_base_url}/healthz`、`/readyz`；确认 `network_base_url` 可达（TLS 证书、DNS、出口防火墙）。
3. 查 DB 批次与事件队列（只读）：
   ```sql
   SELECT kind, status, attempts, next_attempt_at, last_error, created_at
   FROM networkconnector.sync_batches WHERE tenant_id = '<tenant>' ORDER BY created_at DESC LIMIT 20;
   SELECT status, type, count(*) FROM networkconnector.event_queue WHERE tenant_id = '<tenant>' GROUP BY 1,2;
   ```
4. 查看 worker 日志：`network_connector_worker_failed`、`network_connector_heartbeat_failed`、`network_connector_remote_revoke_failed`。
5. 若 `last_error` 提示 `failed to decrypt node secret (check NETWORK_CONNECTOR_SECRET_KEY)`：主密钥已被轮换/缺失，需管理员 disconnect 后使用正确主密钥重新 connect。

## 3. 缓解与恢复

- **Network 短暂不可用**：无需人工操作。网络恢复后到期批次自动重试成功，`last_error` 清空、`last_sync_at` 更新；若失败次数已达上限（批次 `dead`、连接 `error`）：管理员在后台或通过 API `POST /api/admin/v1/network-connector/disconnect`（需 `Idempotency-Key`）清理凭据后重新 `connect`（新绑定码 + 新 `network_base_url`）即可，随后 `POST /sync` 触发全量重同步。
- **节点被撤销**：确认撤销原因（Network 管理端）→ 在 Network 重新签发绑定码 → `POST /disconnect`（幂等、清除本地密文凭据并令未完成批次 dead）→ `POST /connect`（新绑定码）→ worker 自动开始 generation=1 全量同步。
- **只读核对不丢数据**：`event_queue` 中 `pending` 事件在恢复后按 `occurred_at,id` 顺序打包发送；`batch_id`/`event_id` 幂等，重试不会造成重复入站（Network 侧按 `batch_id` 去重）。
- **切换节点/停用 Connector**：`POST /disconnect` 后保持未连接；或部署层设置 `NETWORK_CONNECTOR_ENABLED=false` 并重启 api/worker。

## 4. 回滚 / Kill Switch

- **Kill Switch**：`NETWORK_CONNECTOR_ENABLED=false`（默认即关闭）→ 管理端点返回 `disabled`，`connect`/`sync` 返回 409，worker 不运行 Connector 处理；不影响任何交易接口。
- **回滚配置**：`NETWORK_CONNECTOR_BASE_URL`、`NETWORK_CONNECTOR_SECRET_KEY` 等 env 变更后重启 api/worker 生效；改动 `NETWORK_CONNECTOR_SECRET_KEY` 会使既有密文凭据无法解密（连接进入 error），必须重新 connect。
- **远端撤销失败**：本地断开已成功（凭据已清除），运维可在 Network 管理端手工撤销遗留 `node_id`；本地 `last_error` 会保留提示。

## 5. 事后复盘与改进

- 记录中断时长、重试次数、是否产生 dead 批次（需人工重连）与事件积压量。
- 改进项候选：为 Connector 暴露 Prometheus 指标（待办，见 DEBT-X-001）、退避参数可配置（DEBT-M4-003）、admin 前端 Connector 状态页（DEBT-M4-004）。
