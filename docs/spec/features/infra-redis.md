# 功能规格：Redis 基础设施适配（连接降级 / Flag 失效广播 / 分布式登录限流）

- 需求 ID：`REQ-NICESHOPLY-059`（特性开关）、`REQ-NICESHOPLY-002`（会员注册/登录：登录限流与风控基础）
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：In Progress（实现完成、验证通过，待 lead 审查与 traceability 集成后置 Verified）
- 版本：v0.1
- 负责人/评审人：W8（实现）/ lead（评审）
- 关联契约：无新增/变更跨系统契约（内部基础设施适配；Redis 仅为非事实源）
- 关联 ADR/RFC/TASK：ADR-021 a) Redis 8 与 b) pub/sub 失效广播、ADR-012（`tenant_id` 与缓存 key 前缀）、DEBT-M1-001、DEBT-M1-005、DEBT-M1-003（部分）

## 1. 背景与目标

- 用户/业务问题：0.1.0 的 Feature Flag 缓存（DEBT-M1-001）与登录限流（DEBT-M1-005）都是进程内实现，只能满足单实例语义；多实例部署时 flag 更新最多延迟 30s 生效、登录限流阈值按实例放大。`t:{tenant_id}:` Redis key 约定（DEBT-M1-003）仅停留在文档，运行时代码尚未使用 Redis。
- 本功能目标：
  1. 新建 `api/internal/platform/redisx`：统一创建 Redis 客户端（短超时、有限重试、禁用值），统一租户级/全局 key 构造。
  2. Feature Flag 失效广播（ADR-021 b）：保留 DB 为唯一事实来源与 30s 本地缓存（TTL、回源失败回落安全默认值），开关更新后通过 Redis pub/sub 通知其它实例立即清本地缓存。
  3. 分布式登录限流（ADR-021 a）：在 `platform/ratelimit` 新增 Redis 固定窗口实现，语义与进程内 `Limiter` 一致；identity 登录/管理端登录按当前租户使用 `t:{tenant_id}:` 前缀 key；Redis 故障自动回退进程内限流器。
  4. 无 Redis / Redis 不可达时不改变既有行为，不阻塞请求、不 panic、不向用户暴露错误。
- 成功度量（可观察）：`verify-api.ps1 -Database niceshoply_w8 -Integration` 通过（含新增集成测试与既有全部集成测试）；`verify-arch.ps1` 通过；gofmt 输出为空；Redis 不可达场景单次调用 < 2s。

## 2. 非目标

- 不实现 Redis 分布式 flag 值缓存（DB 仍为事实来源，本任务只做广播失效，避免缓存一致性复杂度）。
- 不接入 Asynq 任务队列（ADR-021 d，另行评审）；不改 `deploy/compose.yaml`、`deploy/.env.example`（`REDIS_URL` 由 lead 统一接线）。
- 不改对象存储 / S3（另一 worker）、不改身份模块其它逻辑、不改对外 HTTP API/契约/错误码。
- 不引入新的配置字段（复用已预置的 `config.Config.RedisURL`、`RedisKeyPrefix`）。
- 不实现跨租户共享限流或全局限流策略；限流阈值维持既有 `5 次 / 1 分钟`。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 管理员 | 通过既有 `PUT /api/admin/v1/feature-flags/{key}` 更新开关（触发本地清缓存 + 广播失效） | 不能绕过 `platform:flags.write` 权限/审计读取 Redis |
| 会员/游客 | 经既有登录/管理端登录入口受固定窗口限流保护（5 次失败/分钟 → 429 `RATE_LIMITED`） | 不能读取/写入 Redis key |
| 开发者/运维 | 通过 `redisx`、`flags.NewServiceWithRedis`、`ratelimit.NewRedisLimiter` 装配 Redis 能力；通过 `REDIS_URL`（空或 `off` 禁用）与 `REDIS_KEY_PREFIX` 配置 | 不能手改生成物、不能以空租户 ID 构造租户 key |

权限点/scope：无新增权限点。

## 4. 用户流程与交互

1. 前置条件：环境已配置 `REDIS_URL`（如 `redis://host:6379/0`）指向可用 Redis 8；或为空/`off` 表示禁用。
2. 主流程（flag 更新）：
   - 实例 A 处理管理端更新：DB 更新成功 → `Update` 清本地缓存 → 异步向频道 `<keyPrefix>:flags:invalidate` 发布 JSON 失效消息；
   - 各实例（含 A、B）后台订阅收到消息 → 仅清本地缓存（不再发布）→ 后续 `Evaluate` 回源 DB 读到新值并重新缓存。
3. 主流程（登录限流）：
   - 登录失败时调用 `Fail(key, now)`：Redis 原子 `INCR` + 首次 `PEXPIRE window`；
   - 登录前 `Blocked(key, now)`：Redis 原子读取计数与 `PTTL`，计数 ≥ max 返回阻止与剩余等待时间；第 6 次请求返回 429 `RATE_LIMITED`（含 `Retry-After`）；
   - 登录成功调用 `Reset(key)` 删除计数。
4. 异常/降级流程：
   - `REDIS_URL` 为空/`off`/非法：不创建客户端，flags 保持 `NewService(d)` 进程内缓存，identity 保持 `ratelimit.New(5, time.Minute)`；
   - Redis 不可达/超时：flag 订阅后台退避重试、发布失败仅限频 warn 并由 30s TTL 兜底；限流调用回退进程内 `Limiter`；
   - Redis 恢复：限流器在熔断冷却期（5s）结束后的下一次调用重新探测 Redis，成功即自动切回 Redis 路径；flag 订阅自动重连并重新订阅。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | `REDIS_URL` 为空或 `"off"`（TrimSpace、忽略大小写）时禁用 Redis 适配，`redisx.New` 返回 `(nil, nil)` | 任务卡 / config.go 注释 |
| R-002 | Redis 客户端短超时：`DialTimeout`/`ReadTimeout`/`WriteTimeout` 均 300ms，`MaxRetries=1`、`DialerRetries=1`；惰性建连（构造不访问网络） | ADR-021、任务卡 |
| R-003 | 租户级 key 统一 `t:{tenant_id}:<parts...>`（`redisx.Key`）；`tenantID` 为空/全空白返回空串（安全值，禁止空租户共享 key）；全局 key 为 `<prefix>:<parts...>`（`redisx.GlobalKey`，prefix 空回落 `niceshoply`） | ADR-012 §2.5、ADR-021、`03-数据与存储架构.md` §4 |
| R-004 | Flag 缓存仍为进程内缓存，TTL 30s；DB 为唯一事实来源；DB 回源失败返回 `Default(key)` 安全默认值（保持既有行为）；不新增 Redis flag 值缓存 | ADR-016 / DEBT-M1-001 范围 |
| R-005 | Flag 失效频道 `<keyPrefix>:flags:invalidate`（`flags.InvalidationChannel`）；消息 JSON `{type:"flags.invalidate", tenant_id?, key?, origin, at}`；`tenant_id` 为空表示全局失效（清空全部本地缓存），否则只清该租户（带 `key` 时只清该开关）；收到消息只清本地缓存不重新发布；无法解析的消息保守清空全部缓存、未知类型忽略 | 本规格 |
| R-006 | `flags.Service.Update`（全局开关更新）广播全局失效；`SetTenantOverride` 广播该租户 + 开关级失效；`Invalidate()` 立即清本地缓存并广播全局失效。写路径广播延迟 50ms 以规避调用方事务（`InTx`）尚未提交时其他实例回源缓存旧值；失效消息幂等，TTL 30s 兜底 | 本规格（事务提交顺序） |
| R-007 | Redis 订阅在后台 goroutine：先 `Receive` 确认订阅成功再关闭 `SubscriptionReady()` channel；断开后按 200ms→5s 指数退避重连；发布队列容量 32，队满非阻塞丢弃（幂等 + TTL 兜底）；warn 日志 30s 限频 | 任务卡健壮性要求 |
| R-008 | 分布式限流使用 Redis 固定窗口：`Fail` 通过 Lua 原子 `INCR` + `PEXPIRE(window)`（首次计数或缺失 TTL 时设置，防永久封禁）；`Blocked` 通过 Lua 原子读取计数与 `PTTL`，`count ≥ max` 且有 TTL 时返回 `(true, ttl)`；`Reset` 删除 key。窗口从首次失败起算，语义与进程内 `Limiter` 一致 | ADR-021 a / DEBT-M1-005 / UC-AUTH-005 |
| R-009 | 登录限流 key 由 identity 通过 `redisx.Key(tenant.FromContext(ctx), "ratelimit", "login", kind, ip, secure.HashToken(email)[:16])` 构造（`kind` 为 `customer` / `admin`），进程内回退与 Redis 共用同一 key 文本；保持 `max=5, window=1m` | ADR-012、任务卡 |
| R-010 | 限流回退：`rdb == nil`、key 为空或 Redis 操作错误/超时时使用内部进程内 `Limiter`；Redis 出错后进入 5s 熔断冷却期（期间不再尝试 Redis，避免每次请求都等待超时），冷却结束后的下一次调用重新探测 Redis；`Reset` 同时清本地回退计数；warn 日志 30s 限频 | 任务卡回退要求 |
| R-011 | 保留 `ratelimit.New(max, window)` 与 `*ratelimit.Limiter` 既有类型/方法；新增 `ratelimit.Store` 接口（`Blocked`/`Fail`/`Reset`）供 identity 切换实现；保留 `flags.NewService(d *db.DB) *Service` 签名与既有行为 | 任务卡兼容性要求 |
| R-012 | `server.New` 尝试用 `cfg.RedisURL`/`cfg.RedisKeyPrefix` 创建客户端：成功则 `flags.NewServiceWithRedis(d, rdb, cfg.RedisKeyPrefix)`，禁用/非法 URL 回退 `flags.NewService(d)`；`identityapp.New(d, cfg)` 自行按 `cfg.RedisURL` 构造限流器 | 任务卡最小装配要求 |

## 6. 状态机与生命周期

不适用（无业务状态机）。补充说明：

- Flag 本地缓存条目：未命中 → DB 加载成功写入缓存（`at=now`，TTL 30s）→ 本地 `Invalidate`/收到广播消息删除 → 下次 `Evaluate` 回源。DB 加载失败不写缓存，每次返回安全默认值。
- Flag Redis 订阅：`INIT` →（`Receive` 成功）`SUBSCRIBED`（置 Ready）→（读错误/连接断开）退避重连 → `Close()` 取消上下文并关闭 PubSub。
- 限流器熔断：`HEALTHY` →（Redis 错误）`COOLDOWN(5s)` →（冷却结束下一次调用探测）→ 成功 `HEALTHY` / 失败重新 `COOLDOWN(5s)`。

## 7. 数据模型

- 不新增/修改数据库表与迁移；Redis 仅存非事实源状态：
  - 限流计数 key：`t:{tenant_id}:ratelimit:login:{customer|admin}:{ip}:{sha256(email)[:16]}`，值为计数器整数，TTL = 窗口（1 分钟）；
  - Pub/Sub 频道：`<RedisKeyPrefix>:flags:invalidate`（默认 `niceshoply:flags:invalidate`），不持久化消息。
- 数据所有权/模块归属：`platform/redisx`（连接与命名）、`platform/flags`（广播协议）、`platform/ratelimit`（计数器）、`identity/app`（登录限流接入）。
- 迁移/兼容要求：无迁移；删除 Redis 数据仅影响限流临时计数与失效消息（TTL 兜底恢复）。
- 审计/保留/隐私要求：Redis key 中邮箱只保留 SHA-256 前 16 位十六进制摘要，不存明文邮箱/密码；flag 变更审计仍由既有 `httpapi.updateFlag` 写 `platform.audit_logs`，本功能不改审计。
- 扩展数据：不涉及。
- Feature Flag：未新增 flag；复用 `niceshoply.storefront.new_nav` 等已登记开关。

## 8. 接口与事件

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | — | — | 无新增/变更 HTTP API；既有 `PUT /api/admin/v1/feature-flags/{key}`、`GET /api/v1/meta/flags`、`POST /api/v1/auth/login`、`POST /api/admin/v1/auth/login` 语义不变 |
| Event | — | — | 无新增/变更 Outbox 事件；内部 Redis Pub/Sub 消息 `flags.invalidate`（非跨系统契约） |
| Webhook | — | — | 无 |

错误码：无新增；登录限流继续返回既有 `RATE_LIMITED`（HTTP 429 + `Retry-After`）。

## 9. 边界与失败处理

- 幂等/并发：失效消息幂等（只清缓存）；Redis 限流 `INCR` + `PEXPIRE` 用 Lua 保证原子，避免并发下无过期时间；flag 缓存读写由 `sync.RWMutex` 保护。
- 超时/重试/补偿：Redis 客户端 300ms 超时、1 次重试；限流单次操作 500ms context 超时；flag 订阅指数退避重连（≤5s）；发布 500ms 超时。
- 降级（可选系统不可用时）：Redis 是可选依赖。禁用/不可达时：flag 退回现有进程内缓存 + DB 回源（TTL 30s 兜底跨实例最终一致）；登录限流回退进程内固定窗口（单实例语义），不影响登录可用性，不向用户报错。
- 安全/越权/输入校验：所有 Redis key 带 `t:{tenant_id}:` 前缀；`redisx.Key` 对空 tenantID 返回空串，`RedisLimiter` 对空 key 不访问 Redis 直接走进程内回退；不记录/不缓存敏感明文；日志只记错误摘要。
- 依赖系统故障：Redis 故障不阻塞请求；PostgreSQL 故障时 flag `Evaluate` 仍返回安全默认值（既有行为）。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态（known_failure/passing） |
|---|---|---|---|---|---|
| UC-INFRA-001 | 两个 `flags.Service` 连接同一 Redis 并订阅同一失效频道；同一租户开关缓存已预热 | 直接改库后经实例 A 的 `Update` 更新开关；另直接改库后调用 A 的 `Invalidate()` | B 在旧缓存未过期时仍读到旧值（命中缓存）；随后 ≤2s 读到新值（≪30s TTL，证明广播失效）；收到消息不重新发布 | `niceshoply/api/tests/integration/infra_redis_test.go#TestFlagInvalidationBroadcastAcrossInstances`；单测 `niceshoply/api/internal/platform/flags/flags_redis_test.go#TestInvalidationMessageScopedCacheClear`、`#TestInvalidationChannelNaming` | passing |
| UC-INFRA-002 | 两个 `RedisLimiter`（max=3、window=1m）共享同一 key；identity 服务配置可用 Redis | A 失败 3 次后 B 检查 `Blocked`；A `Reset`；200ms 短窗口后检查；identity 连续错误登录 5 次后第 6 次 | B `Blocked==true` 且 retry>0；Reset 后解除；窗口过期自动解除；identity 第 6 次返回 `RATE_LIMITED` | `niceshoply/api/tests/integration/infra_redis_test.go#TestRedisRateLimitSharedAcrossInstances`、`#TestRedisLoginRateLimitTenantScoped` | passing |
| UC-INFRA-003 | 两个不同租户 A/B 触发登录失败；`redisx` 单元测试 | A 达到上限；扫描 Redis 中 `t:{tenantA}:ratelimit:*`；检查 `Key`/`GlobalKey`/禁用值 | `Key("")` 返回空串；租户 key 以 `t:{tenant_id}:` 开头，全局 key 以 `<prefix>:` 开头；Redis 实际 key 带租户前缀与正 TTL；B 不受 A 限流影响且写自己的租户前缀 key | `niceshoply/api/tests/integration/infra_redis_test.go#TestRedisRateLimitKeyPrefixAndTenantIsolation`、`#TestRedisLoginRateLimitTenantScoped`；单测 `niceshoply/api/internal/platform/redisx/redisx_test.go#TestKeyTenantPrefixAndGlobalKey`、`#TestKeyEmptyTenantReturnsEmpty`、`#TestNewDisabledAndTimeouts` | passing |
| UC-INFRA-004 | Redis 指向不可达地址 `redis://127.0.0.1:1/0`（短超时） | 用 `RedisLimiter` 记录失败并检查；`identity.New` 配置该地址后连续错误登录；冷却期后探测判定 | 自动回退进程内固定窗口并阻止；单次判定与 6 次登录 <2s；第 6 次返回 `RATE_LIMITED`；Reset 清回退计数；冷却期结束重新探测 Redis | `niceshoply/api/tests/integration/infra_redis_test.go#TestRedisLimiterFallbackWhenRedisUnreachable`；单测 `niceshoply/api/internal/platform/ratelimit/redis_limiter_test.go#TestRedisLimiterNilClientUsesProcessLimiter`、`#TestRedisLimiterFallbackWhenRedisUnreachable`、`#TestRedisLimiterRetriesAfterCooldown` | passing |
| UC-INFRA-005 | Redis 指向不可达地址；以及 `rdb=nil` 未启用 Redis | 构造启用 Redis 广播的 `flags.Service` 调用 `Evaluate`/`Invalidate`/`Close` | Evaluate 正常回源 DB 返回安全默认值且 <2s；Invalidate 不被阻塞；`Close` 幂等不 panic；nil Redis 行为与 `NewService` 一致 | `niceshoply/api/tests/integration/infra_redis_test.go#TestFlagServiceEvaluateWithUnavailableRedis`；单测 `niceshoply/api/internal/platform/flags/flags_redis_test.go#TestServiceWithNilRedisIsSafe` | passing |

## 11. 测试与证据

- 单元测试：
  - `api/internal/platform/redisx/redisx_test.go`：`TestNewDisabledAndTimeouts`、`TestKeyTenantPrefixAndGlobalKey`、`TestKeyEmptyTenantReturnsEmpty`。
  - `api/internal/platform/ratelimit/redis_limiter_test.go`：`TestRedisLimiterNilClientUsesProcessLimiter`、`TestRedisLimiterFallbackWhenRedisUnreachable`、`TestRedisLimiterRetriesAfterCooldown`。
  - `api/internal/platform/flags/flags_redis_test.go`：`TestInvalidationChannelNaming`、`TestInvalidationMessageScopedCacheClear`、`TestServiceWithNilRedisIsSafe`。
- 集成/契约/E2E：`api/tests/integration/infra_redis_test.go`（`//go:build integration`，`// spec: UC-INFRA-001, UC-INFRA-002, UC-INFRA-003, UC-INFRA-004, UC-INFRA-005`），读取 `TEST_REDIS_URL`（缺失直接 `t.Fatalf`，不 skip），6 个顶层用例：`TestFlagInvalidationBroadcastAcrossInstances`、`TestRedisRateLimitSharedAcrossInstances`、`TestRedisRateLimitKeyPrefixAndTenantIsolation`、`TestRedisLoginRateLimitTenantScoped`、`TestRedisLimiterFallbackWhenRedisUnreachable`、`TestFlagServiceEvaluateWithUnavailableRedis`；每个用例使用唯一租户 ID/唯一 key 前缀，结束时 `SCAN`+`DEL` 仅删除自己创建的 key（禁止 FLUSHDB/FLUSHALL）。
- 手动验证：无（全部自动化覆盖）。
- 命令：
  - `& "E:\projects\niceshoply\niceshoply.com\niceshoply\.agents\verify-api.ps1" -Database niceshoply_w8 -Integration`
  - `& "E:\projects\niceshoply\niceshoply.com\niceshoply\.agents\verify-arch.ps1"`
  - `docker run --rm -v "E:\projects\niceshoply\niceshoply.com\niceshoply\niceshoply\api:/src" -w /src golang:1.26-bookworm sh -c "gofmt -l ."`（输出为空）

## 12. 指标与告警

- 业务指标：登录失败/限流 429 次数（既有指标/日志）；flag 更新次数（既有审计）。
- 技术指标：Redis 回退 warn 日志（30s 限频，带 `suppressed` 计数）；flag 失效发布/订阅失败 warn（30s 限频）。本期不新增 Prometheus 指标。
- 审计日志：flag 更新审计不变（`feature_flag.updated`）；登录限流无新增审计。
- 告警条件：`rate limiter redis unavailable` / `feature flag invalidation ... failed` 日志持续出现；429 比例异常升高。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| `deploy/compose.yaml` 与 `deploy/.env.example` 尚未接线 `REDIS_URL`/`REDIS_KEY_PREFIX`（本任务禁止修改 deploy；当前 `api` 默认 `redis://localhost:6379/0` 在未配置时不可达但已优雅降级；多实例部署需由 lead 统一接线并验证容器集成） | lead | 0.2.0 集成时 |
| 写路径广播延迟 50ms 基于“调用方事务在 `Update` 返回后很快提交”的假设；若未来出现长事务包裹 flag 更新，需改为事务提交后回调发布 | lead / 架构 | 视需要 |
| `flags.Service` 未实现 `Server.Close` 生命周期回收（订阅 goroutine 随进程退出；测试通过 `Close()` 清理）；如需优雅关闭可在组合根补充 | lead | 0.2.0 |
| Asynq（ADR-021 d）与 S3（ADR-021 c）不在本任务范围，由其它任务/worker 落地 | lead | 0.2.0 |
