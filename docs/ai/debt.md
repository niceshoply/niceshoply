# 技术债台账（niceshoply）

> 字段：ID、描述、引入任务、原因、影响、风险等级、负责人、清理触发条件、目标版本。
> `known_failure` 的 UC 与 parity 夹具必须登记在此（`make traceability` 检查）。

## 1. known_failure 清单（main 分支允许，发布 tag 不允许）

| ID | 说明 | 引入任务 | 登记日期 |
|---|---|---|---|
| （当前无） | | | |

## 2. 技术债

| ID | 描述 | 引入任务 | 原因 | 影响 | 风险 | 负责人 | 清理触发条件 | 目标版本 |
|---|---|---|---|---|---|---|---|---|
| DEBT-M1-001 | Feature Flag 仅使用进程内缓存（30s TTL + 主动失效），未接 Redis 分布式缓存/广播失效 | TASK-M1-11 | M1 单实例部署，DB 为唯一事实来源；Redis 适配器在 M2 引入 | 多实例部署时其他实例最多延迟 30 秒生效（满足 UC-FLAG-002 ≤30s 要求） | 低 | platform | 部署多实例 API 或 0.2.0 缓存模块启用时实现 Redis 缓存 + pub/sub 失效（ADR-021） | 0.2.0 |
| DEBT-M1-002 | 支付对账仅实现本地超时补偿（TTL 过期 + 回调事件去重 + 日志/审计），未实现真实网关主动查单 | TASK-M1-05 | M1 仅沙箱网关（无外部查询源） | 真实网关回调丢失时需等待超时任务关单，无法由网关侧状态主动纠正 | 低 | payment | 接入真实支付网关适配器时实现 Provider.QueryPayment 与定时对账任务 | 0.3.0 |
| DEBT-M1-003 | Redis key 前缀 `t:{tenant_id}:` 与对象存储 key 前缀 `t/{tenant_id}/` 仅停留在约定，运行时代码尚未使用 Redis/对象存储 | TASK-M1-04 | M1 限流/幂等/缓存均落在 PostgreSQL，媒体仅存 URL 字符串 | UC-TENANT-003 在 DB 层（Outbox/审计/幂等键/Webhook 信封）验证租户隔离，缓存/存储前缀待接入时验证 | 低 | platform | 0.2.0 引入 Redis 缓存限流与媒体对象存储时按前缀规范实现并补充测试（ADR-021） | 0.2.0 |
| DEBT-M1-004 | 退款回补库存按退款分摊比例向下取整计算数量，部分退款金额小于单件价时不回补；不支持部分数量回补的退货单模型 | TASK-M1-06 | 无退货单/售后单实体，按订单项比例近似 | 小额部分退款不产生库存回补，全额退款回补全部数量 | 低 | orders | M2 引入退货/售后单（退货数量显式输入）时替换比例近似算法 | 0.3.0 |
| DEBT-M1-005 | 当前首次重放/服务端限流基于单进程内存（登录限流），多实例不共享 | TASK-M1-01 | 同 DEBT-M1-001，M1 单实例 | 多实例下登录限流阈值按实例生效 | 低 | identity | 多实例部署时迁移至 Redis 计数（`t:{tenant_id}:` 前缀，ADR-021） | 0.2.0 |
| DEBT-M1-006 | 浏览器端 E2E（Playwright）未建立：`storefront/` 与 `admin/` 仅通过 `tsc --noEmit` 与 `next build` 验证，未在真实浏览器中做交互回归；Next 前端未接入 OTel；错误跟踪（Sentry）未接入 | TASK-M1-07、TASK-M1-09 | M1 首期以 API 集成测试与全量冒烟脚本覆盖交易闭环，浏览器 E2E 需在开发机/CI 安装 Playwright 浏览器后补充 | 前端页面渲染/交互缺陷只能靠构建与人工验证发现 | 中 | frontend/platform | M2 前端迭代启动前补充 Playwright 冒烟（建商品→加购→下单→沙箱支付→后台发货）并接入 CI | 0.2.0 |
| DEBT-M1-007 | **REQ-NICESHOPLY-051（P0）邮件通知未实现**：无 notification 模块、无 SMTP/邮件发送代码，Worker 仅运行超时任务与 Outbox 投递；订单确认、支付成功、发货、退款等业务通知邮件均不发送 | TASK-M1-06（M1 原定 P0 范围） | M1 聚焦交易闭环与 Outbox 基础设施，通知模块未纳入实现；`deploy/compose.yaml` 仅保留 mailpit（extras profile）供后续测试 | 用户收不到任何邮件通知，只能登录站点查询订单状态；不影响交易与支付正确性 | 中 | notification | 0.2.0 引入 `internal/notification` 模块：模板渲染 + SMTP/Mailpit 适配 + 消费 Outbox `order.*`/`payment.*`/`refund.*` 事件 + 通知记录表（含 `tenant_id`）+ 集成测试（ADR-021） | 0.2.0 |
| DEBT-M1-008 | **REQ-NICESHOPLY-016（P0）商品搜索与筛选不完整**：`catalog` 仅实现 `q` 关键字 `ILIKE '%q%'` 匹配商品名称 + 列表接口 `collectionHandle` 分类过滤；无价格区间/属性/选项等筛选、无 PostgreSQL FTS/`tsvector` 索引、无 SearchPort 抽象；`catalog.search_v2` flag 仅影响按本地化名称排序 | TASK-M1-02（M1 原定 P0 范围） | M1 优先完成目录/交易主链路，搜索仅做最小可用关键字过滤；P-008 中文分词/演进方案仍未拍板 | 买家无法按价格/属性筛选，大数据量下 `ILIKE` 全表扫描性能差；不影响下单 | 中 | catalog | 0.2.0 抽象 `SearchPort`（PG 实现）并补齐筛选参数（价格区间、属性/选项、排序、分页）+ FTS 索引与迁移 + 集成测试；按 P-008 评估中文分词方案（ADR-021） | 0.2.0 |
| DEBT-M1-009 | **REQ-NICESHOPLY-011（P0）品牌实体与媒体库/上传缺失**：`catalog.products.brand` 仅为 TEXT 字符串列，无 brands 表与品牌管理 API；无媒体库实体与上传接口，`catalog.product_images` 仅随商品创建/更新保存 url/alt/position 字符串，未接对象存储 | TASK-M1-02（M1 原定 P0 范围） | M1 以 URL 字符串最小可用方式支持商品图片；对象存储未接入（DEBT-M1-003、ADR-021） | 无法管理品牌实体/品牌页；图片需站长自备外链，无裁剪/变体/媒体库复用 | 中 | catalog | 0.2.0 新增 `brands` 表与品牌管理 API（含 `tenant_id`）、媒体库表与上传接口（S3 兼容对象存储 + 本地回退，key 前缀 `t/{tenant_id}/`）+ 清理/权限测试（ADR-021） | 0.2.0 |
