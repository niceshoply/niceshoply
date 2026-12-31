# niceshoply/AGENTS.md

- 系统：`niceshoply`（交易事实源与平台核心）；独立产品仓库（扁平布局）
- 目录：`api/`（Go 模块化单体 + worker）、`admin/`（Next.js 后台）、`storefront/`（Next.js 默认 Web 商城 + Theme Renderer）、`docs/`（产品 spec/ai）、`deploy/`、`tests/`、`e2e/`
- 共享仓库：`../niceshoply-shared/`（`contracts/`、`packages/`、`tools/`、`deploy/`、`docs/` 规划文档）；跨系统契约与规划以共享仓库为准
- 必读：`../niceshoply-shared/docs/03-AI开发规格包/01-AI开发总规范.md`、本产品 `docs/spec/`、`docs/ai/INDEX.md`、`contracts.lock`
- 模块边界：`api/internal/<module>/{domain,app,http}`；禁止跨模块导入 `http`/`domain`；跨模块只导 `app`/`events`（`server` 为组合根例外）
- 所有表/查询/缓存/事件带 `tenant_id`（ADR-012）
- 扩展三层与主题 DSL 规则见 ADR-013/014
- 命令：`make verify`（需同级检出共享仓库 `../niceshoply-shared`）、`cd api && go test -tags=integration ./...`、`pnpm -C admin typecheck`、`pnpm -C storefront build`
- 禁止：跨产品导入、修改 contracts 未走 RFC、手改生成物（`api/internal/gen/`）、测试造假
