// spec: UC-EXT-040

package wasmhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// TestWasmFeeProbe 用 plugin-kit 的 wasm-fee 模板构建产物验证调用语义：
// subtotalMinor=10000 → 费用 0；subtotalMinor=9999 → 费用 500；explanation 存在；
// 同一输入重复调用输出逐字节一致（确定性）；非 checkout.fee hook → guest INVALID_ARGUMENT；
// 非法 JSON 输入 → guest INVALID_ARGUMENT；空输入按 null 处理。
func TestWasmFeeProbe(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)
	mod := compileFixture(t, h, "wasm-fee.wasm")

	// 1) subtotalMinor=10000 → 费用 0，Fees 便捷解析与 explanation 均可用
	resZero, err := h.InvokeHook(ctx, mod, HookCheckoutFee, json.RawMessage(`{"subtotalMinor":10000,"currency":"CNY"}`), HookOptions{})
	if err != nil {
		t.Fatalf("InvokeHook(10000): %v", err)
	}
	if resZero == nil || !resZero.OK || resZero.Error != nil {
		t.Fatalf("InvokeHook(10000) result = %+v, want OK", resZero)
	}
	wantZero := []Fee{{Code: "small-order", Label: "Small order fee", AmountMinor: 0}}
	if !reflect.DeepEqual(resZero.Fees, wantZero) {
		t.Fatalf("Fees = %+v, want %+v", resZero.Fees, wantZero)
	}
	if len(resZero.Explanation) != 1 || resZero.Explanation[0].Code != "DETERMINISTIC_FEE" ||
		!strings.Contains(resZero.Explanation[0].Message, "10000") {
		t.Fatalf("Explanation = %+v, want DETERMINISTIC_FEE with threshold 10000", resZero.Explanation)
	}
	parsedFees, err := ParseFees(resZero.Output)
	if err != nil {
		t.Fatalf("ParseFees(%s): %v", resZero.Output, err)
	}
	if !reflect.DeepEqual(parsedFees, wantZero) {
		t.Fatalf("ParseFees() = %+v, want %+v", parsedFees, wantZero)
	}

	// 2) subtotalMinor=9999 → 费用 500
	resFee, err := h.InvokeHook(ctx, mod, HookCheckoutFee, json.RawMessage(`{"subtotalMinor":9999}`), HookOptions{TimeoutMs: 50, MemoryMb: 16})
	if err != nil {
		t.Fatalf("InvokeHook(9999): %v", err)
	}
	wantFee := []Fee{{Code: "small-order", Label: "Small order fee", AmountMinor: 500}}
	if !resFee.OK || !reflect.DeepEqual(resFee.Fees, wantFee) {
		t.Fatalf("InvokeHook(9999) = %+v (fees=%+v), want fees %+v", resFee, resFee.Fees, wantFee)
	}

	// 3) 确定性：同一输入重复调用，输出逐字节一致、explanation 深度一致
	resFeeRepeat, err := h.InvokeHook(ctx, mod, HookCheckoutFee, json.RawMessage(`{"subtotalMinor":9999}`), HookOptions{})
	if err != nil {
		t.Fatalf("InvokeHook(9999) repeat: %v", err)
	}
	if !bytes.Equal(resFee.Output, resFeeRepeat.Output) {
		t.Fatalf("non-deterministic output: %q vs %q", resFee.Output, resFeeRepeat.Output)
	}
	if !reflect.DeepEqual(resFee.Explanation, resFeeRepeat.Explanation) {
		t.Fatalf("non-deterministic explanation: %+v vs %+v", resFee.Explanation, resFeeRepeat.Explanation)
	}
	resZeroRepeat, err := h.InvokeHook(ctx, mod, HookCheckoutFee, json.RawMessage(`{"subtotalMinor":10000,"currency":"CNY"}`), HookOptions{})
	if err != nil {
		t.Fatalf("InvokeHook(10000) repeat: %v", err)
	}
	if !bytes.Equal(resZero.Output, resZeroRepeat.Output) {
		t.Fatalf("non-deterministic output for 10000: %q vs %q", resZero.Output, resZeroRepeat.Output)
	}

	// 4) 宿主允许但 wasm-fee 不支持的 hook（checkout.filter）→ guest 返回 ok:false INVALID_ARGUMENT
	resFilter, err := h.InvokeHook(ctx, mod, HookCheckoutFilter, json.RawMessage(`{"subtotalMinor":10000}`), HookOptions{})
	if !errors.Is(err, ErrGuest) {
		t.Fatalf("InvokeHook(checkout.filter) err = %v, want ErrGuest", err)
	}
	var guestErr *GuestError
	if !errors.As(err, &guestErr) {
		t.Fatalf("err = %v does not wrap *GuestError", err)
	}
	if guestErr.Code != "INVALID_ARGUMENT" || !strings.Contains(guestErr.Message, "checkout.fee") {
		t.Fatalf("GuestError = %+v, want INVALID_ARGUMENT mentioning checkout.fee", guestErr)
	}
	if resFilter == nil || resFilter.OK || resFilter.Error == nil || resFilter.Error.Code != "INVALID_ARGUMENT" {
		t.Fatalf("result on guest error = %+v, want OK=false with Error.Code=INVALID_ARGUMENT", resFilter)
	}

	// 5) 非法 JSON 输入（信封随之非法）→ guest 解析失败 INVALID_ARGUMENT
	resInvalid, err := h.InvokeHook(ctx, mod, HookCheckoutFee, json.RawMessage(`{"subtotalMinor":`), HookOptions{})
	if !errors.Is(err, ErrGuest) {
		t.Fatalf("InvokeHook(invalid json) err = %v, want ErrGuest", err)
	}
	guestErr = nil
	if !errors.As(err, &guestErr) || guestErr.Code != "INVALID_ARGUMENT" {
		t.Fatalf("InvokeHook(invalid json) err = %v, want *GuestError INVALID_ARGUMENT", err)
	}
	if resInvalid == nil || resInvalid.OK || resInvalid.Error == nil {
		t.Fatalf("result on invalid json = %+v, want OK=false with Error", resInvalid)
	}

	// 6) 空输入按 null 处理：subtotalMinor 缺失按 0 计 → 费用 500
	resNil, err := h.InvokeHook(ctx, mod, HookCheckoutFee, nil, HookOptions{})
	if err != nil {
		t.Fatalf("InvokeHook(nil input): %v", err)
	}
	if !resNil.OK || !reflect.DeepEqual(resNil.Fees, wantFee) {
		t.Fatalf("InvokeHook(nil input) = %+v, want fees %+v", resNil, wantFee)
	}
}

// TestInvokeHookArgumentValidation 验证宿主侧参数校验与 ParseFees 行为。
func TestInvokeHookArgumentValidation(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)
	mod := compileFixture(t, h, "wasm-fee.wasm")

	// 不在三个同步 hook 内的名字 → ErrInvalidHook（未进入 guest）
	if _, err := h.InvokeHook(ctx, mod, "cart.validate", json.RawMessage(`{}`), HookOptions{}); !errors.Is(err, ErrInvalidHook) {
		t.Fatalf("invalid hook err = %v, want ErrInvalidHook", err)
	}

	// nil 模块 → ErrInvalidModule
	if _, err := h.InvokeHook(ctx, nil, HookCheckoutFee, nil, HookOptions{}); !errors.Is(err, ErrInvalidModule) {
		t.Fatalf("nil module err = %v, want ErrInvalidModule", err)
	}

	// 来自其它 Host 的模块 → ErrInvalidModule
	otherHost := newTestHost(t)
	if _, err := otherHost.InvokeHook(ctx, mod, HookCheckoutFee, nil, HookOptions{}); !errors.Is(err, ErrInvalidModule) {
		t.Fatalf("foreign module err = %v, want ErrInvalidModule", err)
	}

	// 输入超过 256 KiB → ErrInputTooLarge
	bigInput := json.RawMessage(`"` + strings.Repeat("a", MaxInputBytes) + `"`)
	if _, err := h.InvokeHook(ctx, mod, HookCheckoutFee, bigInput, HookOptions{}); !errors.Is(err, ErrInputTooLarge) {
		t.Fatalf("oversized input err = %v, want ErrInputTooLarge", err)
	}

	// ParseFees：无 fees 返回 nil；空/非法结构返回 ErrInvalidOutput
	if fees, err := ParseFees(json.RawMessage(`{"count":1}`)); err != nil || fees != nil {
		t.Fatalf("ParseFees(no fees) = %+v, %v; want nil, nil", fees, err)
	}
	if _, err := ParseFees(json.RawMessage(`{"fees":"bad"}`)); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("ParseFees(bad fees) err = %v, want ErrInvalidOutput", err)
	}
	if _, err := ParseFees(nil); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("ParseFees(empty) err = %v, want ErrInvalidOutput", err)
	}
}

// TestHookOptionsClamping 验证 timeoutMs 夹取 1..2000（默认 50）、memoryMb 夹取 1..256（默认 16）。
func TestHookOptionsClamping(t *testing.T) {
	cases := []struct {
		name        string
		opts        HookOptions
		wantTimeout int
		wantMemory  int
	}{
		{"zero uses defaults", HookOptions{}, DefaultTimeoutMs, DefaultMemoryMb},
		{"in range unchanged", HookOptions{TimeoutMs: 100, MemoryMb: 32}, 100, 32},
		{"below minimum clamps", HookOptions{TimeoutMs: -10, MemoryMb: -3}, MinTimeoutMs, MinMemoryMb},
		{"at bounds unchanged", HookOptions{TimeoutMs: MaxTimeoutMs, MemoryMb: MaxMemoryMb}, MaxTimeoutMs, MaxMemoryMb},
		{"above maximum clamps", HookOptions{TimeoutMs: 99999, MemoryMb: 100000}, MaxTimeoutMs, MaxMemoryMb},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotTimeout, gotMemory := resolveHookOptions(tc.opts)
			if gotTimeout != tc.wantTimeout || gotMemory != tc.wantMemory {
				t.Fatalf("resolveHookOptions(%+v) = (%d, %d), want (%d, %d)",
					tc.opts, gotTimeout, gotMemory, tc.wantTimeout, tc.wantMemory)
			}
		})
	}
}
