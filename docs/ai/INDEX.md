# niceshoply 上下文索引（docs/ai/INDEX.md）

| 任务类型 | 必读文件 | 典型允许路径 |
|---|---|---|
| 新增/修改 API 端点 | `AGENTS.md`、相关 feature spec、UC 规格卡、`contracts.lock`、对应 OpenAPI（`contracts/openapi/niceshoply-public-v1.yaml` 或 `niceshoply-admin-v1.yaml`）、对应 `internal/<module>` 与测试 | `niceshoply/api/internal/<module>/`、`niceshoply/api/migrations/`、相关测试、`niceshoply/docs/spec/` |
| 修改订单状态机 | `docs/spec/domain/order.md`（M1 建立）、`docs/spec/features/orders.md`、状态机图（`docs/01-产品与领域/02` 第 4 节）、ADR | `niceshoply/api/internal/order/`、相关事件与测试；不得直接改其他模块表 |
| 新增前端页面 | `docs/spec/features/<feature>.md`、设计 Token、生成 SDK、Playwright 约定 | `niceshoply/admin/` 或 `niceshoply/storefront/` 对应 feature 目录 |
| 新增扩展点/扩展能力 | `docs/spec/extensions/`（M2）、`contracts/manifests/plugin.schema.json`、ADR-013、权限矩阵 | `niceshoply/api/internal/extension/`、`niceshoply-plugin-kit/`、模板、沙箱测试；跨系统变更需 RFC |
| 新增数据库迁移 | 数据规范（`docs/02-技术架构/03`）、本模块 schema、expand/contract 指南、ADR-012 | `niceshoply/api/migrations/`（文件名 `<ts>_<module>_<desc>.sql`）、相关 repo/测试 |
| 修复安全缺陷 | 安全基线（`docs/02-技术架构/05`）、威胁模型、相关测试 | 修复路径 + 新增安全回归测试；必要时先私密评审 |
| 修改契约 | `contracts/` 走 RFC 流程，不在实现产品改 OpenAPI/Manifest | `contracts/` 相关目录 |
| 修改主题 DSL/组件 registry | `docs/01-产品与领域/05`、ADR-014、`contracts/manifests/` | `contracts/manifests/`、`niceshoply/storefront/`、`niceshoply-theme-kit/` |
| 修改特性开关 | `docs/spec/flags.md`、ADR-016、`contracts/openapi/niceshoply-admin-v1.yaml`（feature-flags） | `niceshoply/api/internal/platform/flags/`、相关测试、`packages/flags-ts/` |
