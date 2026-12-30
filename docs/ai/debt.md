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
| DEBT-M1-001 | Feature Flag 仅使用进程内缓存（30s TTL + 主动失效），未接 Redis 分布式缓存/广播失效 | TASK-M1-11 | M1 单实例部署，DB 为唯一事实来源；Redis 适配器在 M2 引入 | 多实例部署时其他实例最多延迟 30 秒生效（满足 UC-FLAG-002 ≤30s 要求） | 低 | platform | 部署多实例 API 或 M2 缓存模块启用时实现 Redis 缓存 + pub/sub 失效 | 0.2.0 |
| DEBT-M1-002 | 支付对账仅实现本地超时补偿（TTL 过期 + 回调事件去重 + 日志/审计），未实现真实网关主动查单 | TASK-M1-05 | M1 仅沙箱网关（无外部查询源） | 真实网关回调丢失时需等待超时任务关单，无法由网关侧状态主动纠正 | 低 | payment | 接入真实支付网关适配器时实现 Provider.QueryPayment 与定时对账任务 | 0.3.0 |
| DEBT-M1-003 | Redis key 前缀 `t:{tenant_id}:` 与对象存储 key 前缀 `t/{tenant_id}/` 仅停留在约定，运行时代码尚未使用 Redis/对象存储 | TASK-M1-04 | M1 限流/幂等/缓存均落在 PostgreSQL，媒体仅存 URL 字符串 | UC-TENANT-003 在 DB 层（Outbox/审计/幂等键/Webhook 信封）验证租户隔离，缓存/存储前缀待接入时验证 | 低 | platform | M2 引入 Redis 缓存限流与媒体对象存储时按前缀规范实现并补充测试 | 0.2.0 |
| DEBT-M1-004 | 退款回补库存按退款分摊比例向下取整计算数量，部分退款金额小于单件价时不回补；不支持部分数量回补的退货单模型 | TASK-M1-06 | 无退货单/售后单实体，按订单项比例近似 | 小额部分退款不产生库存回补，全额退款回补全部数量 | 低 | orders | M2 引入退货/售后单（退货数量显式输入）时替换比例近似算法 | 0.3.0 |
| DEBT-M1-005 | 当前首次重放/服务端限流基于单进程内存（登录限流），多实例不共享 | TASK-M1-01 | 同 DEBT-M1-001，M1 单实例 | 多实例下登录限流阈值按实例生效 | 低 | identity | 多实例部署时迁移至 Redis 计数（`t:{tenant_id}:` 前缀） | 0.2.0 |
| DEBT-M1-006 | 浏览器端 E2E（Playwright）未建立：`niceshoply/storefront` 与 `niceshoply/admin` 仅通过 `tsc --noEmit` 与 `next build` 验证，未在真实浏览器中做交互回归；Next 前端未接入 OTel；错误跟踪（Sentry）未接入 | TASK-M1-07、TASK-M1-09 | M1 首期以 API 集成测试与全量冒烟脚本覆盖交易闭环，浏览器 E2E 需在开发机/CI 安装 Playwright 浏览器后补充 | 前端页面渲染/交互缺陷只能靠构建与人工验证发现 | 中 | frontend/platform | M2 前端迭代启动前补充 Playwright 冒烟（建商品→加购→下单→沙箱支付→后台发货）并接入 CI | 0.2.0 |
