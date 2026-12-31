# 功能规格：Sidecar Extension Supervisor v0.1（M2-01c）

- 需求 ID：`REQ-NICESHOPLY-053`
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：Verified
- 版本：v0.1
- 负责人/评审人：W12（实现）/ lead（评审与集成）
- 关联契约：Plugin Manifest `contracts/manifests/plugin.schema.json`、Sidecar RPC v1（`niceshoply-plugin-kit/sdk/sidecar-go` 线协议，本包只重写客户端、不 import）
- 关联 ADR/RFC/TASK：`docs/spec/extensions/extension-host.md`、阶段任务清单 M2-01c（波次 3）

## 1. 背景与目标

- 用户/业务问题：扩展以 `runtime.type = sidecar` 运行时，第三方代码必须以独立子进程在宿主进程之外运行。若没有统一的进程监管层，主进程会被扩展崩溃拖垮，也无法约束超时、并发、故障扩散与紧急下线（Kill Switch）。
- 本功能目标：在 `niceshoply/api/internal/extension/sidecar` 提供纯 Go 标准库实现的 Sidecar Supervisor v0.1：
  1. 以 argv 直接启动子进程（不经 shell），分配本机回环端口与每进程短期随机令牌并注入环境变量；
  2. 通过 Sidecar RPC v1 `Health` 完成启动等待与运行期健康检查；
  3. 提供 `InvokeHook` / `DeliverEvent` / `Health` 客户端语义：Hook 声明校验、超时与 `deadlineMs` 夹取、`onFailure` 策略、并发限额（满载立即拒绝）、熔断器；
  4. 崩溃隔离、指数退避自动重启（封顶 `MaxRestarts`，超过后 `failed`）；
  5. Kill Switch（`Disable`）立即拒绝所有调用并终止/回收进程；`Shutdown` 优雅关闭全部实例且幂等。
- 成功度量（可观察）：`go test ./internal/extension/sidecar` 全部通过（约 3s）；子进程崩溃不影响测试主进程；`Disable` 返回后进程已退出、端口可重新绑定；无 goroutine/进程/端口泄漏。
- 复用定位：本包自包含，不依赖 `extension/app`、`extension/http`；后续波次（安装/启用扩展、Hook 调用、事件投递、Kill Switch API）直接使用 `Supervisor`/`Instance`。

## 2. 非目标

明确不做（后续债务/增强，见报告）：

- OS 级 cgroup CPU/内存/IO 限额与 `resources.cpu`/`resources.memoryMb` 的实际强制执行（Manifest 字段已解析但本版本只记录，不施加内核限额）。
- `network` allowlist 强制（不拦截子进程出站连接）。
- 容器运行时/镜像管理（不拉取、不启动容器；子进程是宿主直接 `exec` 的 argv）。
- Windows Job Object 杀孙进程（Windows 仅杀直接子进程；Unix 用进程组 `Setpgid` + `-pid` SIGKILL）。
- 端口预留防止 TOCTOU（分配端口后立即关闭 listener，子进程需在 `StartupTimeout` 内绑定；失败按 `ErrStartFailed` 处理）。
- 指标采集（Prometheus 等）、持久化状态、多租户配额；本版本仅 `slog` 结构化日志与内存 registry。
- Outbox 重试/补偿（`DeliverEvent` 不重试）、Hook 幂等缓存。
- Manifest 解析与安装生命周期（由 `extension/domain`、`extension/app` 负责，本包只接收已归一化的 `Spec`）。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 平台运维/管理员（Kill Switch 入口后续波次） | `Supervisor.Start` 启动实例、`Disable` 下线、`Shutdown` 全局关闭 | 不能经 `Spec.Env` 覆盖 `SIDECAR_ADDR`/`PORT`/`SIDECAR_TOKEN` |
| 平台业务模块（Hook 调用方） | `Instance.InvokeHook`、`DeliverEvent`、`Health`、`State` | 不能绕过 `Spec.Hooks` 声明调用未声明 Hook；不能读取子进程令牌 |
| 扩展子进程（sidecar） | 监听注入的 `SIDECAR_ADDR`，以 Bearer 令牌鉴权并实现 RPC v1 | 不能访问宿主内存；令牌不写日志 |
| 主进程 | 监管子进程、重启、熔断、终止 | 不把第三方代码加载进主进程（禁止 `.so`/插件动态加载） |

权限点/scope：本版本不落库、不做鉴权；调用方（后续 HTTP/App 层）负责 `extensions:manage` 等权限判定。

## 4. 用户流程与交互

1. 前置条件：调用方持有 `Spec`（`InstallationID`、`Command`、`Env`、`Hooks` 等），`Options` 可注入短时间参数。
2. 主流程（启动）：
   1. `Supervisor.Start(ctx, spec)` → `normalizeSpec` 校验并补默认值（`Healthcheck=/healthz`、`TimeoutMs=3000`、`MaxConcurrency=4`、hook `OnFailure=use_default`）；
   2. 同 `InstallationID` 存在非 disabled/failed 实例 → `ErrInstanceExists`；disabled/failed 旧条目被替换（等待旧 `Done`）；
   3. `allocatePort` 取 `127.0.0.1:<port>`；`generateToken` 生成 32 字节随机 hex 令牌；
   4. `exec.Command(argv[0], argv[1:]...)` 直接启动（`WorkDir` 可指定；stdout/stderr 写入 4 KiB 有界环形缓冲）；环境变量 = 父进程环境 + `Spec.Env`（过滤保留键）+ 注入 `SIDECAR_ADDR`/`PORT`/`SIDECAR_TOKEN`；
   5. 每 50ms 轮询 RPC `Health`（单次探测超时 100..500ms），受 `StartupTimeout`、调用方 ctx 与实例生命周期 ctx 约束；成功 → `StateHealthy` 并启动监管循环；失败/超时/提前退出 → 杀进程 + 回收（`cmd.Wait`）→ 不注册 → `ErrStartFailed`。
3. 运行期流程：
   - 监管 goroutine 每 `HealthInterval` 调 RPC `Health`；连续 `HealthFailureThreshold` 次失败视为崩溃 → 清理 → `restarting` → 指数退避重启；`cmd.Wait` goroutine 感知意外退出同样走崩溃路径；
   - `InvokeHook` 按规则 R-010..R-016 执行；`DeliverEvent` 按 R-017；`Health` 直连 RPC `Health`。
4. 分支/异常流程：
   - 崩溃后重启次数（整实例生命周期累计）超过 `MaxRestarts` → `StateFailed`，后续调用 `ErrUnavailable`（不套 `onFailure`），实例保留在 registry 供查询，下一次 `Start` 可替换；
   - `Disable(ctx)`/`Supervisor.Disable(ctx,id)`/`Shutdown(ctx)`：原子置 `disabled` → 在途/排队/后续调用 `ErrDisabled` → best-effort `Shutdown` RPC（500ms）→ 终止进程并回收 → 等待监管 goroutine 退出；之后可 `Start` 新实例（新进程、新端口、新令牌）。
5. 空态/错误态：`Supervisor.Get` 未命中返回 `(nil,false)`；`Supervisor.Disable` 未命中 `ErrNotFound`；registry 无线程安全泄漏。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | 子进程只按 `Spec.Command` argv 直接 `exec`，绝不经 shell 解释；`Command[0]` 必填非空 | 安全约束 §3.5 |
| R-002 | 每个进程代次重新分配回环端口（`net.Listen("tcp","127.0.0.1:0")` 后关闭）并重新生成 256-bit 随机令牌（`crypto/rand`，hex） | 每实例短期令牌 |
| R-003 | 注入环境变量 `SIDECAR_ADDR=127.0.0.1:<port>`、`PORT=<port>`、`SIDECAR_TOKEN=<token>`；`Spec.Env` 中同名保留键被忽略（防劫持）；令牌只出现在子进程环境与 RPC 请求（Bearer 头 + `InvokeHook`/`DeliverEvent` 请求体 `token`），绝不写日志、不进 `Logs()` | 安全 |
| R-004 | `Spec.Healthcheck` 默认 `/healthz`，仅作 Manifest 诊断记录（须以 `/` 开头且无空白）；健康探测一律以 Sidecar RPC v1 `POST /sidecar.v1.SidecarExtension/Health` 为准 | 线协议 v1 |
| R-005 | `Spec.TimeoutMs` 缺省取 `Options.DefaultTimeout`（默认 3s），合法范围 0..60000；`MaxConcurrency` 缺省 4；`Hooks[].OnFailure` 仅允许 `use_default`（默认）与 `reject`（与 `plugin.schema.json` 枚举一致） | Manifest schema |
| R-006 | 启动等待：每 50ms 轮询 `Health`，单次探测超时夹取 100..500ms（`Options.HealthTimeout` 默认 500ms），整体受 `Options.StartupTimeout`（默认 5s）与调用方 ctx 约束；失败/超时/提前退出 → 终止+回收，返回 `ErrStartFailed` 且不注册实例 | M2-01c |
| R-007 | 启动失败清理后 `Get` 为 false、`List` 不含该实例；失败启动不得泄漏子进程（`cmd.Wait` 回收） | 崩溃隔离 |
| R-008 | 运行期健康检查：每 `HealthInterval`（默认 1s）探测；第 1 次失败 `healthy→unhealthy`（记日志），恢复则 `unhealthy→healthy` 并清零；连续失败达 `HealthFailureThreshold`（默认 3）判定崩溃并重启 | M2-01c |
| R-009 | 进程意外退出（`cmd.Wait` 返回）或健康失败阈值触发崩溃：清理旧进程（终止、等待回收、关闭空闲连接）→ `restarting` → 退避 `RestartBackoff * 2^(attempt-1)`（默认 200ms 起，封顶 `RestartBackoffMax` 默认 5s；退避可被 `Disable` 取消）→ 启动新进程（新端口/新令牌）→ 等待健康（`StartupTimeout`）；重启失败（启动失败/健康超时）也消耗一次重试次数 | M2-01c |
| R-010 | `MaxRestarts`（默认 3）是单个 `Instance` 整个生命周期的累计重试上限，成功后不重置；耗尽后 `StateFailed`、`proc=nil`、关闭 `Done`，后续 `InvokeHook`/`DeliverEvent`/`Health` 均返回 `ErrUnavailable`（不套 `onFailure`） | 失败语义 |
| R-011 | 熔断器：连续“可用性失败”（超时、传输错误、协议错误、RPC 5xx/`INTERNAL`/`UNAVAILABLE`/`RESOURCE_EXHAUSTED`/`DEADLINE_EXCEEDED`）达到 `CircuitFailureThreshold`（默认 5）→ 打开 `CircuitCooldown`（默认 5s），期间调用快速失败不发 RPC；冷却后进入半开，只放行 1 个探测调用（并发其它调用按打开处理）；探测成功 → 关闭并清零；探测可用性失败 → 重新打开；探测中途被取消/`ErrBusy`/`ErrDisabled` → 释放探测槽，回到可再探测。`PERMISSION_DENIED`/`INVALID_ARGUMENT` 等“进程可达但请求被拒”不计入可用性失败（半开探测遇到时视为可达 → 关闭）。熔断状态跨重启保留 | M2-01c |
| R-012 | 熔断打开/半开探测占用的拒绝语义按 Hook 的 `onFailure` 套用：`use_default` → `HookResult{Fallback:true, Duration}` 且 `err=nil`；`reject` → 包装 `ErrCircuitOpen` 的错误。`InvokeHook` 在熔断门处不发起任何 RPC | 调用方体验一致 |
| R-013 | `InvokeHook` 校验顺序：① 实例 `disabled` → `ErrDisabled`（Kill Switch，永不套 `onFailure`）② Hook 未在 `Spec.Hooks` 声明 → `ErrHookNotDeclared` ③ `input` 非空且非法 JSON → `ErrInvalidArgument` ④ 实例 `failed`/无进程/`starting`/`restarting` → `ErrUnavailable`（不套 `onFailure`）⑤ 熔断门（R-012）⑥ 并发信号量（R-014）⑦ 再次检查 `disabled`/进程 ⑧ 发 RPC | 调用语义 |
| R-014 | 并发限额：每实例容量 `Spec.MaxConcurrency` 的信号量，覆盖 `InvokeHook` 与 `DeliverEvent`；**满载立即拒绝**，不排队：`InvokeHook` 返回 `ErrBusy`（别名 `ErrConcurrencyLimit`，不套 `onFailure`），`DeliverEvent` 返回 `ErrBusy`；信号量随调用结束/取消释放 | 选择“立即拒绝”语义 |
| R-015 | Hook 超时：`policy.TimeoutMs` 未设（0）用 `Spec.TimeoutMs`；夹取到 1..2000ms（Sidecar RPC v1 `deadlineMs` 约束）；同一毫秒值既作为请求 `deadlineMs` 又作为本次调用 context 超时（同时受实例生命周期与调用方 ctx 约束）。超时错误为 `ErrTimeout`（`errors.Is` 同时匹配 `context.DeadlineExceeded`） | 线协议约束 |
| R-016 | `InvokeHook` 失败分类：调用方主动取消 → 返回 `ctx.Err()`（不计熔断、不套 `onFailure`）；超时 → `ErrTimeout`；传输/协议错误 → `ErrUnavailable`；RPC 错误保留 `*RPCError`（`Code`/`Message`/`Status`）并通过 `Is` 映射 `PERMISSION_DENIED→ErrPermissionDenied`、`DEADLINE_EXCEEDED→ErrTimeout`、`UNAVAILABLE`/`RESOURCE_EXHAUSTED→ErrUnavailable`。除调用方取消与 `ErrDisabled` 外，所有 RPC 失败按 `onFailure` 处理：`use_default` → `HookResult{Fallback:true, Output:nil, Duration}`、`err=nil`；`reject` → 包装分类错误的错误，`Fallback:false` | onFailure 映射 |
| R-017 | `DeliverEvent`：`disabled` → `ErrDisabled`；`deliveryId` 或 `event.id` 为空 → `ErrInvalidArgument`；`failed`/无进程 → `ErrUnavailable`；熔断打开 → 直接 `ErrCircuitOpen`（无 onFailure）；信号量满 → `ErrBusy`；超时用 `Spec.TimeoutMs`（不夹 2000，默认 3s）；`accepted=false` → `ErrEventRejected`；RPC 错误/超时原样分类返回并计入熔断；不重试（由外层 Outbox 负责） | 事件投递 |
| R-018 | `Health(ctx)`：`disabled` → `ErrDisabled`；无可用进程 → `ErrUnavailable`；调用 RPC `Health`（超时 `Options.HealthTimeout`，默认 500ms，受 ctx 约束）；不经过熔断器、不套 `onFailure`、不占并发信号量 | 诊断 |
| R-019 | Kill Switch `Disable`（实例/`Supervisor.Disable`）：加锁原子置 `disabled=true, state=disabled` 并取消实例生命周期 ctx（在途 RPC 中断，排队等待信号量的调用醒来后 `ErrDisabled`，独立调用直接 `ErrDisabled`）；best-effort 发送 `Shutdown` RPC（500ms 独立超时）；`Process.Kill()`（Unix 杀进程组）并等 `cmd.Wait` 回收；等待监管 goroutine 关闭 `Done`（受调用方 ctx 上限，超时再强杀并返回 `ctx.Err()`）；幂等；`Supervisor.Disable` 未知 ID → `ErrNotFound` | M2-01c |
| R-020 | `Supervisor.Shutdown(ctx)`：对全部已注册实例并行执行 `Disable` 语义，汇总错误（`errors.Join`）；幂等；不永久关闭 Supervisor，之后仍可 `Start`；禁用/失败条目保留在 `List()` 直到被新 `Start` 替换 | 关闭流程 |
| R-021 | 子进程 stdout/stderr 捕获到 4 KiB 有界环形缓冲（仅保留尾部，诊断用，不无限增长）；`slog` 记录 `sidecar_process_started`、`sidecar_started`、`sidecar_start_failed`、`sidecar_process_exit`、`sidecar_health_check_failed`、`sidecar_health_recovered`、`sidecar_restarting`、`sidecar_restart_failed`、`sidecar_restarted`、`sidecar_failed`、`sidecar_hook_fallback`、`sidecar_call_failed`、`sidecar_circuit_open`、`sidecar_circuit_closed`、`sidecar_disabled`；日志字段只含 `installation_id`/`pid`/`addr`/计数/错误文本，绝不含令牌、`Env`、Hook 输入或输出。`Logger` 为 nil 用 `slog.Default()` | 可观测性 |
| R-022 | 跨平台终止：Unix（`//go:build unix`）子进程 `Setpgid:true`，终止用 `syscall.Kill(-pid, SIGKILL)`（失败回退 `Process.Kill()`）连同孙进程一起终止；Windows 仅 `Process.Kill()` 直接子进程；其它平台 `Process.Kill()`。进程回收只由唯一的 `cmd.Wait` goroutine 完成 | 兼容性 |
| R-023 | 重复 `Start`：同 `InstallationID` 存在 enabled（starting/healthy/unhealthy/restarting）实例 → `ErrInstanceExists`；旧实例为 `disabled` 或 `failed` → 等待旧 `Done` 后以全新实例替换（新 PID、新端口、新令牌） | registry 语义 |
| R-024 | 所有 RPC 请求走 `http://127.0.0.1:<port>/sidecar.v1.SidecarExtension/<Method>`，POST JSON，`Authorization: Bearer <token>`，`Content-Type: application/json`；禁用代理（`Proxy:nil`）与重定向（返回 `http.ErrUseLastResponse`）；响应体上限 1 MiB；非 2xx 且解析出错误体 → `*RPCError{Code,Message,Status}` | Sidecar RPC v1 |

## 6. 状态机与生命周期

状态值：`starting` / `healthy` / `unhealthy` / `restarting` / `disabled` / `failed`。

| 当前状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| （无） | `Supervisor.Start` | `starting` | 校验 Spec、注册占位、启动子进程并开始健康等待 |
| `starting` | 首次 `Health` RPC 成功 | `healthy` | 启动监管 goroutine；`Done` 未关闭 |
| `starting` | `StartupTimeout` 超时 / 进程提前退出 / 启动失败 | （移除） | 杀进程+回收+关闭 `Done`，不注册，`Start` 返回 `ErrStartFailed` |
| `starting` | `Disable` | `disabled` | 取消生命周期 ctx，清理进程，关闭 `Done`，`Start` 返回 `ErrDisabled` |
| `healthy` | 背景健康检查第 1 次失败 | `unhealthy` | 记 `sidecar_health_check_failed`；调用仍可尝试 |
| `unhealthy` | 健康检查成功 | `healthy` | 清零连续失败，记 `sidecar_health_recovered` |
| `unhealthy` | 连续失败达到 `HealthFailureThreshold` | `restarting` | 清理进程（终止+回收+关闭连接） |
| `healthy` | `cmd.Wait` 返回（进程意外退出） | `restarting` | 清理进程，记 `sidecar_process_exit` |
| `restarting` | 退避后重启且健康成功 | `healthy` | 新 PID/端口/令牌，`restarts` 已在发起重启时 +1（累加） |
| `restarting` | 重启失败且 `restarts < MaxRestarts` | `restarting` | 再消耗一次重试额度并继续退避循环 |
| `restarting` | `restarts >= MaxRestarts` 或重启失败后额度耗尽 | `failed` | `proc=nil`，关闭 `Done`，记 `sidecar_failed`；后续调用 `ErrUnavailable` |
| `healthy`/`unhealthy`/`restarting`/`starting` | `Disable`（实例或 `Supervisor.Disable`） | `disabled` | 原子拒绝全部调用；best-effort `Shutdown` RPC；终止+回收；关闭 `Done`；`Disabled` 后不被 `run`/`watch` 覆盖 |
| `disabled` | （终态） | `disabled` | 调用返回 `ErrDisabled`；`Supervisor.Start` 可创建新实例替换 registry 条目（旧实例保持 `disabled`） |
| `failed` | （终态，直到新 `Start` 替换） | `failed` | 调用返回 `ErrUnavailable`；`Disable` 可将其置 `disabled` |

`Done()` 在每个实例的监管 goroutine 退出时（`failed` 或 `disabled`，或启动失败）关闭且只关闭一次。

## 7. 数据模型

- 新增/修改实体与字段：**无数据库表、无迁移**。本包只在内存中维护：
  - `Supervisor.instances map[installationID]*Instance`（互斥锁保护；不持久化，重启进程即清空）；
  - `Instance`：`opts`、`spec`（归一化副本）、`lifeCtx/cancelLife`、`state`、`disabled`、`proc *procSession`、`logBuf *boundedBuffer`、`restarts`、`sem chan struct{}`、`done chan struct{}`、熔断字段 `cbState/cbFailures/cbOpenUntil/cbProbe`；
  - `procSession`：`cmd`、`addr`、`port`、`token`、`client *rpcClient`、`logs`、`done chan struct{}`、`waitErr`、`killOnce`。
- 数据所有权/模块归属：`api/internal/extension/sidecar` 包私有内存结构；扩展业务数据走 Extension Data API（不在本包范围）。
- 迁移/兼容要求：无。线协议字段名与 Sidecar RPC v1 完全一致（`hook`/`invocationId`/`deadlineMs`/`token`/`input`、`output`/`explanation`、`status`/`version`、`event`/`deliveryId`、`accepted`、`code`/`message`；`EventEnvelope`：`id`/`type`/`source`/`time`/`subject`/`data_version`/`tenant_id`/`data`）。
- 审计/保留/隐私要求：令牌绝不落盘、不写日志；`Logs()` 仅保留尾部 4 KiB 子进程输出（可能含扩展自身输出，调用方不得回传给扩展或写入审计）。
- 扩展数据是否走 Extension Data API：不适用（本包不碰扩展数据存储）。
- Feature Flag：无。

## 8. 接口与事件

公开 Go API（`package sidecar`，`niceshoply/api/internal/extension/sidecar`）：

| 类型 | 名称/ID | 契约版本 | 说明 |
|---|---|---|---|
| API | `NewSupervisor(opts Options) *Supervisor` | v0.1 | `Options{Logger, DefaultTimeout(3s), HealthInterval(1s), HealthFailureThreshold(3), HealthTimeout(500ms), StartupTimeout(5s), MaxRestarts(3), RestartBackoff(200ms), RestartBackoffMax(5s), CircuitFailureThreshold(5), CircuitCooldown(5s)}`；`MaxRestarts<0` 表示不重启；`MaxRestarts==0` 用默认 3 |
| API | `(*Supervisor).Start(ctx, spec Spec) (*Instance, error)` | v0.1 | `Spec{InstallationID, TenantID, Command, Env, WorkDir, Healthcheck("/healthz"), TimeoutMs(3000), MaxConcurrency(4), Hooks map[string]HookPolicy}`；`HookPolicy{TimeoutMs, OnFailure("use_default"|"reject")}` |
| API | `(*Supervisor).Get(id) (*Instance, bool)` / `List() []*Instance` / `Disable(ctx, id) error` / `Shutdown(ctx) error` | v0.1 | `List` 按 installation ID 排序；包含 disabled/failed 条目 |
| API | `(*Instance).InvokeHook(ctx, hook string, input json.RawMessage) (HookResult, error)` | v0.1 | `HookResult{Output json.RawMessage, Explanation []Explanation, Fallback bool, Duration time.Duration}` |
| API | `(*Instance).DeliverEvent(ctx, deliveryID string, event EventEnvelope) error` | v0.1 | `EventEnvelope` 同线协议 |
| API | `(*Instance).Health(ctx) (HealthResponse, error)` | v0.1 | `HealthResponse{Status, Version}` |
| API | `(*Instance).State() State` / `Disable(ctx) error` / `InstallationID() string` / `PID() int` / `Addr() string` / `Done() <-chan struct{}` / `Logs() string` | v0.1 | 诊断与控制 |
| API | `State` 常量：`StateStarting/StateHealthy/StateUnhealthy/StateRestarting/StateDisabled/StateFailed` | v0.1 | 字符串值 `starting/healthy/unhealthy/restarting/disabled/failed` |
| RPC | `POST /sidecar.v1.SidecarExtension/Health` | Sidecar RPC v1 | 请求 `{}`；响应 `{status,version}` |
| RPC | `POST /sidecar.v1.SidecarExtension/InvokeHook` | Sidecar RPC v1 | 请求 `{hook,invocationId,deadlineMs(1..2000),token,input}`；响应 `{output,explanation:[{code,message}]}` |
| RPC | `POST /sidecar.v1.SidecarExtension/DeliverEvent` | Sidecar RPC v1 | 请求 `{event,deliveryId,token}`；响应 `{accepted}` |
| RPC | `POST /sidecar.v1.SidecarExtension/Shutdown` | Sidecar RPC v1 | 请求 `{}`；响应 `{accepted}`（Disable 时 best-effort 调用） |
| Event | （无自有事件；仅作为 RPC 客户端投递 `EventEnvelope`） | — | — |

错误码（Go 哨兵错误，`errors.Is` 判定）：

| 哨兵错误 | 触发场景 | 备注 |
|---|---|---|
| `ErrDisabled` | 实例已 `Disable`/`Shutdown` 后的任何 `InvokeHook`/`DeliverEvent`/`Health` | Kill Switch；不套 `onFailure` |
| `ErrCircuitOpen` | 熔断打开/半开探测占用中，`onFailure=reject` 的 Hook 或 `DeliverEvent` | `use_default` Hook 返回 `Fallback:true` |
| `ErrBusy`（=`ErrConcurrencyLimit`） | 并发信号量满载 | 立即拒绝，不排队，不套 `onFailure` |
| `ErrTimeout` | Hook 超时、`DeliverEvent` 超时、`DEADLINE_EXCEEDED` | `errors.Is(err, context.DeadlineExceeded)` 同时为真 |
| `ErrPermissionDenied` | RPC `PERMISSION_DENIED`（403） | 同时保留 `*RPCError` |
| `ErrUnavailable` | 实例 `failed`/无进程/`restarting`/`starting`；传输错误；协议错误（非法 JSON、响应超限）；`UNAVAILABLE`/`RESOURCE_EXHAUSTED` | — |
| `ErrEventRejected` | `DeliverEvent` 成功响应但 `accepted=false` | 不重试 |
| `ErrHookNotDeclared` | `InvokeHook` 的 hook 未在 `Spec.Hooks` 声明 | 不发起 RPC |
| `ErrInvalidArgument` | Hook `input` 非合法 JSON；`DeliverEvent` 缺 `deliveryId`/`event.id` | 不发起 RPC |
| `ErrInvalidSpec` | `Start` 的 Spec 非法（缺 InstallationID/Command、healthcheck 非绝对路径、非法 `onFailure`、负超时/并发、`TimeoutMs>60000`） | 不注册 |
| `ErrInstanceExists` | 同安装 ID 已有活跃实例时再次 `Start` | — |
| `ErrNotFound` | `Supervisor.Disable` 未知安装 ID | — |
| `ErrStartFailed` | 启动失败/`StartupTimeout` 超时/进程提前退出 | 已杀进程并回收；不注册 |
| `*RPCError` | sidecar 返回非 2xx 且带 `{code,message}`；或无法解析时的 `HTTP_<status>` | 字段 `Code`/`Message`/`Status`；`Is` 映射见 R-016 |

## 9. 边界与失败处理

- 幂等/并发：`Disable`/`Shutdown` 幂等；`Start` 同 ID 活跃冲突 `ErrInstanceExists`；`Instance` 的 `state/proc/disabled` 由 `i.mu` 保护，熔断由 `cbMu` 保护，registry 由 `Supervisor.mu` 保护；`cmd.Wait` 只由唯一 goroutine 调用。
- 超时/重试/补偿/对账：启动 `StartupTimeout`；背景健康探测 `HealthTimeout`；Hook 超时夹取 1..2000ms；事件投递 `Spec.TimeoutMs`；重启指数退避封顶 `RestartBackoffMax`；`Shutdown` RPC 500ms。`DeliverEvent` 不在本层重试。
- 降级（可选系统不可用时）：`onFailure=use_default` 将 Hook RPC 失败（含熔断打开）折算为 `Fallback:true` 默认逻辑；`reject` 显式失败并带分类错误；实例 `disabled`/`failed`/`ErrBusy` 不降级。
- 安全/越权/输入校验：argv 不经 shell；保留环境变量不可覆盖；令牌仅存在于环境与 RPC；禁止代理/重定向；响应大小上限 1 MiB；`Spec` 严格校验；`Logs()` 有界。
- 依赖系统故障：子进程崩溃/挂死 → 隔离、自动重启、超限 `failed`；子进程假死（Health 持续失败）视同崩溃；端口 TOCTOU 或子进程无法绑定 → `StartupTimeout` 失败并清理。
- 进程/goroutine 回收：`Disable`/`Shutdown` 返回时子进程已退出并被 `Wait` 回收（`processAlive(pid)==false`、`Instance.PID()==0`）、端口可再次绑定、监管 goroutine 已退出（`Done` 关闭）；超时兜底再次强杀进程组。

## 10. 验收标准

| 用例 ID | Given | When | Then | 测试文件/名称 | 状态 |
|---|---|---|---|---|---|
| UC-EXT-020 | 合法 `Spec`（含尝试覆盖保留环境变量的 `Env`、自定义 `WorkDir`、`HELPER_NOISY`） | `Supervisor.Start` 启动 helper 子进程，调用 `Health`/Hook/重复 `Start`/非法 `Spec`；另测不存在二进制、立即退出、永不健康 | 状态 `healthy`，PID>0，地址回环，默认值归一（`/healthz`、3000、4）；helper 校验 Bearer/body 令牌通过；echo Hook 成功且 `deadlineMs=2000`；重复 `Start` → `ErrInstanceExists`；非法 `Spec` → `ErrInvalidSpec` 且不注册；日志 ≤4KiB；启动失败 → `ErrStartFailed`、不注册、子进程已死亡并回收 | `niceshoply/api/internal/extension/sidecar/supervisor_test.go#TestStartHealthyAndHealthRPC`、`#TestStartFailureKillsProcessAndRemovesInstance` | passing |
| UC-EXT-021 | 声明 `checkout.fee(use_default)`、`payment.filter(reject)`、`shipping.rate(5000)`、`cart.validate(0)` 的实例，`Spec.TimeoutMs=120` | 正常 echo、超时 sleep(700ms)、`permission`、`error500`、`badjson`、未声明 Hook、非法输入；`DeliverEvent` accept/reject/error/sleep/空参数 | `onFailure=use_default` 超时→`Fallback:true, err=nil`；`reject` 超时→`ErrTimeout`（且 `errors.Is(context.DeadlineExceeded)`）；`PERMISSION_DENIED`→`ErrPermissionDenied` 且 `*RPCError.Code`；5xx→`*RPCError{INTERNAL,500}`；坏 JSON→`ErrUnavailable`；未声明→`ErrHookNotDeclared`；非法输入→`ErrInvalidArgument`；`deadlineMs` 夹取 150/2000/120；事件 accept→nil、reject→`ErrEventRejected`、error→`*RPCError`、超时→`ErrTimeout`、空参数→`ErrInvalidArgument` | `niceshoply/api/internal/extension/sidecar/supervisor_test.go#TestInvokeHookSuccessTimeoutAndOnFailure`、`#TestDeliverEventSemantics` | passing |
| UC-EXT-022 | 实例 `MaxConcurrency=1`，慢 Hook 占用唯一并发槽 | 并发发起第二个 Hook 调用 | 第二个立即返回 `ErrBusy`（=`ErrConcurrencyLimit`）且不套 `onFailure`；helper 观测最大在途并发 =1；第一个成功；释放后可再次调用 | `niceshoply/api/internal/extension/sidecar/supervisor_test.go#TestInvokeHookConcurrencyLimit` | passing |
| UC-EXT-023 | 实例 `MaxRestarts=1`（或 2）、后台健康检查开启、短退避 | helper 在 Hook 调用中 `os.Exit(1)` 崩溃两次；另一实例 Hook 后 Health 持续 503 | 主进程不受影响；首次崩溃后自动重启为新 PID、新令牌摘要、状态恢复 `healthy` 并可再次调用；超过 `MaxRestarts` → `StateFailed`、PID=0、端口释放、`InvokeHook`/`Health`/`DeliverEvent` 均 `ErrUnavailable`（不套 `onFailure`）、仍在 `Get/List`；连续健康失败经 `unhealthy` 触发重启 | `niceshoply/api/internal/extension/sidecar/resilience_test.go#TestCrashIsolationAutoRestartAndFailedState`、`#TestHealthFailuresTriggerRestart` | passing |
| UC-EXT-024 | 实例 `CircuitFailureThreshold=2`、`CircuitCooldown=300ms` | 交替失败/成功确认单次失败不开路；连续两次 5xx 开路；开路期间调 reject/use_default Hook；冷却后探测成功/探测失败重开/探测成功关闭 | 开路：reject→`ErrCircuitOpen` 快速失败、use_default→`Fallback:true,nil`，期间 helper 调用计数不变（无 RPC）；冷却后半开放行唯一探测，成功→关闭并清零（后续调用成功）；探测可用性失败→重新打开（立即再调用 `ErrCircuitOpen` 且无 RPC）；再次冷却探测成功→关闭 | `niceshoply/api/internal/extension/sidecar/resilience_test.go#TestCircuitBreakerOpenHalfOpenClose` | passing |
| UC-EXT-025 | 运行中的实例（及 Supervisor 下多实例） | `Instance.Disable`、再次 `Disable`、`Supervisor.Disable` 未知 ID、再次 `Start` 同 ID；`Supervisor.Shutdown` 关闭 A/B/C；重复 `Shutdown` | `Disable` 后状态 `disabled`、`Done` 关闭、PID=0、全部调用 `ErrDisabled`（不 fallback）；子进程死亡、端口可重绑、RPC 不可达；未知 ID→`ErrNotFound`；重新 `Start` 得到新实例（新 PID/新令牌），旧实例保持 `disabled`；`Shutdown` 全部 `disabled`、进程死、端口释放、`List` 保留条目、重复调用幂等 | `niceshoply/api/internal/extension/sidecar/lifecycle_test.go#TestKillSwitchDisableAndRestart`、`#TestSupervisorShutdownAllInstances` | passing |

## 11. 测试与证据

- 单元测试（全部 `type: unit`，`package sidecar`，纯标准库，无需数据库）：
  - `helper_test.go`：`TestHelperSidecarProcess` 自执行 helper 子进程（`GO_WANT_SIDECAR_HELPER=1` 时服务 RPC v1 四个路由；正常测试运行直接 return）。helper 通过输入 `behavior` 支持 echo/sleep/error500/permission/badjson/crash/sicken，通过环境变量支持 PID 文件、立即退出、永不健康、噪声日志；`Health.version` 携带 `helper|<sha256(token)前4字节hex>|<HELPER_TAG>|<invocations>` 供测试断言令牌轮换、Env 传递与“熔断期间无 RPC”。
  - `supervisor_test.go`（`// spec: UC-EXT-020, UC-EXT-021, UC-EXT-022`）：`TestStartHealthyAndHealthRPC`、`TestStartFailureKillsProcessAndRemovesInstance`、`TestInvokeHookSuccessTimeoutAndOnFailure`、`TestDeliverEventSemantics`、`TestInvokeHookConcurrencyLimit`、`TestSpecEnvReservedKeysCannotHijackToken`。
  - `resilience_test.go`（`// spec: UC-EXT-023, UC-EXT-024`）：`TestCrashIsolationAutoRestartAndFailedState`、`TestHealthFailuresTriggerRestart`、`TestCircuitBreakerOpenHalfOpenClose`。
  - `lifecycle_test.go`（`// spec: UC-EXT-025`）：`TestKillSwitchDisableAndRestart`、`TestSupervisorShutdownAllInstances`。
  - `testutil_test.go`：helper 命令/环境、`waitFor`、`parseHelperVersion`、`readPIDFile`、`bindable` 等辅助函数。
  - `alive_unix_test.go` / `alive_windows_test.go` / `alive_other_test.go`：`processAlive(pid)` 的平台实现（Unix `kill(pid,0)`；Windows `os.FindProcess`）。
- 集成/契约/E2E：本任务不含（由后续波次接入 `extension/app`、`extension/http` 与 DB 后补集成测试）。
- Parity fixture：不适用。
- 安全/性能/可访问性：令牌校验在 helper 侧用 `subtle.ConstantTimeCompare`；测试断言拒绝覆盖保留环境变量与错误令牌；包内无第三方依赖。
- 手动验证：无。
- 命令：
  - `& niceshoply\.agents\verify-api.ps1 -Database niceshoply_w12 -Integration`
  - `& niceshoply\.agents\verify-arch.ps1`
  - `docker run --rm -v "<WS>\niceshoply\api:/src" -w /src golang:1.26-bookworm sh -c "gofmt -l ."`（输出为空）
  - 本地辅助：`go test -count=5 ./internal/extension/sidecar/`、`go test -race -count=1 ./internal/extension/sidecar/`（容器内）。
- 无进程/端口泄漏断言：`Disable`/`Shutdown` 后断言 `processAlive(pid)==false`、`bindable(addr)==true`（端口可 `net.Listen` 重绑）、直接 HTTP 探测失败、`Done()` 关闭、`PID()==0`；`Start` 失败路径断言进程死亡、registry 为空。

## 12. 指标与告警

- 业务指标：暂无（本版本不暴露 Prometheus 指标；由后续波次或运维层扩展）。
- 技术指标（日志事件，`slog`）：`sidecar_process_started`、`sidecar_started`、`sidecar_start_failed`、`sidecar_process_exit`、`sidecar_health_check_failed`、`sidecar_health_recovered`、`sidecar_restarting`、`sidecar_restart_failed`、`sidecar_restarted`、`sidecar_failed`、`sidecar_hook_fallback`、`sidecar_call_failed`、`sidecar_circuit_open`、`sidecar_circuit_closed`、`sidecar_disabled`。字段：`component=extension.sidecar`、`installation_id`、`pid`、`addr`、`attempt`、`restarts`、`backoff_ms`、`failures`、`consecutive`、`threshold`、`cooldown_ms`、`duration_ms`、`reason`、`error`。不包含令牌、Env、Hook 输入/输出。
- 审计日志：本包不写审计；Kill Switch/启用由后续 HTTP/App 层记审计。
- 告警条件（建议）：`sidecar_failed`（实例不可用）、`sidecar_circuit_open` 频繁、`sidecar_restart_failed` 连续出现。

## 13. 未解决问题

| 问题 | 负责人 | 截止时间 |
|---|---|---|
| OS 级资源限额（cgroup v2 CPU/内存，对应 `resources.cpu`/`resources.memoryMb`）与 `network` allowlist 强制未实现，需后续增强或容器运行时 | lead / 后续波次 | 上线 sidecar 扩展前 |
| 是否需要在 `extension/app` 层把 Manifest 的 `runtime.healthcheck` 映射到 `Spec.Healthcheck` 并同步确认“HTTP healthcheck 路径仅诊断、RPC Health 为准”的产品口径 | lead | 集成波次 |
| 端口分配 TOCTOU（listener 关闭到子进程绑定之间窗口）是否需改为 supervisor 代理 socket 或传入 listener fd | lead | 视实测启动失败率 |
| `MaxRestarts` 语义确认为“整实例生命周期累计不重置”（不同于“每小时重置”），需产品/运维确认 | lead | 集成波次 |
| Windows 子进程树终止（Job Object） | 后续波次 | 支持 Windows 生产部署前 |
| 多实例共享端口池/并发上限的全局配额（当前按实例 `MaxConcurrency`，无全局并发上限） | lead | 后续 |
