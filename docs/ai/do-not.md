# niceshoply 补充禁止事项（docs/ai/do-not.md）

以下事项在本产品内**绝对禁止**（与全局 `docs/03-AI开发规格包/05-禁止事项与架构约束.md` 同等效力）：

1. 跨模块导入 `repo`/`http`/`domain`：跨模块只允许 `app` 接口与 `events` 事件契约（`make arch` 强制）。
2. 事务内同步调用外部 HTTP（支付网关、物流、通知、Market、Network、AI）。
3. 库存"先查后减"或任何无锁/无条件更新写法；必须使用数据库原子条件更新/行锁 + 唯一约束 + 不可变流水。
4. 写接口无 `Idempotency-Key`/业务唯一约束；支付回调不验签、不校验金额/币种/订单归属、不防重放。
5. 任何 SQL/表/缓存 key/Outbox/审计/对象存储 key 缺 `tenant_id`；对外 API 返回 `tenant_id`。
6. 用浮点存金额、混币种相加、本地时区时间入库、对外暴露自增 ID。
7. 用 Feature Flag 控制支付验签、金额/库存计算正确性、鉴权/权限校验。
8. 为插件分配独立 Postgres schema 或执行第三方 SQL 迁移；把插件加载进主进程。
9. 手改 `contracts/` 生成的代码（`internal/gen/`）或未走 RFC 修改 `contracts/`。
10. 修改/删除测试断言、保留未登记的 `known_failure`、在核心交易域只覆盖 happy path。
