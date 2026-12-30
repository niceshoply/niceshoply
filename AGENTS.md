# niceshoply/AGENTS.md

- 系统：`niceshoply`（交易事实源与平台核心）
- 目录：`api/`（Go 模块化单体 + worker）、`admin/`（Next.js 后台）、`storefront/`（Next.js 默认 Web 商城 + Theme Renderer）
- 必读：`docs/03-AI开发规格包/01-AI开发总规范.md`、本产品的 `docs/spec/`、`docs/ai/INDEX.md`、`contracts.lock`
- 模块边界：`internal/<module>/{domain,app,repo,http,events}`；禁止跨模块导入 `repo`；跨模块只导 `app`/`events`
- 所有表/查询/缓存/事件带 `tenant_id`（ADR-012）
- 扩展三层与主题 DSL 规则见 ADR-013/014
- 命令：`make -C niceshoply verify`、`cd niceshoply/api && go test -tags=integration ./...`
- 禁止：跨产品导入、修改 contracts 未走 RFC、手改生成物、测试造假
