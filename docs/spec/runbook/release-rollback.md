# Runbook：发布与回滚

> 关联流水线：`.github/workflows/release.yml`（build/test/sbom/attest）、`niceshoply-shared/tools/release/*.sh`；关联清单：`niceshoply-shared/docs/04-实施与验收/05-开源发布检查清单.md`；关联任务：TASK-M5-05。

## 1. 现象与影响

- 新版本发布后出现 5xx 升高（`NiceShoplyApiHighErrorRate`）、`/readyz` 失败（迁移未完成/不兼容）、或关键链路（登录/商品/加购/下单/支付回调）回归。
- 影响范围：`niceshoply` 主站（api/worker/storefront/admin）以及可选的 `niceshoply-network` / `niceshoply-market` 独立服务。

## 2. 发布前检查（Pre-flight）

1. 代码与门禁：`niceshoply-shared` 的 `contracts` 测试（`go test ./...`）、`verify-arch`、`verify-spec` 全绿；各服务仓库 `verify-api`/`verify-api-repo` 全绿；`pnpm -C niceshoply/admin build`、`pnpm -C niceshoply/storefront build`。
2. 版本与镜像：`VERSION` 与 `contracts/compatibility.yaml` 的 `release` 一致；镜像 tag 固定（`NICESHOPLY_IMAGE_PREFIX` + `NICESHOPLY_VERSION`，见 `deploy/compose.images.yaml`），**不使用浮动 `latest` 上线**。
3. 发布制品：`bash niceshoply-shared/tools/release/test.sh`（SBOM/校验和/签名策略，无签名密钥时脚本以 exit 3 明确失败而非伪造签名）；`release.yml` 的 `sbom` 与 `attest-images` 任务通过。
4. 备份：发布前执行一次 `bash niceshoply-shared/deploy/scripts/backup-restore-drill.sh` 确认备份链路可用，并对生产库做一次 `pg_dump` 留档。
5. 变更审阅：迁移必须遵循"扩展→收缩"（先加可空列/新表 → 回填 → 切读写 → 后续版本再删旧列），保证上一版本镜像仍能对同一库工作。

## 3. 发布步骤

1. 拉取新镜像：`docker compose -f niceshoply/deploy/compose.yaml -f niceshoply/deploy/compose.images.yaml --profile app --profile web pull`。
2. 迁移（独立 job，失败即停）：`docker compose ... --profile app run --rm migrate`（等价 `goose up`）；确认 `public.goose_db_version` 最大版本与预期一致。
3. 先 api 后 worker：`docker compose ... --profile app up -d api` → 观察 `/healthz`、`/readyz` 200 与 `/metrics` 3 分钟 → `up -d worker`。
4. 再前端：`--profile web up -d storefront admin`；验证首页、登录、商品详情、加购、结算。
5. 可选服务：`niceshoply-network`/`niceshoply-market` 按各自 compose 独立升级（见 `niceshoply-shared/docs/04-实施与验收/06-Market与Network独立部署安装指南.md`）；升级顺序 `contracts → SDK → 服务端 → 消费方`。
6. 冒烟清单：`GET /healthz`、`GET /readyz`、管理员登录、公开商品列表、加购→报价→下单→沙箱支付回调（参考集成测试 `orders_test.go`/`payment_test.go`）、扩展包列表、主题状态、`GET /api/admin/v1/network-connector`（启用时）。

## 4. 回滚 / Kill Switch

**应用回滚（首选，分钟级）**：把镜像 tag 改回上一版本（`NICESHOPLY_VERSION=<previous>`）并 `up -d api worker storefront admin`。由于迁移遵循扩展-收缩，上一版本镜像可继续运行在新库结构上。

**禁止**：在事故中直接执行破坏性的 `goose down`（会删列/删表且不可逆）。若新迁移确实不可逆且造成数据问题：
1. 停止 api/worker（`compose stop api worker`）；
2. 按 `backup-restore.md` 从发布前 `pg_dump` 恢复到**新库**并校验；
3. 切 `DATABASE_URL` 到恢复库并启动上一版本镜像；
4. 保留问题库取证并复盘迁移审阅流程。

**Kill Switch（无需回滚镜像即可止血）**：

- Network Connector：`NETWORK_CONNECTOR_ENABLED=false`（或后台 disconnect）→ Connector 停止出站，交易路径不受影响。
- Market 集成：清空 `MARKET_BASE_URL`（或让 Network/Market 不可达）→ 市场端点返回 503 `MARKET_UNAVAILABLE`，本地 zip/上传安装照常。
- 扩展：`EXTENSION_ALLOW_UNSIGNED=false`（默认）禁止未签名包；必要时停用具体扩展实例。
- 支付：`PAYMENT_PROVIDERS` 仅保留 `sandbox` 或按网关控制台停用通道。

## 5. 事后复盘与改进

- 记录：发布时间线、首个异常指标/告警、回滚触发条件与耗时（MTTR）、是否触发数据恢复（RTO/RPO 实测）。
- 将回归用例补充到对应 `tests/integration` 或 `tests/compat`，并把发现的问题登记到 `docs/ai/debt.md`（含 Owner 与清理触发条件）。
- 若发布流水线中 SBOM/attest 或签名校验被跳过，必须记录原因并补齐（发布检查清单中的勾选项）。
