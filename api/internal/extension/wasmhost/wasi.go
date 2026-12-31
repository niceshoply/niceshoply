package wasmhost

import (
	"context"
	"encoding/binary"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/sys"
)

// wasiModuleName 是唯一允许的导入模块名。
const wasiModuleName = "wasi_snapshot_preview1"

// WASI preview1 errno 常量（仅用到的两个）。
const (
	wasiErrnoSuccess = 0
	wasiErrnoFault   = 21 // EFAULT
)

// allowedWASIImports 是宿主自行提供最小桩实现的 WASI 函数白名单（Rust std 启动/panic 所需）。
// 不提供：文件系统（fd_open/path_open/fd_read 等）、环境变量与参数真实数据、网络 socket、
// 系统时钟（clock_time_get）、随机源（random_get）——导入这些或任何未知函数都会在 Compile 阶段被拒绝。
var allowedWASIImports = map[string]bool{
	"environ_get":       true,
	"environ_sizes_get": true,
	"args_get":          true,
	"args_sizes_get":    true,
	"fd_write":          true,
	"proc_exit":         true,
}

// allowedWASIImportList 固定顺序的白名单，用于错误信息输出。
var allowedWASIImportList = []string{
	"args_get",
	"args_sizes_get",
	"environ_get",
	"environ_sizes_get",
	"fd_write",
	"proc_exit",
}

// instantiateWASIStubs 在给定 wazero Runtime 中注册并实例化 wasi_snapshot_preview1 最小桩模块。
// 所有桩都只读写 guest 线性内存，不接触真实文件、终端、环境变量或网络。任何桩都不会 panic 到宿主：
// proc_exit 按 wazero 约定先 CloseWithExitCode 再以 *sys.ExitError panic，由 wazero 在 Call 内部恢复为错误。
func instantiateWASIStubs(ctx context.Context, rt wazero.Runtime) error {
	i32 := api.ValueTypeI32
	builder := rt.NewHostModuleBuilder(wasiModuleName)

	// environ_sizes_get(environc *mut u32, environ_buf_len *mut u32) -> errno：写 0,0 后返回 0。
	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, mod api.Module, stack []uint64) {
			stack[0] = writeTwoZeros(mod, uint32(stack[0]), uint32(stack[1]))
		}), []api.ValueType{i32, i32}, []api.ValueType{i32}).
		Export("environ_sizes_get")

	// environ_get(environ **u8, environ_buf *u8) -> errno：无环境变量，直接返回 0。
	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, _ api.Module, stack []uint64) {
			stack[0] = wasiErrnoSuccess
		}), []api.ValueType{i32, i32}, []api.ValueType{i32}).
		Export("environ_get")

	// args_sizes_get(argc *mut u32, argv_buf_size *mut u32) -> errno：写 0,0 后返回 0。
	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, mod api.Module, stack []uint64) {
			stack[0] = writeTwoZeros(mod, uint32(stack[0]), uint32(stack[1]))
		}), []api.ValueType{i32, i32}, []api.ValueType{i32}).
		Export("args_sizes_get")

	// args_get(argv **u8, argv_buf *u8) -> errno：无参数，直接返回 0。
	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, _ api.Module, stack []uint64) {
			stack[0] = wasiErrnoSuccess
		}), []api.ValueType{i32, i32}, []api.ValueType{i32}).
		Export("args_get")

	// fd_write(fd i32, iovs *const iovec, iovs_len i32, nwritten *mut u32) -> errno：
	// 丢弃所有输出（不触碰真实文件/终端），只把 iovec 中声明的总字节数累加写回 nwritten。
	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(_ context.Context, mod api.Module, stack []uint64) {
			iovs := uint32(stack[1])
			iovsLen := uint32(stack[2])
			nwrittenPtr := uint32(stack[3])
			stack[0] = stubFDWrite(mod, iovs, iovsLen, nwrittenPtr)
		}), []api.ValueType{i32, i32, i32, i32}, []api.ValueType{i32}).
		Export("fd_write")

	// proc_exit(code i32) -> ()：绝不能真正退出宿主进程。关闭当前 guest 实例并以 *sys.ExitError 终止本次调用，
	// 由宿主归类为 ErrTrap 并记录退出码。
	builder.NewFunctionBuilder().
		WithGoModuleFunction(api.GoModuleFunc(func(ctx context.Context, mod api.Module, stack []uint64) {
			exitCode := uint32(stack[0])
			_ = mod.CloseWithExitCode(ctx, exitCode)
			panic(sys.NewExitError(exitCode))
		}), []api.ValueType{i32}, nil).
		Export("proc_exit")

	_, err := builder.Instantiate(ctx)
	return err
}

// writeTwoZeros 在两个 guest 指针处写入 0；任一地址非法时返回 EFAULT。
func writeTwoZeros(mod api.Module, first, second uint32) uint64 {
	mem := mod.Memory()
	if mem == nil || !mem.WriteUint32Le(first, 0) || !mem.WriteUint32Le(second, 0) {
		return wasiErrnoFault
	}
	return wasiErrnoSuccess
}

// stubFDWrite 实现 fd_write 的丢弃语义：不读真实文件、不写终端，仅统计 iovec 长度并写回 nwritten。
// 为防止恶意 guest 传入超大 iovsLen 拖慢宿主，最多遍历 64 个 iovec；超过时按写入 0 字节成功返回。
func stubFDWrite(mod api.Module, iovs, iovsLen, nwrittenPtr uint32) uint64 {
	mem := mod.Memory()
	if mem == nil {
		return wasiErrnoFault
	}
	var total uint64
	if iovsLen <= 64 {
		for i := uint32(0); i < iovsLen; i++ {
			entry, ok := mem.Read(iovs+i*8, 8)
			if !ok {
				return wasiErrnoFault
			}
			total += uint64(binary.LittleEndian.Uint32(entry[4:8]))
		}
	}
	if total > 0xffffffff {
		total = 0xffffffff
	}
	if !mem.WriteUint32Le(nwrittenPtr, uint32(total)) {
		return wasiErrnoFault
	}
	return wasiErrnoSuccess
}
