# Changelog — niceshoply

## [Unreleased]
- 许可证（P-001 关闭，2026-12-31）：新增 `LICENSE`（Apache License 2.0），`README.md` 许可证节更新为 Apache-2.0。
- 迁移修正：`20270101000001_platform_init.sql` 中 `platform.outbox`、`platform.audit_logs` 主键改为表级 `PRIMARY KEY (tenant_id, id)`（ADR-012 对齐，archcheck 0 warning）；`api/internal/gen/contracts/*/server.gen.go` 因契约 embedded spec 的 `info.license` 更新为 `Apache-2.0` 而重新生成；`contracts.lock` 生成时间更新。
- 部署：`deploy/compose.yaml` 移除 `api` 对尚未使用的 `redis` 的 `depends_on` 并加注（Redis 为 0.2.0 预留，ADR-021）。
- 规格与债务：新增 `docs/spec/domain/order.md`、`docs/spec/features/orders.md`、`docs/spec/extensions/README.md`（修复 `docs/ai/INDEX.md` 死链）；`docs/ai/debt.md` 登记 `DEBT-M1-007`（邮件通知 REQ-NICESHOPLY-051）、`DEBT-M1-008`（搜索筛选/FTS REQ-NICESHOPLY-016）、`DEBT-M1-009`（品牌实体/媒体上传 REQ-NICESHOPLY-011），目标 0.2.0；`docs/ai/INDEX.md` 更新。

## [0.1.0] — 2026-12-31

### Added
- M0 骨架（TASK-M0-02/05/06/07）：Go API 与 Worker 最小可运行入口、`/healthz`；平台初始化迁移（`platform.feature_flags`、`platform.feature_flag_tenant_overrides`、`platform.outbox`、`platform.idempotency_keys`、`platform.audit_logs`）；`sqlc.yaml`、`.golangci.yml`、`oapi-codegen.yaml`；AI 规格包（`docs/spec`、`docs/ai`）与 `contracts.lock`。

### M1 商城交易闭环 MVP（TASK-M1-01～M1-11）
- 身份与 OIDC：会员注册/登录/刷新/登出、邮箱密码、Ed25519 OIDC 授权码 + PKCE（discovery/JWKS/authorize/token/revoke/userinfo）、管理端登录与 RBAC、登录限流、`platform.audit_logs` 审计基础。
- 目录与内容：商品/SKU、分类/品牌、类型化属性、选项（含自由文本）、媒体、多语言（en/zh）、slug 301 重定向折叠、管理端 CRUD；页面/博客富文本净化。
- 购物车与计价：游客/会员购物车与登录合并、服务端重算价格/优惠/税费/运费、`pricing_version` 与 `price_changed`、多币种限制、可解释明细。
- 订单与库存：`Idempotency-Key` 幂等下单、订单快照、订单状态机（6 值）、数据库原子库存预占/提交/释放与防超卖、超时未支付自动取消、本地事务 + Outbox（契约事件 `order.*`、`payment.*`、`refund.*`、`product.changed`、`product.unpublished`、`slug.changed`）、多租户隔离。
- 支付与退款：支付适配器接口、沙箱支付（`cmd/sandbox-pay`）、回调 HMAC 验签/金额/归属/状态校验与幂等、拒绝回调审计、超时补偿（`ExpirePendingPayments`）、全额/部分退款（禁止超额、库存回补、审计）。
- 履约：后台发货/运单、客户确认收货、未支付取消。
- Webhook：签名 v1、退避重试、DLQ（`dead`）与重放、投递列表管理端点。
- 可观测与部署：OTel Trace/Metrics（`OTEL_EXPORTER_OTLP_ENDPOINT` 为空时 no-op）、访问日志 `trace_id`/`span_id`、`/metrics` Prometheus 端点、`/readyz`；多阶段 `Dockerfile`；`deploy/compose.yaml` 新增 `app`（migrate/seed/api/worker）与 `otel` profile、`deploy/otel-collector.yaml`。
- 特性开关：`internal/platform/flags`（DB + 进程缓存 30s + 主动失效 + 租户覆盖优先 + 过期关闭）、3 个已登记 flag（`storefront.new_nav`、`catalog.search_v2`、`checkout.express`）、管理端更新（必填 reason + 审计）、客户端白名单端点。
- 前端：`storefront/`（默认主题 + 组件 registry v1 骨架，商品/购物车/结算/登录/OIDC 回调/订单/内容页）与 `admin/`（商品/订单/发货/退款/特性开关）。
- 规格与测试：35 张 M1 UC 规格卡（AUTH-001～005、CAT-001～005、CART-001～004、ORD-001～005、PAY-001～005、RF-001～004、TENANT-001～003、FLAG-001～004）全部 `passing`；14 个包单元测试 + 35 个集成测试函数；SDK TS 消费方编译测试。

- 自托管一键部署（ADR-020）：`deploy/compose.yaml`（deps/app/web/otel/extras profile，必填密钥缺失即报错）、`deploy/compose.images.yaml`（GHCR 预构建镜像覆盖）、`deploy/otel-collector.yaml`、`deploy/.env.example`；`storefront/Dockerfile`、`admin/Dockerfile`（Next standalone，非 root）；`.github/workflows/release.yml`（`v*` tag 发布 `niceshoply-api`/`niceshoply-storefront`/`niceshoply-admin`）；`SEED_OIDC_REDIRECT_URIS` 可配置 OIDC 回调；README 改为部署优先；`make verify` 自包含、`make verify-full` 额外调用共享仓库工具、新增 `up/up-images/down/logs`。