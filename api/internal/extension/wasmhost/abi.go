package wasmhost

import (
	"encoding/json"
	"fmt"
	"time"
)

// 支持的同步 Hook 名称（与 docs/spec/extensions/extension-host.md 的 WASM hooks 子集一致）。
const (
	HookCheckoutFee    = "checkout.fee"
	HookCheckoutFilter = "checkout.filter"
	HookShippingRates  = "shipping.rates"
)

// 限制常量。HookOptions 的零值表示使用默认超时/内存上限，越界值夹取到 [Min, Max]。
const (
	DefaultTimeoutMs = 50
	MinTimeoutMs     = 1
	MaxTimeoutMs     = 2000

	DefaultMemoryMb = 16
	MinMemoryMb     = 1
	MaxMemoryMb     = 256

	// MaxInputBytes Hook 输入 JSON（json.RawMessage）的字节上限。
	MaxInputBytes = 256 * 1024
	// MaxOutputBytes guest 返回输出缓冲的字节上限（64 KiB）。
	MaxOutputBytes = 64 * 1024
	// MaxModuleBytes 允许编译的 .wasm 二进制大小上限。
	MaxModuleBytes = 16 << 20

	// PagesPerMiB WASM 线性内存页为 64 KiB，因此 1 MiB = 16 页。
	PagesPerMiB = 16
	// wasmPageBytes 单页字节数。
	wasmPageBytes = 64 * 1024
)

// allowedHooks 是 InvokeHook 接受的全部 Hook 名。
var allowedHooks = map[string]bool{
	HookCheckoutFee:    true,
	HookCheckoutFilter: true,
	HookShippingRates:  true,
}

// allowedHookNames 用于错误信息（固定顺序）。
var allowedHookNames = []string{HookCheckoutFee, HookCheckoutFilter, HookShippingRates}

// ValidHook 报告 hook 是否在宿主允许的三个同步 Hook 之内。
func ValidHook(hook string) bool { return allowedHooks[hook] }

// HookOptions 是单次 InvokeHook 的可选限制；零值取默认值（超时 50ms、内存 16 MiB）。
type HookOptions struct {
	// TimeoutMs 墙钟超时（毫秒），夹取到 1..2000；0 表示默认 50。
	TimeoutMs int
	// MemoryMb 本次调用的 guest 线性内存上限（MiB），夹取到 1..256；0 表示默认 16。
	MemoryMb int
}

// resolveHookOptions 归一化 HookOptions：0 取默认值，越界夹取到合法区间。
func resolveHookOptions(opts HookOptions) (timeoutMs, memoryMb int) {
	timeoutMs = opts.TimeoutMs
	if timeoutMs == 0 {
		timeoutMs = DefaultTimeoutMs
	}
	if timeoutMs < MinTimeoutMs {
		timeoutMs = MinTimeoutMs
	}
	if timeoutMs > MaxTimeoutMs {
		timeoutMs = MaxTimeoutMs
	}
	memoryMb = opts.MemoryMb
	if memoryMb == 0 {
		memoryMb = DefaultMemoryMb
	}
	if memoryMb < MinMemoryMb {
		memoryMb = MinMemoryMb
	}
	if memoryMb > MaxMemoryMb {
		memoryMb = MaxMemoryMb
	}
	return timeoutMs, memoryMb
}

// Explanation 是 guest 输出信封中可选的决定说明项。
type Explanation struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Fee 是 wasm-fee 模板约定的费用结果项（output.fees[]）。
type Fee struct {
	Code        string `json:"code"`
	Label       string `json:"label"`
	AmountMinor int64  `json:"amountMinor"`
}

// HookResult 是一次 InvokeHook 的结果。
//   - OK=true：Output 为 guest 返回的原始 output JSON，Explanation 为可选说明，Fees 为按 wasm-fee 约定解析出的费用（无 fees 时为 nil）；
//   - OK=false：Error 为 guest 返回的业务错误（同时作为 InvokeHook 的 error 返回，errors.Is(err, ErrGuest) 为真）。
type HookResult struct {
	OK          bool
	Output      json.RawMessage
	Explanation []Explanation
	Error       *GuestError
	Fees        []Fee
	Duration    time.Duration
}

// ParseFees 按 wasm-fee 输出约定解析 {"fees":[{"code","label","amountMinor"}]}。
// output 无 fees 字段（或为 null/空数组）时返回 nil, nil；结构非法时返回包装 ErrInvalidOutput 的错误。
func ParseFees(output json.RawMessage) ([]Fee, error) {
	if len(output) == 0 {
		return nil, fmt.Errorf("%w: empty output", ErrInvalidOutput)
	}
	var shape struct {
		Fees []Fee `json:"fees"`
	}
	if err := json.Unmarshal(output, &shape); err != nil {
		return nil, fmt.Errorf("%w: parse fees: %v", ErrInvalidOutput, err)
	}
	if len(shape.Fees) == 0 {
		return nil, nil
	}
	return shape.Fees, nil
}

// pagesToMiB 将 WASM 页数格式化为 MiB 文本，仅用于错误信息。
func pagesToMiB(pages uint32) string {
	bytes := uint64(pages) * wasmPageBytes
	if bytes%(1024*1024) == 0 {
		return fmt.Sprintf("%d MiB", bytes/(1024*1024))
	}
	return fmt.Sprintf("%.2f MiB", float64(bytes)/(1024*1024))
}
