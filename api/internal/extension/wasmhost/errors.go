package wasmhost

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/tetratelabs/wazero/sys"
)

// 哨兵错误：全部可通过 errors.Is 判定；任何 guest 故障都不会导致宿主 panic。
var (
	// ErrInvalidModule 模块二进制非法、缺少必需导出（memory/alloc/dealloc/invoke）或签名不符。
	ErrInvalidModule = errors.New("wasmhost: invalid module")
	// ErrImportDenied 模块导入了白名单之外的任何函数/表/内存/全局（如 wasi clock_time_get、path_open、env.missing）。
	ErrImportDenied = errors.New("wasmhost: import denied")
	// ErrInvalidHook Hook 名不在 checkout.fee / checkout.filter / shipping.rates 之内。
	ErrInvalidHook = errors.New("wasmhost: invalid hook")
	// ErrTimeout 墙钟超时（context deadline）或 CloseOnContextDone 中断执行；同时匹配 context.DeadlineExceeded。
	ErrTimeout = errors.New("wasmhost: execution timeout")
	// ErrMemoryLimit 内存超限：模块声明的初始内存超过每调用上限、guest 耗尽内存上限后 trap 或 alloc 返回空指针。
	ErrMemoryLimit = errors.New("wasmhost: memory limit exceeded")
	// ErrTrap guest 执行了 unreachable/越界访问等 trap，或调用 proc_exit 主动终止。
	ErrTrap = errors.New("wasmhost: guest trap")
	// ErrOutputTooLarge guest 返回的输出长度超过 64 KiB。
	ErrOutputTooLarge = errors.New("wasmhost: output too large")
	// ErrInvalidOutput 输出不是合法 JSON、缺少 ok/output/error 必需字段或结构不符（含越界输出指针）。
	ErrInvalidOutput = errors.New("wasmhost: invalid output")
	// ErrGuest guest 返回 {"ok":false,"error":{code,message}}；具体错误类型为 *GuestError。
	ErrGuest = errors.New("wasmhost: guest error")
	// ErrInputTooLarge Hook 输入 JSON 超过 256 KiB。
	ErrInputTooLarge = errors.New("wasmhost: input too large")
	// ErrClosed Host 或 Module 已 Close。
	ErrClosed = errors.New("wasmhost: host or module closed")
)

// GuestError 是 guest 以 {"ok":false,"error":{"code","message"}} 返回的业务错误。
// errors.Is(err, ErrGuest) 为真，errors.As(err, &guestErr) 可取出 Code/Message。
type GuestError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *GuestError) Error() string {
	if e == nil {
		return ErrGuest.Error()
	}
	return fmt.Sprintf("wasmhost: guest error %s: %s", e.Code, e.Message)
}

// Unwrap 让 errors.Is(err, ErrGuest) 成立。
func (e *GuestError) Unwrap() error { return ErrGuest }

// isMemoryLimitErrorText 识别 wazero v1.12 的内存超限类错误文本。
// wazero v1.12 在解码模块内存时对 min/max 超过 WithMemoryLimitPages 的情况返回
// "min N pages (...) over limit of M pages (...)" / "max ... over limit of ..."；
// 运行时 memory.grow 失败按 WASM 规范返回 -1（不 trap），因此另保留对 "out of memory"/"memory limit"
// 文本的防御性匹配（未来引擎或宿主函数可能产生）。
func isMemoryLimitErrorText(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "out of memory") ||
		strings.Contains(lower, "memory limit") ||
		strings.Contains(lower, "over limit of")
}

// classifyCompileError 将 wazero 编译/实例化错误归类为 ErrMemoryLimit 或 ErrInvalidModule。
func classifyCompileError(err error) error {
	if err == nil {
		return nil
	}
	if isMemoryLimitErrorText(err.Error()) {
		return fmt.Errorf("%w: %w", ErrMemoryLimit, err)
	}
	return fmt.Errorf("%w: %w", ErrInvalidModule, err)
}

// classifyCallError 将 guest 调用返回的错误归类为 ErrTimeout / ErrMemoryLimit / ErrTrap。
//
// 归类规则（按顺序）：
//  1. context deadline 到期（callCtx 或错误链中带 context.DeadlineExceeded）→ ErrTimeout + context.DeadlineExceeded；
//  2. wazero *sys.ExitError：ExitCodeDeadlineExceeded → ErrTimeout；ExitCodeContextCanceled → ErrTimeout（父 ctx 被取消）；
//     其它退出码（含 proc_exit(0)）→ ErrTrap 并记录退出码，宿主进程不会退出；
//  3. 调用方 ctx 已结束 → ErrTimeout 包装 ctx 错误；
//  4. 错误文本命中内存超限特征 → ErrMemoryLimit；
//  5. context.Canceled → ErrTimeout + context.Canceled；
//  6. trap 文本为 unreachable 且 guest 线性内存已增长到本调用页数上限 → ErrMemoryLimit
//     （wazero v1.12 的 memory.grow 按规范返回 -1 而不 trap，内存耗尽探针以 unreachable 终止，此处识别为内存超限）；
//  7. 其它 → ErrTrap。
func classifyCallError(callCtx, parentCtx context.Context, err error, memPages, memLimitPages uint32) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) || (callCtx != nil && errors.Is(callCtx.Err(), context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", ErrTimeout, context.DeadlineExceeded)
	}
	var exitErr *sys.ExitError
	if errors.As(err, &exitErr) {
		switch exitErr.ExitCode() {
		case sys.ExitCodeDeadlineExceeded:
			return fmt.Errorf("%w: %w", ErrTimeout, context.DeadlineExceeded)
		case sys.ExitCodeContextCanceled:
			if parentCtx != nil && errors.Is(parentCtx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("%w: %w", ErrTimeout, context.DeadlineExceeded)
			}
			return fmt.Errorf("%w: %w", ErrTimeout, context.Canceled)
		default:
			return fmt.Errorf("%w: guest called proc_exit(%d)", ErrTrap, exitErr.ExitCode())
		}
	}
	if parentCtx != nil && parentCtx.Err() != nil {
		if errors.Is(parentCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", ErrTimeout, context.DeadlineExceeded)
		}
		return fmt.Errorf("%w: %w", ErrTimeout, parentCtx.Err())
	}
	if isMemoryLimitErrorText(err.Error()) {
		return fmt.Errorf("%w: %w", ErrMemoryLimit, err)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", ErrTimeout, context.Canceled)
	}
	if strings.Contains(err.Error(), "unreachable") && memLimitPages > 0 && memPages >= memLimitPages {
		return fmt.Errorf("%w: guest exhausted the %d-page memory limit and trapped: %w", ErrMemoryLimit, memLimitPages, err)
	}
	return fmt.Errorf("%w: %w", ErrTrap, err)
}
