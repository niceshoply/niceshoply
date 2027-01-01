# niceshoply 上下文索引（docs/ai/INDEX.md）

> 本仓库为独立扁平产品仓库：下文路径相对本仓库根；共享仓库 `../niceshoply-shared/` 提供 `contracts/`、`packages/`、`tools/` 与规划文档 `docs/`。

| 任务类型 | 必读文件 | 典型允许路径 |
|---|---|---|
| 新增/修改 API 端点 | `AGENTS.md`、相关 feature spec、UC 规格卡、`contracts.lock`、对应 OpenAPI（`../niceshoply-shared/contracts/openapi/niceshoply-public-v1.yaml` 或 `niceshoply-admin-v1.yaml`）、对应 `internal/<module>` 与测试 | `api/internal/<module>/`、`api/migrations/`、相关测试、`docs/spec/` |
| 修改订单状态机 | `docs/spec/domain/order.md`、`docs/spec/features/orders.md`、状态机图（`../niceshoply-shared/docs/01-产品与领域/02` 第 4 节）、ADR | `api/internal/order/`、相关事件与测试；不得直接改其他模块表 |
| 新增前端页面 | `docs/spec/features/<feature>.md`、设计 Token、生成 SDK、Playwright 约定 | `admin/` 或 `storefront/` 对应 feature 目录 |
| 新增扩展点/扩展能力 | `docs/spec/extensions/README.md`（M2 建立具体规格）、`../niceshoply-shared/contracts/manifests/plugin.schema.json`、ADR-013、权限矩阵 | `api/internal/extension/`、同级 `../niceshoply-plugin-kit/`、模板、沙箱测试；跨系统变更需 RFC |
| 新增数据库迁移 | 数据规范（`../niceshoply-shared/docs/02-技术架构/03`）、本模块 schema、expand/contract 指南、ADR-012 | `api/migrations/`（文件名 `<ts>_<module>_<desc>.sql`）、相关 repo/测试 |
| 修复安全缺陷 | 安全基线（`../niceshoply-shared/docs/02-技术架构/05`）、威胁模型、相关测试 | 修复路径 + 新增安全回归测试；必要时先私密评审 |
| 修改契约 | `../niceshoply-shared/contracts/` 走 RFC 流程，不在产品仓库改 OpenAPI/Manifest | `../niceshoply-shared/contracts/` 相关目录 |
| 修改主题 DSL/组件 registry | `../niceshoply-shared/docs/01-产品与领域/05`、ADR-014、`../niceshoply-shared/contracts/manifests/` | `../niceshoply-shared/contracts/manifests/`、`storefront/`、同级 `../niceshoply-theme-kit/` |
| 修改特性开关 | `docs/spec/flags.md`、ADR-016、`../niceshoply-shared/contracts/openapi/niceshoply-admin-v1.yaml`（feature-flags） | `api/internal/platform/flags/`、相关测试、`../niceshoply-shared/packages/flags-ts/` |
| 补齐 0.2.0 P0 缺口（通知/搜索/品牌媒体） | `docs/ai/debt.md`（DEBT-M1-007/008/009）、`../niceshoply-shared/docs/04-实施与验收/adr/ADR-021-基础设施基线分阶段落地.md`、相关 UC 规格卡 | 对应 `api/internal/<module>/`、`api/migrations/`、集成测试与 `docs/spec/uc/` |
| 修改 Network Connector 客户端 | `docs/spec/features/network-connector.md`、`../niceshoply-shared/contracts/connector/v1/*`、`docs/spec/runbook/network-degradation.md`、UC-CONN-001..006 | `api/internal/networkconnector/`、`api/internal/catalog/app/network_feed.go`、`api/migrations/`（`*_networkconnector_*.sql`）、集成测试 `networkconnector_test.go` |
| 修改 Market 集成（可选上游） | `docs/spec/features/market-integration.md`、`docs/spec/extensions/package-management.md` §5.2、`../niceshoply-shared/contracts/openapi/niceshoply-market-*.yaml`、`docs/spec/runbook/market-outage.md`、UC-MKT-001..005 | `api/internal/platform/marketclient/`、`api/internal/extension/{domain,app,http}/`（market 相关）、`api/internal/theme/`、`api/migrations/`（`*_extension_market_source.sql`）、集成测试 `market_integration_test.go` |
| 运维演练 / 告警 / Runbook | `deploy/observability/{prometheus-alerts.yml,grafana-dashboard.json}`、`docs/spec/runbook/{backup-restore,release-rollback,network-degradation,market-outage}.md`、`../niceshoply-shared/deploy/scripts/backup-restore-drill.sh`、`../niceshoply-shared/docs/ai/evidence/ops-drill-2027-01-01.md` | `deploy/observability/`、`docs/spec/runbook/` |
| 修改 Theme Block 扩展会话 | `docs/spec/extensions/extension-webhooks-slots.md`、`extension-host.md`、`../niceshoply-shared/contracts/rfcs/RFC-2027-004-extension-webhooks-admin-slots.md`、UC-EXT-049/050 | `api/internal/extension/{domain/theme_extensions.go,app/theme_block_sessions.go,http/webhooks_slots.go}`、迁移 `*_extension_theme_block_sessions.sql`、集成测试 `extension_theme_block_session_test.go` |
| 修改媒体库对象存储 | `docs/spec/features/media.md`（§5.1）、ADR-021、UC-MEDIA-004/005 | `api/internal/media/`、`api/internal/platform/objstore/`、`api/internal/platform/config/config.go`、集成测试 `media_objstore_test.go` |
| 修改主题设置校验 | `docs/spec/features/theme-management.md` §7.1、UC-THEME-021/022/023、`../niceshoply-shared/contracts/manifests/theme-settings.schema.json`、`../niceshoply-theme-kit/sdk/validate.ts` | `api/internal/theme/domain/{bundle.go,settings_validate.go}`、`api/internal/theme/domain/labelkey_test.go`、`api/internal/theme/app/service.go`、集成测试 `theme_settings_validation_test.go` |
| 修改通知发送/审计/保留清理 | `docs/spec/features/notification.md`、UC-NOTIF-001..006 | `api/internal/notification/**`、`api/internal/worker/worker.go`、`api/internal/platform/config/config.go`、集成测试 `notification_w51_test.go` |
| 修改管理后台应用市场/网络连接界面 | `docs/spec/features/admin-market-network-ui.md`、UC-ADMIN-006/007、`docs/spec/features/{market-integration,network-connector}.md` | `admin/app/{market,network-connector}/`、`admin/lib/{market,network-connector}.ts`、`admin/lib/extensions.ts`、`admin/tests/` |
