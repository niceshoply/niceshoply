# 功能规格：WASM Extension Host v0.1（M2-01d）

- 需求 ID：`REQ-NICESHOPLY-053`（扩展宿主与插件生态）
- 所属系统/产品目录：`niceshoply` / `niceshoply/`
- 状态：Verified
- 版本：v0.1
- 负责人/评审人：W18（实现）/ lead（评审与集成）
- 关联契约：`niceshoply/docs/spec/extensions/extension-host.md`（Manifest `runtime.type=wasm` 约束）、`niceshoply-plugin-kit/templates/wasm-fee`（探针模板与 ABI 约定）
- 关联 ADR/RFC/TASK：阶段任务 `TASK-M2-01` 波次 4（M2-01d）、`04-插件与主题生态规划.md` WASM 安全要求

## 1. 背景与目标

- 用户/业务问题：第三方扩展以 `runtime.type=wasm` 运行时，需要在不信任 guest 代码的前提下，以最小权限同步执行 `checkout.fee` / `checkout.filter` / `shipping.rates` 三个 Hook。若直接交由通用 WASI 运行时执行，guest 可能访问文件系统、网络、环境变量、系统时钟与随机源，或通过死循环/内存膨胀拖垮宿主进程。
- 本功能目标：在 `niceshoply/api/internal/extension/wasmhost` 提供只依赖 Go 标准库与 `github.com/tetratelabs/wazero v1.12.0` 的 WASM 宿主接口 v0.1：
  1. `Host.Compile(ctx, wasm)`：校验二进制与 ABI 导出（`memory`/`alloc`/`dealloc`/`invoke` 及签名），仅允许 WASI 白名单导入，其余任何函数/表/内存/全局导入返回 `ErrImportDenied` 并列出被拒导入名；
  2. 宿主自行提供 `wasi_snapshot_preview1` 最小桩（6 个函数）：空环境变量/参数、丢弃 `fd_write`、`proc_exit` 不退出宿主进程；**不提供**文件系统 preopen、网络 socket、`clock_time_get`、`random_get`；
  3. `Host.InvokeHook(ctx, mod, hook, input, opts)`：请求信封 `{"hook":...,"input":...}` 经 `alloc` 写入 guest 内存，调用 `invoke(ptr,len)` 并按 `(ptr<<32)|len` 读取输出；每次调用**全新实例**，并发安全；
  4. 沙箱限制：墙钟超时（context deadline + `WithCloseOnContextDone(true)` 中断执行）、每调用内存页上限（`WithMemoryLimitPages(memoryMb*16)`）、输入 256 KiB / 输出 64 KiB / 模块 16 MiB 上限；
  5. 统一哨兵错误分类（`errors.Is`/`errors.As`）与 `slog` 违规事件记录；`Host.Close`/`Module.Close` 幂等并等待在途调用。
- 成功度量（可观察）：`go test ./internal/extension/wasmhost` 全绿（约 0.4s，`-race` 约 2s）；死循环 50ms 内被中断且耗时 <2s；guest 无法读取环境变量/参数/文件/时钟/随机；`proc_exit(7)` 不终止宿主进程；`wasm-fee` 探针输出确定且逐字节可复现。
- 复用定位：本包自包含，不 import `extension/app`、`extension/http` 等；后续波次（安装生命周期、Hook 调度、审计配额）直接调用 `Host.Compile` / `Host.InvokeHook`。

## 2. 非目标

明确不做（后续债务/增强，见报告）：

- **不进**扩展生命周期与 Hook 调度：不读 Manifest/不落库、不查扩展安装状态、不做 Hook 声明过滤与 `onFailure` 回落；这些由后续 `extension/app` 波次接入。
- **fuel 未强制**：wazero v1.12 没有公开的确定性指令计量（fuel/gas）API；本版本不伪造 fuel，改以「墙钟超时 + 内存页上限 + 输入/输出体积上限」作为沙箱限制，`limits.fuel` 字段仅由 Manifest 校验层记录（DEBT-WASM-01）。
- 不做 WASM 组件模型（component model）、WASI preview2、异步/流式 Hook、跨调用状态持久化（KV 存储）。
- 不做每次调用的 CPU 时间片计量/QoS、租户级配额与指标（Prometheus）。
- 不做多模块链接（guest 只能导入宿主桩，不能导入其它 guest 模块）。
- 不提供任何文件系统/网络能力：`path_open`/`fd_open`/`sock_*`/`clock_time_get`/`random_get` 导入即拒绝。

## 3. 角色与权限

| 角色 | 能做什么 | 不能做什么 |
|---|---|---|
| 扩展宿主调用方（后续 `extension/app` Hook 调度） | `NewHost`、`Compile`、`InvokeHook`、`Close` | 不能绕过 `Compile` 直接执行未校验模块；不能自定义 guest 环境/参数/文件系统 |
| WASM guest（第三方扩展代码） | 读取宿主通过 `alloc` 传入的请求信封，返回输出信封 JSON | 不能访问真实文件/终端/网络/环境/时钟/随机；不能修改宿主状态或跨调用保留内存/全局 |
| 平台运维（日志消费） | 消费 `wasmhost_*` 违规日志 | 日志不含业务输入/输出内容 |
| 管理员/租户 | （后续波次）启用/禁用 wasm 扩展 | 本包不落库、不做鉴权与配额 |

权限点/scope：本版本不落库、不做鉴权；`checkout:fee` / `checkout:filter` / `shipping:rates` 能力与 Hook 的对应关系由 `extension-host.md` 与后续调度层负责。

## 4. 用户流程与交互

1. 前置条件：调用方持有 `.wasm` 二进制（来自扩展包 `runtime.entry` 指向的文件）与 `HookOptions`（可省略，零值取默认）。
2. 编译流程 `Host.Compile(ctx, wasm)`：
   1. 校验 `len(wasm) ∈ (0, 16 MiB]`；
   2. 用校验 Runtime（解释器引擎，`WithCloseOnContextDone(true)`，`WithMemoryLimitPages(4096)` 即 256 MiB 上限）调用 `wazero.CompileModule`；解码错误命中内存上限文本 → `ErrMemoryLimit`，其它 → `ErrInvalidModule`；
   3. 解析 WASM 二进制 import section（自实现最小解析器，覆盖 func/table/memory/global/tag 五类导入），逐项检查白名单：仅 `wasi_snapshot_preview1.{args_get,args_sizes_get,environ_get,environ_sizes_get,fd_write,proc_exit}` 允许；任何其它导入 → `ErrImportDenied: <module.name, ...>` 并记录 `wasmhost_import_denied` 日志；
   4. 校验导出：`memory`（导出的线性内存）以及 `alloc(i32)->i32`、`dealloc(i32,i32)->()`、`invoke(i32,i32)->i64`；缺失 → `ErrInvalidModule: missing required exports: ...`；签名不符 → `ErrInvalidModule: export "x" has signature ..., want ...`；
   5. 记录 SHA-256、大小、最小初始内存页数，返回 `*Module` 并登记到 Host。
3. 调用流程 `Host.InvokeHook(ctx, mod, hook, input, opts)`：
   1. 校验 `hook ∈ {checkout.fee, checkout.filter, shipping.rates}`（否则 `ErrInvalidHook`）、模块归属与非关闭状态、`len(input) ≤ 256 KiB`（否则 `ErrInputTooLarge`）；
   2. 归一化 `opts`：`timeoutMs` 夹取 1..2000（默认 50），`memoryMb` 夹取 1..256（默认 16）；
   3. 构造信封 `{"hook":"<hook>","input":<raw JSON>}`（`input` 为空按 `null`；非法 JSON 原样嵌入，交由 guest 解析）；信封总字节数 = 输入 + 约 32 字节协议开销；
   4. 预检查模块声明的初始内存页数 ≤ `memoryMb*16`（否则直接 `ErrMemoryLimit`，不实例化）；
   5. 取得（或首次懒创建）该 `memoryMb` 对应的 Runtime 桶（解释器 + `WithCloseOnContextDone(true)` + `WithMemoryLimitPages(memoryMb*16)` + WASI 桩）；用 `callCtx = WithTimeout(ctx, timeoutMs)` 实例化**全新匿名 guest 实例**（`WithName("")`、`WithStartFunctions()` 不自动跑 `_start`）；
   6. `alloc(len(envelope))` → 校验指针非 0、不越界 → 写入信封；
   7. `invoke(ptr, len)` → 解析 `(outPtr<<32)|outLen`；`outLen > 64 KiB` → `ErrOutputTooLarge`；越界/空指针 → `ErrInvalidOutput`；拷贝输出字节；
   8. 尽力调用 `dealloc` 释放输入与输出缓冲（独立 50ms 超时，失败忽略；实例随后关闭）；
   9. 解析输出信封并返回 `*HookResult`（`ok:false` 时同时返回 `*GuestError`）。
4. 分支/异常流程：超时/取消/trap/内存超限/非法输出均终止当次实例、记录 `wasmhost_*` 日志并返回对应哨兵错误；Host/Runtime 不受影响，后续调用正常。
5. 关闭流程：`Module.Close(ctx)` 等待在途调用后关闭该模块的全部 Runtime 桶；`Host.Close(ctx)` 先置关闭标记再级联关闭已编译模块与校验 Runtime；两者均幂等。

## 5. 业务规则

| 规则 ID | 规则描述 | 来源/备注 |
|---|---|---|
| R-001 | `Host.Compile` 只接受导出 `memory` 与 `alloc(i32)->i32`、`dealloc(i32,i32)->()`、`invoke(i32,i32)->i64` 的模块；缺失或签名不符返回 `ErrInvalidModule` 且 `*Module` 为 nil | ABI v0.1 |
| R-002 | 导入白名单仅 `wasi_snapshot_preview1.{args_get,args_sizes_get,environ_get,environ_sizes_get,fd_write,proc_exit}`；其它任何函数/表/内存/全局/标签导入（含 `clock_time_get`、`random_get`、`path_open`、未知模块函数、导入内存）→ `ErrImportDenied`，错误信息以 `module.name` 列出全部被拒导入名 | 安全要求：无网络/文件/时钟/随机 |
| R-003 | WASI 桩语义：`environ_sizes_get`/`args_sizes_get` 向 guest 写入 `0,0` 并返回 0；`environ_get`/`args_get` 返回 0；`fd_write` 丢弃输出（最多统计 64 个 iovec 的总长度写回 `nwritten`，不触碰真实文件/终端，返回 0）；`proc_exit(code)` 调用 `CloseWithExitCode` 并以 `*sys.ExitError` 终止当次调用，绝不退出宿主进程，宿主归类为 `ErrTrap` 并记录 `proc_exit(<code>)` | 最小桩 |
| R-004 | 不提供任何文件系统 preopen、环境变量、参数、网络 socket、时钟或随机能力；host module 只包含 R-002 的 6 个函数 | 最小权限 |
| R-005 | 引擎使用 `wazero.NewRuntimeConfigInterpreter()` + `WithCloseOnContextDone(true)`：解释器不生成机器码、无平台编译器依赖，Windows/Linux 行为一致，启动/编译开销低，适合 50ms 级短时 Hook（牺牲绝对吞吐） | 跨平台取舍 |
| R-006 | 每次调用内存上限 `memoryMb ∈ [1,256]`（默认 16），以 `WithMemoryLimitPages(memoryMb*16)` 应用（WASM 页 64 KiB → 16 页/MiB）；按 `memoryMb` 为每个 Module 懒创建独立 Runtime 桶并缓存编译产物，调用间不共享实例 | 内存沙箱 |
| R-007 | 墙钟超时 `timeoutMs ∈ [1,2000]`（默认 50）：`context.WithTimeout` 派生调用 ctx，配合 `WithCloseOnContextDone(true)` 中断解释器执行；超时/取消归类 `ErrTimeout`（同时匹配 `context.DeadlineExceeded`；调用方主动取消时匹配 `context.Canceled`） | 超时沙箱 |
| R-008 | 输入上限 256 KiB（`ErrInputTooLarge`）；输出上限 64 KiB（读取前检查 `outLen`，超限 `ErrOutputTooLarge`）；模块二进制上限 16 MiB（`ErrInvalidModule`） | 体积沙箱 |
| R-009 | **fuel 未强制**：wazero v1.12 无公开确定性指令计量 API，本版本不伪造 fuel；以 R-006/R-007/R-008 组合限制替代，`limits.fuel` 仅在 Manifest 校验层记录（DEBT-WASM-01） | 诚实记录 |
| R-010 | 请求信封 `{"hook":"<hook>","input":<raw JSON>}`（与 `wasm-fee` 模板 `evaluate` 约定一致，读取 `/input/subtotalMinor`）；`input` 为空按 `null` 处理；非法 JSON 不预校验、原样嵌入，由 guest 解析后返回 `INVALID_ARGUMENT` | 信封 ABI |
| R-011 | Buffer ABI：`alloc(len)` 返回输入缓冲指针（0 表示分配失败 → `ErrMemoryLimit`；越界 → `ErrTrap`）；`invoke(ptr,len)` 返回 `(outPtr<<32)|outLen`；宿主读取输出后尽力调用 `dealloc` 释放输入/输出缓冲（独立 50ms 超时，失败忽略） | Buffer ABI |
| R-012 | 输出信封必须是 `{"ok":true,"output":<任意 JSON>,"explanation"?:[{"code","message"}]}` 或 `{"ok":false,"error":{"code","message"}}`；其它结构（非 JSON、缺 `ok`/`output`/`error`、`ok` 非布尔、`explanation` 项缺 `code`、`error.code` 为空、输出指针越界/空指针）→ `ErrInvalidOutput` | 输出校验 |
| R-013 | `ok:false` 时返回 `(*HookResult{OK:false, Error:*GuestError}, *GuestError)`；`errors.Is(err, ErrGuest)` 为真、`errors.As(err, &guestErr)` 可取出 `Code`/`Message`；不视为宿主故障 | 业务错误 |
| R-014 | `ok:true` 时 `HookResult{OK:true, Output: 原始 output JSON 字节, Explanation, Duration}`；`Output` 为对象且含合法 `fees` 数组时按 wasm-fee 约定填充 `Fees []Fee{Code,Label,AmountMinor}`（`ParseFees` 亦可单独调用） | 费用便捷解析 |
| R-015 | 每次 `InvokeHook` 实例化全新匿名 guest 实例（`WithName("")`、不执行 `_start`），全局变量与线性内存不跨调用残留；相同 hook+input+opts 输出确定（无时钟/随机导入）；调用结束即关闭实例 | 确定性/隔离 |
| R-016 | `Host`/`Module` 可被多个 goroutine 并发使用：同一 Module 的并发调用各自实例化独立实例，共享只读编译产物与 Runtime；`Module.mu` 读锁覆盖整个在途调用，`Close` 取写锁等待在途调用结束 | 并发安全 |
| R-017 | `Module.Close(ctx)` 与 `Host.Close(ctx)` 幂等（重复调用返回 nil）；Close 后 `InvokeHook`/`Compile` 返回 `ErrClosed`；`Host.Close` 级联关闭其已编译模块并关闭校验 Runtime；nil 接收者安全 | 生命周期 |
| R-018 | 错误分类（全部 `errors.Is`）：`ErrInvalidModule`（非法/缺导出/签名不符/超模块大小）、`ErrImportDenied`、`ErrInvalidHook`、`ErrTimeout`、`ErrMemoryLimit`（声明内存超上限、`alloc` 空指针、guest 耗尽内存上限后 trap、解码/运行期内存超限文本）、`ErrTrap`（unreachable/越界/trap/`proc_exit`）、`ErrOutputTooLarge`、`ErrInvalidOutput`、`ErrGuest`、`ErrInputTooLarge`、`ErrClosed`。`InvokeHook` 顶层 `recover` 将任何未预期 panic 转为 `ErrTrap`，不使宿主 panic | 错误模型 |
| R-019 | 违规事件以 `slog` 记录：`wasmhost_import_denied`、`wasmhost_timeout`、`wasmhost_memory_limit`、`wasmhost_trap`、`wasmhost_output_too_large`、`wasmhost_invalid_output`、`wasmhost_guest_error`（Info）、`wasmhost_host_panic`；字段仅含 `hook`/`module_sha256`/`timeout_ms`/`memory_mb`/`reason`/`code`，不记录业务输入/输出；`Options.Logger=nil` 用 `slog.Default()` | 可观测性 |
| R-020 | 内存超限归类适配 wazero v1.12 实际行为：`CompileModule` 对声明 min 页超过 `WithMemoryLimitPages` 的模块返回 `min N pages (...) over limit of M pages (...)` 文本 → `ErrMemoryLimit`；运行时 `memory.grow` 按 WASM 规范返回 `-1` 而非 trap，因此「耗尽页数上限后以 `unreachable` 终止」的探针通过「trap 为 unreachable 且 guest 线性内存页数 ≥ 本调用上限」识别为 `ErrMemoryLimit` | wazero v1.12 适配 |

## 6. 状态机与生命周期

| 状态 | 事件/动作 | 下一状态 | 条件/副作用 |
|---|---|---|---|
| （无） | `Host.Compile` 成功 | 已编译（Module open） | 记录元数据并登记到 Host；校验用 CompiledModule 立即关闭 |
| 已编译 | `InvokeHook(memoryMb)` 首次使用某内存上限 | 已编译（Runtime 桶已创建） | 懒创建 `WithMemoryLimitPages(memoryMb*16)` Runtime + WASI 桩 + CompileModule；缓存于 Module |
| 已编译 | `InvokeHook` | 已编译 | 实例化匿名 guest 实例；调用结束（成功或失败）即 `Close` 实例 |
| 已编译 | `Module.Close` | 已关闭 | 等待在途调用；关闭全部 Runtime 桶；幂等 |
| 已关闭 | `InvokeHook` / 再次 `Close` | 已关闭 | 分别返回 `ErrClosed` / nil |
| Host 打开 | `Host.Close` | Host 已关闭 | 拒绝新 Compile/InvokeHook（`ErrClosed`）；等待在途调用；关闭已编译模块与校验 Runtime；幂等 |

## 7. 数据模型

无数据库表、无迁移。内存结构：

- `Host{logger, runtime(校验 Runtime), mu, closed, modules map[*Module]struct{}}`；
- `Module{host, wasm []byte, sha256, size, minPages, mu(RWMutex), bucketMu, closed, buckets map[int]*memBucket}`；
- `memBucket{memoryMb, limitPages, runtime wazero.Runtime, compiled wazero.CompiledModule}`；
- `HookOptions{TimeoutMs, MemoryMb}`；`HookResult{OK, Output json.RawMessage, Explanation []Explanation, Error *GuestError, Fees []Fee, Duration}`；`Explanation{Code, Message}`；`Fee{Code, Label, AmountMinor}`；`GuestError{Code, Message}`。

## 8. 限制矩阵

| 项 | 上限/默认 | 实现手段 | 违反时错误 |
|---|---|---|---|
| 墙钟超时 | 1..2000ms，默认 50ms | `context.WithTimeout` + `WithCloseOnContextDone(true)` | `ErrTimeout`（+`context.DeadlineExceeded`） |
| 单次内存 | 1..256 MiB，默认 16 MiB（每 MiB 16 页） | `WithMemoryLimitPages(memoryMb*16)`；预检查模块初始页数 | `ErrMemoryLimit` |
| 输入体积 | 256 KiB | 调用前检查 `len(input)` | `ErrInputTooLarge` |
| 输出体积 | 64 KiB | 读取 guest 内存前检查 `outLen` | `ErrOutputTooLarge` |
| 模块体积 | 16 MiB | `Compile` 前检查 | `ErrInvalidModule` |
| 指令计量（fuel） | **未强制** | wazero v1.12 无公开 fuel API；以超时+内存+体积替代 | —（DEBT-WASM-01） |
| 文件系统 | 无 | 不提供 preopen；`fd_open`/`path_open` 等导入即拒 | `ErrImportDenied` |
| 网络 | 无 | 不提供 socket 导入/能力；`sock_*` 导入即拒 | `ErrImportDenied` |
| 环境变量/参数 | 空 | `environ_sizes_get`/`args_sizes_get` 写 `0,0`；`environ_get`/`args_get` 返回 0 | guest 观察到 0 项 |
| 系统时钟/随机 | 无 | 不提供 `clock_time_get`/`random_get`（导入即拒） | `ErrImportDenied` |
| 进程退出 | 禁止 | `proc_exit` 桩仅关闭当前实例并 panic `*sys.ExitError` | `ErrTrap`（记录退出码） |
| 跨调用状态 | 无 | 每次调用全新实例 | 确定性 |

## 9. 错误分类

| 哨兵错误 | 触发条件 | 备注 |
|---|---|---|
| `ErrInvalidModule` | 空/非法/截断/超大（>16 MiB）二进制；缺 `memory`/`alloc`/`dealloc`/`invoke` 导出；函数签名不符；nil/跨 Host 模块 | `Compile` 与参数检查 |
| `ErrImportDenied` | 导入白名单之外任何函数/表/内存/全局/标签，错误列出 `module.name` 列表 | `Compile` |
| `ErrInvalidHook` | hook 不在 `checkout.fee`/`checkout.filter`/`shipping.rates` | 调用前 |
| `ErrTimeout` | 调用 ctx deadline 到期或 `CloseOnContextDone` 中断（含调用方取消） | `errors.Is(err, context.DeadlineExceeded)` 对超时成立；取消匹配 `context.Canceled` |
| `ErrMemoryLimit` | 模块初始内存页数 > `memoryMb*16`；`CompileModule` 内存超限文本；`alloc` 返回 0；内存耗尽后 `unreachable`；运行期内存超限文本 | 见 R-020 |
| `ErrTrap` | `unreachable`、越界访问、`proc_exit(<code>)`、未预期 token/trap、顶层 recover 的 panic | 消息含 `proc_exit(N)` 或 trap 文本 |
| `ErrOutputTooLarge` | `outLen > 64 KiB` | 读取前拒绝 |
| `ErrInvalidOutput` | 输出非 JSON/非对象；缺 `ok`/`output`/`error`；`ok` 非布尔；`explanation`/`error` 结构非法；输出指针为空或越界；空输出 | 含 `ParseFees` 结构错误 |
| `ErrGuest` | guest 返回 `{"ok":false,"error":{"code","message"}}` | 具体类型 `*GuestError`，`HookResult.OK=false` |
| `ErrInputTooLarge` | `len(input) > 256 KiB` | 调用前 |
| `ErrClosed` | Host/Module 已 Close 后调用 `Compile`/`InvokeHook` | 生命周期 |

## 10. 与 `wasm-fee` 模板探针的对应

- 夹具 `niceshoply/api/internal/extension/wasmhost/testdata/wasm-fee.wasm` 由 `niceshoply-plugin-kit/templates/wasm-fee/src/lib.rs`（经最小编译修复：`invoke` 返回值 `as i64`）用宿主机 `cargo build --release --target wasm32-wasip1` 构建，136,859 字节，SHA-256 `53af5b7992b3dfac5951d4723ed1f0b533f9e9b6055a82edc23f96e98b22ec06`。
- 导入仅 4 个 WASI 白名单函数（`environ_get`、`environ_sizes_get`、`fd_write`、`proc_exit`），导出 `memory`/`alloc`/`dealloc`/`invoke`。
- 探针对应（`probe_test.go`）：`checkout.fee` + `subtotalMinor=10000` → `fees[0].amountMinor=0`；`subtotalMinor=9999` → `500`；`explanation=[{code:"DETERMINISTIC_FEE",...}]`；两次调用 `Output` 逐字节一致；`checkout.filter` → `*GuestError{Code:"INVALID_ARGUMENT"}`（`ErrGuest`）；非法 JSON 输入 → guest `INVALID_ARGUMENT`。
- 夹具来源/构建/哈希详见 `testdata/README.md`。

## 11. 测试覆盖与 UC

| UC | 主题 | 测试（`wasmhost/*_test.go`） |
|---|---|---|
| UC-EXT-040 | 调用语义、wasm-fee 探针、确定性、guest 错误与参数校验 | `TestWasmFeeProbe`、`TestInvokeHookArgumentValidation`、`TestHookOptionsClamping` |
| UC-EXT-041 | 模块校验、导入白名单、无环境变量/参数 | `TestCompileAcceptsValidModules`、`TestCompileRejectsInvalidModules`、`TestCompileRejectsDeniedImports`、`TestEnvProbeNoEnvironmentOrArgs` |
| UC-EXT-042 | 沙箱限制：超时/内存/输出/trap/proc_exit/非法输出 | `TestSandboxTimeoutAndRecovery`、`TestSandboxMemoryLimit`、`TestSandboxOutputTooLarge`、`TestSandboxTrapAndProcExit`、`TestInvalidOutputHandling` |
| UC-EXT-043 | 全新实例、并发安全、Close 幂等与等待在途调用 | `TestFreshInstancePerCall`、`TestConcurrentInvokeHook`、`TestCloseIdempotentAndAfterClose`、`TestCloseWaitsForInFlightInvoke` |

测试夹具（`testdata/`，总计约 262 KiB）：`wasm-fee.wasm`、`loop.wasm`、`trap.wasm`、`proc-exit.wasm`、`big-output.wasm`、`mem-bomb.wasm`、`mem-large.wasm`、`env-probe.wasm`、`counter.wasm`、`bad-output.wasm`、`missing-output.wasm`、`bad-pointer.wasm`、`alloc-fail.wasm`、`import-clock.wasm`、`import-path-open.wasm`、`import-env-missing.wasm`、`import-memory.wasm`、`missing-export.wasm`、`bad-signature.wasm`；另有无 memory 导出与 4097 页内存模块由测试内手工 WASM 字节构造（`wasmbytes_test.go`）。

## 12. 未完成项与 DEBT 建议

- **DEBT-WASM-01（fuel 未强制）**：wazero v1.12 无公开确定性指令计量 API。建议后续评估：升级 wazero 若提供 fuel/instruction budget 公开 API 后，在每调用桶上启用并在 `Compile` 校验 Manifest `limits.fuel`；或引入基于解释器的指令计数补丁（评估维护成本）；在此之前以超时+内存+体积限制兜底。
- **DEBT-WASM-02（未接入扩展生命周期与 Hook 调度）**：`Host` 尚未被 `extension/app` 调用；后续波次需实现：按 Manifest `runtime.type=wasm` 从安装目录加载 `entry` 指向的 `.wasm`、把 `limits.memoryMb`/`timeoutMs`/`fuel` 映射到 `HookOptions`、按能力检查 hook 类型、调用审计/失败回落、Kill Switch 卸载时 `Close`。
- **DEBT-WASM-03（内存耗尽归类启发式）**：wazero v1.12 的 `memory.grow` 返回 -1 而非 trap；当前以「unreachable 且内存页数触顶」识别 `ErrMemoryLimit`。建议后续扩展 `Host` 函数或跟踪 `memory.size` 变化记录更精确原因，或在 wazero 提供 memory grow trap 配置后改为文本匹配。
- **DEBT-WASM-04（解释器性能）**：解释器引擎适合 v0.1 的 50ms 短 Hook；高吞吐场景可评估 `wazero.NewRuntimeConfigCompiler()`（需评估跨平台支持矩阵与编译耗时），本版本优先确定性/跨平台一致性。
- **DEBT-WASM-05（每 `memoryMb` 桶缓存）**：Module 按不同 `memoryMb` 缓存独立 Runtime（1..256 最多 256 个桶）；若调用方频繁变化 `memoryMb` 需考虑桶数量上限/淘汰策略。
- **DEBT-WASM-06（`fd_write` 桩上限）**：`fd_write` 最多统计 64 个 iovec（超出按写 0 字节成功返回），只用于避免恶意 guest 拖慢宿主；正常 `std` 写入 iovec 数量远小于该值。

## 13. 验证

- `powershell -NoProfile -ExecutionPolicy Bypass -File .agents/verify-api.ps1 -Database niceshoply_w18`（BUILD_OK / VET_OK / UNIT_OK）
- `gofmt -l niceshoply/api` 为空；`verify-arch.ps1` 通过
- `powershell -NoProfile -ExecutionPolicy Bypass -File .agents/verify-go.ps1 -Repo niceshoply-plugin-kit`（模板编译修复后仍通过）
- 可选：`docker ... go test -race -count=1 ./internal/extension/wasmhost/`
