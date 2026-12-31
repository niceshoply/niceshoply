# Runbook：备份与恢复（PostgreSQL）

> 关联脚本：`niceshoply-shared/deploy/scripts/backup-restore-drill.sh`；关联告警：`NiceShoplyApiTargetDown`、`NiceShoplyApiServerErrorsBurst`；关联任务：TASK-M5-05；演练证据见 `niceshoply-shared/docs/ai/evidence/ops-drill-2027-01-01.md`。

## 1. 现象与影响

- 数据损坏/误操作/迁移失败导致 API `/readyz` 返回 503（`checks.database=error`）或核心接口 5xx。
- PostgreSQL 容器/卷丢失（docker compose 的 `pgdata` 卷）：全部业务数据不可用。
- 影响范围：`niceshoply` 交易事实源（catalog/cart/orders/payment/identity/extension/theme/networkconnector 等 schema）；Market/Network 为独立数据库（各自 `deploy/compose*.yaml`），按同一流程单独恢复。

## 2. 诊断步骤

1. 确认数据库连通性与磁盘：
   - `docker compose -f niceshoply/deploy/compose.yaml --profile deps ps postgres`
   - `docker exec niceshoply-pg pg_isready -U niceshoply`
   - `docker exec niceshoply-pg psql -U niceshoply -d niceshoply -tAc "select pg_database_size('niceshoply')"`（对比平时大小，骤降需警惕）
2. 确认 API 状态：`curl -sS http://localhost:8080/readyz` 与 `/healthz`；查看 api 日志中数据库错误（连接拒绝 / 认证失败 / 迁移未执行）。
3. 确认最近迁移：`docker exec niceshoply-pg psql -U niceshoply -d niceshoply -tAc "select max(version_id) from public.goose_db_version"`。
4. 若为迁移破坏：记录当前 `goose_db_version` 与最近发布版本（`CHANGELOG.md`/镜像 tag），暂停继续迁移。

## 3. 缓解与恢复

**先止血**：停止 worker 与 api 写入，避免在损坏库上继续落数据：

```bash
docker compose -f niceshoply/deploy/compose.yaml --profile app stop worker api
```

**定期演练/验证备份可用性**（不触碰源库；会创建并删除临时库 `niceshoply_restore_drill`）：

```bash
bash niceshoply-shared/deploy/scripts/backup-restore-drill.sh
# 期望输出：DRILL_OK dump_bytes=... schemas=... tables=... rows_total=...
# 可用环境变量覆盖：DRILL_PG_CONTAINER / DRILL_PG_USER / DRILL_SOURCE_DB / DRILL_TARGET_DB / DRILL_KEEP_TARGET=1
```

脚本步骤：`pg_dump -Fc` → 重建目标库 → `pg_restore --no-owner --no-privileges --exit-on-error` → 逐 schema/表/行数比对 → 清理目标库与 dump。

**真实恢复（生产/自托管）**：

1. 备份文件：`docker exec niceshoply-pg pg_dump -U niceshoply -d niceshoply -Fc -f /tmp/niceshoply-$(date +%Y%m%d%H%M%S).dump`，并复制到宿主机/异地存储（`docker cp niceshoply-pg:/tmp/<file> ./backups/`）。
2. 恢复到一个**新库**（不直接覆盖原库，保留取证）：`createdb niceshoply_restore` → `pg_restore -U niceshoply -d niceshoply_restore --no-owner --no-privileges --exit-on-error <dump>`。
3. 校验：`readyz` 用的同一连接串指向新库后可启动一个临时 api 实例验证 `/readyz` 200 与关键表行数（参考 drill 脚本的校验段）。
4. 切换：把 `DATABASE_URL` 指向恢复库（`deploy/.env` 中修改后 `docker compose ... up -d api worker migrate`）；或确认无误后把恢复库重命名为 `niceshoply`（需先停 api/worker）。
5. 启动并观察：`/readyz` 200、`/metrics` 的 5xx 速率回落、admin 登录与商品列表可用；Network Connector 启用时首轮 worker 会按游标继续同步（批次 `payload_json` 持久化可重试）。

## 4. 回滚 / Kill Switch

- **回滚到原库**：把 `DATABASE_URL` 改回原库并重启 api/worker；新库保留用于比对取证。
- **Kill Switch**：恢复期间保持 `worker` 停止；Network Connector 可通过 `NETWORK_CONNECTOR_ENABLED=false` 停用（见 `network-degradation.md`）。
- **RPO/RTO**：RPO 取决于最近一次 `pg_dump` 的时间；建议由 cron/外部调度每日备份并按本 runbook 每月演练一次（演练脚本失败即视为备份不可用）。

## 5. 事后复盘与改进

- 记录事故时间线、最近一次备份时间、丢失数据窗口、恢复耗时（RTO 实测）。
- 复核迁移流程（是否违反"扩展→收缩"原则，见 `release-rollback.md`）与备份保留策略。
- 若 drill 脚本在真实数据量下超时，调整脚本为批量查询（单次 SQL 生成全部表行数）并重跑演练。
