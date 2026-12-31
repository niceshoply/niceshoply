package wasmhost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// Options 配置 Host。
type Options struct {
	// Logger 用于记录沙箱违规事件（导入被拒、超时、内存超限、trap、输出超限/非法等）；nil 时使用 slog.Default()。
	// 日志只记录模块摘要、hook、限制参数与错误原因，不记录 guest 输入/输出的业务数据。
	Logger *slog.Logger
}

// Host 是 WASM 宿主接口 v0.1 的入口：负责模块编译校验（Compile）、同步 Hook 调用（InvokeHook）与资源释放（Close）。
// Host 可被多个 goroutine 并发使用；Close 幂等，且会等待在途调用结束后再释放全部 wazero Runtime。
type Host struct {
	logger  *slog.Logger
	runtime wazero.Runtime // 仅用于 Compile 阶段的模块校验（内存上限取 MaxMemoryMb）

	// mu 串行化 Compile/Close，保护 closed 与 modules；isClosed 走 RLock。
	mu      sync.RWMutex
	closed  bool
	modules map[*Module]struct{}
}

// NewHost 创建宿主。校验运行时使用解释器引擎（wazero.NewRuntimeConfigInterpreter）：
// 解释器不生成机器码、无平台编译器依赖，Windows/Linux 行为一致，且即时启动开销低、适合短时同步 Hook；
// 代价是执行速度慢于编译引擎，对 50ms 级别的费用/过滤 Hook 可接受（见 docs/spec/extensions/wasm-host.md 取舍说明）。
func NewHost(opts Options) *Host {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	cfg := wazero.NewRuntimeConfigInterpreter().
		WithCloseOnContextDone(true).
		WithMemoryLimitPages(uint32(MaxMemoryMb * PagesPerMiB))
	return &Host{
		logger:  logger,
		runtime: wazero.NewRuntimeWithConfig(context.Background(), cfg),
		modules: make(map[*Module]struct{}),
	}
}

// isClosed 报告 Host 是否已 Close。
func (h *Host) isClosed() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.closed
}

// unregister 从 Host 的模块集合中移除已 Close 的模块。
func (h *Host) unregister(m *Module) {
	h.mu.Lock()
	delete(h.modules, m)
	h.mu.Unlock()
}

// Compile 校验 .wasm 二进制并返回可复用的 *Module：
//   - 编译失败（非法/截断二进制）→ ErrInvalidModule；
//   - 声明的初始内存超过宿主最大允许值（256 MiB）→ ErrMemoryLimit；
//   - 导入白名单外任何函数/表/内存/全局（含 WASI clock_time_get、random_get、path_open 等）→ ErrImportDenied；
//   - 缺少导出 memory/alloc/dealloc/invoke 或函数签名不符 → ErrInvalidModule。
//
// 仅 WASI 白名单函数（wasi_snapshot_preview1.{args_get,args_sizes_get,environ_get,environ_sizes_get,fd_write,proc_exit}）
// 允许被导入，由宿主提供最小桩实现（见 wasi.go）。
func (h *Host) Compile(ctx context.Context, wasm []byte) (*Module, error) {
	if h == nil {
		return nil, fmt.Errorf("%w: nil host", ErrInvalidModule)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrClosed
	}
	if len(wasm) == 0 {
		return nil, fmt.Errorf("%w: empty wasm binary", ErrInvalidModule)
	}
	if len(wasm) > MaxModuleBytes {
		return nil, fmt.Errorf("%w: module is %d bytes (limit %d)", ErrInvalidModule, len(wasm), MaxModuleBytes)
	}

	compiled, err := h.runtime.CompileModule(ctx, wasm)
	if err != nil {
		return nil, classifyCompileError(err)
	}
	defer func() { _ = compiled.Close(context.Background()) }()

	sum := sha256.Sum256(wasm)
	imports, err := parseWasmImports(wasm)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidModule, err)
	}
	var denied []string
	for _, imp := range imports {
		if imp.Kind == wasmImportFunc && imp.Module == wasiModuleName && allowedWASIImports[imp.Name] {
			continue
		}
		denied = append(denied, imp.Module+"."+imp.Name)
	}
	if len(denied) > 0 {
		h.logger.Warn("wasmhost_import_denied",
			"imports", strings.Join(denied, ","),
			"module_sha256", hex.EncodeToString(sum[:]),
		)
		return nil, fmt.Errorf("%w: %s", ErrImportDenied, strings.Join(denied, ", "))
	}

	minPages, err := validateABI(compiled)
	if err != nil {
		return nil, err
	}

	m := &Module{
		host:     h,
		wasm:     append([]byte(nil), wasm...),
		sha256:   sum,
		size:     len(wasm),
		minPages: minPages,
		buckets:  make(map[int]*memBucket),
	}
	h.modules[m] = struct{}{}
	return m, nil
}

// validateABI 校验必需导出：memory（导出的线性内存）以及 alloc/dealloc/invoke 及其签名。
func validateABI(compiled wazero.CompiledModule) (uint32, error) {
	var missing []string
	memDef, hasMemory := compiled.ExportedMemories()["memory"]
	if !hasMemory {
		missing = append(missing, "memory")
	}
	funcs := compiled.ExportedFunctions()
	required := []string{"alloc", "dealloc", "invoke"}
	for _, name := range required {
		if _, ok := funcs[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return 0, fmt.Errorf("%w: missing required exports: %s", ErrInvalidModule, strings.Join(missing, ", "))
	}

	type signature struct {
		params  []api.ValueType
		results []api.ValueType
	}
	expected := map[string]signature{
		"alloc":   {params: []api.ValueType{api.ValueTypeI32}, results: []api.ValueType{api.ValueTypeI32}},
		"dealloc": {params: []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}},
		"invoke":  {params: []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, results: []api.ValueType{api.ValueTypeI64}},
	}
	for _, name := range required {
		fn := funcs[name]
		want := expected[name]
		if !sameValueTypes(fn.ParamTypes(), want.params) || !sameValueTypes(fn.ResultTypes(), want.results) {
			return 0, fmt.Errorf("%w: export %q has signature %s, want %s", ErrInvalidModule, name,
				formatSignature(fn.ParamTypes(), fn.ResultTypes()), formatSignature(want.params, want.results))
		}
	}
	return memDef.Min(), nil
}

func sameValueTypes(got, want []api.ValueType) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func formatSignature(params, results []api.ValueType) string {
	format := func(types []api.ValueType) string {
		names := make([]string, len(types))
		for i, t := range types {
			names[i] = valueTypeName(t)
		}
		return strings.Join(names, ", ")
	}
	return "(" + format(params) + ") -> (" + format(results) + ")"
}

func valueTypeName(t api.ValueType) string {
	switch t {
	case api.ValueTypeI32:
		return "i32"
	case api.ValueTypeI64:
		return "i64"
	case api.ValueTypeF32:
		return "f32"
	case api.ValueTypeF64:
		return "f64"
	default:
		return fmt.Sprintf("0x%02x", t)
	}
}

// memoryPages 返回 guest 线性内存当前页数（api.Memory 只暴露字节大小 Size()）。
func memoryPages(mem api.Memory) uint32 {
	if mem == nil {
		return 0
	}
	return mem.Size() / wasmPageBytes
}

// InvokeHook 在全新的 guest 实例中执行一次同步 Hook 调用。
//
// 约定：
//   - hook 必须是 checkout.fee / checkout.filter / shipping.rates 之一，否则 ErrInvalidHook；
//   - opts.TimeoutMs 夹取 1..2000（默认 50），opts.MemoryMb 夹取 1..256（默认 16）；
//   - input 为原始 JSON（≤ 256 KiB，否则 ErrInputTooLarge），宿主封装为 {"hook":hook,"input":input} 传给 guest；
//   - 输出信封必须是 {"ok":true,"output":...,"explanation"?:[...]} 或 {"ok":false,"error":{"code","message"}}：
//     ok:false 时返回 (*HookResult{OK:false,Error:ge}, ge)，errors.Is(err, ErrGuest) 为真；
//   - 其它错误按哨兵分类：ErrTimeout / ErrMemoryLimit / ErrTrap / ErrOutputTooLarge / ErrInvalidOutput / ErrClosed；
//   - 每次调用都实例化全新 guest 实例（全局变量与线性内存不跨调用残留），因此同一输入输出确定；
//   - 并发安全：不同调用持有独立实例；Host/Module.Close 会等待在途调用结束后释放 Runtime。
func (h *Host) InvokeHook(ctx context.Context, mod *Module, hook string, input json.RawMessage, opts HookOptions) (res *HookResult, err error) {
	start := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			res = nil
			err = fmt.Errorf("%w: host panic recovered: %v", ErrTrap, recovered)
			if h != nil {
				h.logger.Error("wasmhost_host_panic", "hook", hook, "panic", fmt.Sprint(recovered))
			}
		}
	}()
	if !allowedHooks[hook] {
		return nil, fmt.Errorf("%w: %q (allowed: %s)", ErrInvalidHook, hook, strings.Join(allowedHookNames, ", "))
	}
	if h == nil {
		return nil, fmt.Errorf("%w: nil host", ErrInvalidModule)
	}
	if mod == nil {
		return nil, fmt.Errorf("%w: nil module", ErrInvalidModule)
	}
	if h.isClosed() {
		return nil, ErrClosed
	}
	if mod.host != h {
		return nil, fmt.Errorf("%w: module does not belong to this host", ErrInvalidModule)
	}
	timeoutMs, memoryMb := resolveHookOptions(opts)
	if len(input) > MaxInputBytes {
		return nil, fmt.Errorf("%w: input is %d bytes (limit %d)", ErrInputTooLarge, len(input), MaxInputBytes)
	}
	rawInput := bytes.TrimSpace(input)
	if len(rawInput) == 0 {
		rawInput = []byte("null")
	}
	envelope, err := buildEnvelope(hook, rawInput)
	if err != nil {
		return nil, fmt.Errorf("%w: build envelope: %v", ErrInvalidHook, err)
	}

	// 持有模块读锁直到调用结束，确保 Module.Close 等待在途调用。
	mod.mu.RLock()
	defer mod.mu.RUnlock()
	if mod.closed {
		return nil, ErrClosed
	}

	limitPages := uint32(memoryMb * PagesPerMiB)
	if mod.minPages > limitPages {
		h.logViolation("wasmhost_memory_limit", mod, hook, timeoutMs, memoryMb,
			fmt.Sprintf("module requires %d pages (%s), limit is %d pages (%s)",
				mod.minPages, pagesToMiB(mod.minPages), limitPages, pagesToMiB(limitPages)))
		return nil, fmt.Errorf("%w: module requires at least %d pages (%s), memoryMb=%d allows %d pages (%s)",
			ErrMemoryLimit, mod.minPages, pagesToMiB(mod.minPages), memoryMb, limitPages, pagesToMiB(limitPages))
	}
	bucket, err := mod.bucket(memoryMb)
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	inst, err := bucket.runtime.InstantiateModule(callCtx, bucket.compiled, wazero.NewModuleConfig().WithName("").WithStartFunctions())
	if err != nil {
		return nil, h.callError(callCtx, ctx, mod, hook, timeoutMs, memoryMb, err, 0)
	}
	defer func() { _ = inst.Close(context.Background()) }()

	mem := inst.ExportedMemory("memory")
	allocFn := inst.ExportedFunction("alloc")
	deallocFn := inst.ExportedFunction("dealloc")
	invokeFn := inst.ExportedFunction("invoke")
	if mem == nil || allocFn == nil || deallocFn == nil || invokeFn == nil {
		return nil, fmt.Errorf("%w: instantiated module is missing required ABI exports", ErrInvalidModule)
	}

	// 1) guest.alloc(len(envelope)) → 输入缓冲指针
	results, err := allocFn.Call(callCtx, uint64(len(envelope)))
	if err != nil {
		return nil, h.callError(callCtx, ctx, mod, hook, timeoutMs, memoryMb, err, memoryPages(mem))
	}
	if len(results) != 1 {
		return nil, fmt.Errorf("%w: alloc returned %d values, want 1", ErrTrap, len(results))
	}
	inPtr := uint32(results[0])
	if inPtr == 0 {
		h.logViolation("wasmhost_memory_limit", mod, hook, timeoutMs, memoryMb,
			fmt.Sprintf("guest alloc(%d) returned null pointer", len(envelope)))
		return nil, fmt.Errorf("%w: guest alloc(%d) returned a null pointer", ErrMemoryLimit, len(envelope))
	}
	if uint64(inPtr)+uint64(len(envelope)) > uint64(mem.Size()) {
		return nil, fmt.Errorf("%w: guest alloc(%d) returned out-of-range pointer %d (memory %d bytes)",
			ErrTrap, len(envelope), inPtr, mem.Size())
	}
	if !mem.Write(inPtr, envelope) {
		return nil, fmt.Errorf("%w: failed to write request envelope into guest memory at %d", ErrTrap, inPtr)
	}

	// 2) guest.invoke(ptr, len) → (outPtr<<32)|outLen
	results, err = invokeFn.Call(callCtx, uint64(inPtr), uint64(len(envelope)))
	if err != nil {
		return nil, h.callError(callCtx, ctx, mod, hook, timeoutMs, memoryMb, err, memoryPages(mem))
	}
	if len(results) != 1 {
		return nil, fmt.Errorf("%w: invoke returned %d values, want 1", ErrTrap, len(results))
	}
	packed := results[0]
	outPtr := uint32(packed >> 32)
	outLen := uint32(packed & 0xffffffff)
	if outLen > MaxOutputBytes {
		h.logViolation("wasmhost_output_too_large", mod, hook, timeoutMs, memoryMb,
			fmt.Sprintf("guest returned %d bytes (limit %d)", outLen, MaxOutputBytes))
		return nil, fmt.Errorf("%w: guest returned %d bytes (limit %d)", ErrOutputTooLarge, outLen, MaxOutputBytes)
	}
	var outBytes []byte
	if outLen > 0 {
		if outPtr == 0 {
			return nil, fmt.Errorf("%w: guest returned a null output pointer with length %d", ErrInvalidOutput, outLen)
		}
		view, ok := mem.Read(outPtr, outLen)
		if !ok {
			return nil, fmt.Errorf("%w: guest output region (ptr=%d len=%d) is out of bounds", ErrInvalidOutput, outPtr, outLen)
		}
		outBytes = append([]byte(nil), view...)
	}

	// 3) dealloc 释放输入/输出缓冲（尽力而为：失败忽略，实例随即关闭回收内存）
	deallocBestEffort(deallocFn, callCtx, inPtr, uint32(len(envelope)))
	if outLen > 0 {
		deallocBestEffort(deallocFn, callCtx, outPtr, outLen)
	}

	// 4) 解析输出信封
	result, parseErr := parseOutput(outBytes, time.Since(start))
	if parseErr != nil {
		if errors.Is(parseErr, ErrGuest) {
			var guestErr *GuestError
			if errors.As(parseErr, &guestErr) {
				h.logger.Info("wasmhost_guest_error",
					"hook", hook, "module_sha256", mod.SHA256(),
					"code", guestErr.Code, "timeout_ms", timeoutMs, "memory_mb", memoryMb)
			}
		} else {
			h.logViolation("wasmhost_invalid_output", mod, hook, timeoutMs, memoryMb, parseErr.Error())
		}
		return result, parseErr
	}
	return result, nil
}

// Close 幂等关闭 Host：拒绝后续 Compile/InvokeHook，等待在途调用结束，关闭全部已知 Module 与校验 Runtime。
func (h *Host) Close(ctx context.Context) error {
	if h == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	mods := make([]*Module, 0, len(h.modules))
	for m := range h.modules {
		mods = append(mods, m)
	}
	h.modules = make(map[*Module]struct{})
	rt := h.runtime
	h.mu.Unlock()

	var errs []error
	if rt != nil {
		if err := rt.Close(ctx); err != nil {
			errs = append(errs, fmt.Errorf("wasmhost: close validation runtime: %w", err))
		}
	}
	for _, m := range mods {
		if err := m.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// buildEnvelope 构造 guest 请求信封：{"hook":<hook>,"input":<rawInput>}。
// rawInput 不做 JSON 预校验：非法 JSON 会原样嵌入导致信封非法，交由 guest 解析并返回 INVALID_ARGUMENT（与 wasm-fee 探针约定一致）。
func buildEnvelope(hook string, rawInput []byte) ([]byte, error) {
	hookJSON, err := json.Marshal(hook)
	if err != nil {
		return nil, err
	}
	envelope := make([]byte, 0, len(hookJSON)+len(rawInput)+32)
	envelope = append(envelope, `{"hook":`...)
	envelope = append(envelope, hookJSON...)
	envelope = append(envelope, `,"input":`...)
	envelope = append(envelope, rawInput...)
	envelope = append(envelope, '}')
	return envelope, nil
}

// deallocBestEffort 尽力调用 guest dealloc；独立 50ms 超时避免恶意 dealloc 拖慢调用，失败一律忽略。
func deallocBestEffort(dealloc api.Function, callCtx context.Context, ptr, size uint32) {
	if dealloc == nil || ptr == 0 || size == 0 || callCtx.Err() != nil {
		return
	}
	freeCtx, cancel := context.WithTimeout(context.WithoutCancel(callCtx), 50*time.Millisecond)
	defer cancel()
	_, _ = dealloc.Call(freeCtx, uint64(ptr), uint64(size))
}

// parseOutput 解析 guest 输出信封。输出非法（非 JSON/字段缺失/结构不符）返回 ErrInvalidOutput；
// ok:false 返回 (*HookResult{OK:false,Error:ge}, ge)（ge 包装 ErrGuest）。
func parseOutput(out []byte, duration time.Duration) (*HookResult, error) {
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: guest returned an empty output", ErrInvalidOutput)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(out, &top); err != nil {
		return nil, fmt.Errorf("%w: output is not a JSON object: %v", ErrInvalidOutput, err)
	}
	okRaw, hasOK := top["ok"]
	if !hasOK {
		return nil, fmt.Errorf("%w: missing \"ok\" field", ErrInvalidOutput)
	}
	var okValue bool
	if err := json.Unmarshal(okRaw, &okValue); err != nil {
		return nil, fmt.Errorf("%w: \"ok\" must be a boolean: %v", ErrInvalidOutput, err)
	}
	if okValue {
		outRaw, hasOutput := top["output"]
		if !hasOutput {
			return nil, fmt.Errorf("%w: ok=true envelope is missing \"output\"", ErrInvalidOutput)
		}
		var explanation []Explanation
		if raw, has := top["explanation"]; has && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			if err := json.Unmarshal(raw, &explanation); err != nil {
				return nil, fmt.Errorf("%w: invalid \"explanation\": %v", ErrInvalidOutput, err)
			}
			for i, item := range explanation {
				if strings.TrimSpace(item.Code) == "" {
					return nil, fmt.Errorf("%w: explanation[%d] is missing code", ErrInvalidOutput, i)
				}
			}
		}
		result := &HookResult{
			OK:          true,
			Output:      append(json.RawMessage(nil), bytes.TrimSpace(outRaw)...),
			Explanation: explanation,
			Duration:    duration,
		}
		if fees, err := ParseFees(result.Output); err == nil {
			result.Fees = fees
		}
		return result, nil
	}

	errRaw, hasErr := top["error"]
	if !hasErr {
		return nil, fmt.Errorf("%w: ok=false envelope is missing \"error\"", ErrInvalidOutput)
	}
	var payload struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(errRaw, &payload); err != nil {
		return nil, fmt.Errorf("%w: invalid \"error\" object: %v", ErrInvalidOutput, err)
	}
	if strings.TrimSpace(payload.Code) == "" {
		return nil, fmt.Errorf("%w: error.code must not be empty", ErrInvalidOutput)
	}
	guestErr := &GuestError{Code: payload.Code, Message: payload.Message}
	return &HookResult{OK: false, Error: guestErr, Duration: duration}, guestErr
}

// callError 归类 guest 调用错误并记录违规日志。
func (h *Host) callError(callCtx, parentCtx context.Context, mod *Module, hook string, timeoutMs, memoryMb int, err error, memPages uint32) error {
	mapped := classifyCallError(callCtx, parentCtx, err, memPages, uint32(memoryMb*PagesPerMiB))
	event := "wasmhost_trap"
	switch {
	case errors.Is(mapped, ErrTimeout):
		event = "wasmhost_timeout"
	case errors.Is(mapped, ErrMemoryLimit):
		event = "wasmhost_memory_limit"
	}
	h.logViolation(event, mod, hook, timeoutMs, memoryMb, mapped.Error())
	return mapped
}

// logViolation 记录沙箱违规事件（模块摘要、hook、限制参数、原因），不记录业务输入/输出。
func (h *Host) logViolation(event string, mod *Module, hook string, timeoutMs, memoryMb int, reason string) {
	if h == nil || h.logger == nil {
		return
	}
	h.logger.Warn(event,
		"hook", hook,
		"module_sha256", mod.SHA256(),
		"timeout_ms", timeoutMs,
		"memory_mb", memoryMb,
		"reason", reason,
	)
}
