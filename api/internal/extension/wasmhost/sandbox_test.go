// spec: UC-EXT-042

package wasmhost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestSandboxTimeoutAndRecovery 验证死循环模块在墙钟超时后被中断（ErrTimeout，远小于 2s），
// 且 Host/Runtime 在超时后仍可继续调用正常模块；负值 TimeoutMs 夹取到 1ms；取消调用方 ctx 也会中断。
func TestSandboxTimeoutAndRecovery(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)
	loopMod := compileFixture(t, h, "loop.wasm")
	feeMod := compileFixture(t, h, "wasm-fee.wasm")

	start := time.Now()
	_, err := h.InvokeHook(ctx, loopMod, HookCheckoutFee, json.RawMessage(`{}`), HookOptions{TimeoutMs: 50, MemoryMb: 16})
	elapsed := time.Since(start)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("deadloop err = %v, want ErrTimeout", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadloop err = %v, want wrapping context.DeadlineExceeded", err)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("deadloop timed out after %v, want well under 2s", elapsed)
	}

	// 超时后同一个 Host 与 Runtime 仍可继续调用（超时只终止当次实例）
	if _, err := h.InvokeHook(ctx, loopMod, HookCheckoutFee, nil, HookOptions{TimeoutMs: 10}); !errors.Is(err, ErrTimeout) {
		t.Fatalf("second deadloop err = %v, want ErrTimeout", err)
	}
	res, err := h.InvokeHook(ctx, feeMod, HookCheckoutFee, json.RawMessage(`{"subtotalMinor":10000}`), HookOptions{})
	if err != nil || !res.OK {
		t.Fatalf("after timeout, fee probe failed: result=%+v err=%v", res, err)
	}
	if len(res.Fees) != 1 || res.Fees[0].AmountMinor != 0 {
		t.Fatalf("after timeout, fee probe fees = %+v, want amountMinor=0", res.Fees)
	}

	// 负值 TimeoutMs 夹取到 MinTimeoutMs=1ms，死循环应快速超时
	start = time.Now()
	if _, err := h.InvokeHook(ctx, loopMod, HookCheckoutFee, nil, HookOptions{TimeoutMs: -100}); !errors.Is(err, ErrTimeout) {
		t.Fatalf("negative timeout err = %v, want ErrTimeout", err)
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("clamped negative timeout took %v, want well under 2s", elapsed)
	}

	// 调用方 ctx 取消 → CloseOnContextDone 中断并归类 ErrTimeout（同时匹配 context.Canceled）
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = h.InvokeHook(cancelCtx, feeMod, HookCheckoutFee, json.RawMessage(`{}`), HookOptions{})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("canceled ctx err = %v, want ErrTimeout", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx err = %v, want wrapping context.Canceled", err)
	}
}

// TestSandboxMemoryLimit 验证内存沙箱限制：
//   - 循环 memory.grow 触达每调用页数上限后 unreachable → ErrMemoryLimit；
//   - 声明初始内存超过每调用 memoryMb 上限 → ErrMemoryLimit；
//   - 同一模块在足够大的 memoryMb 下可实例化（执行 unreachable → ErrTrap），证明限制按调用生效；
//   - guest alloc 返回空指针 → ErrMemoryLimit；
//   - 模块声明内存超过宿主最大允许值（256 MiB）→ Compile 返回 ErrMemoryLimit。
func TestSandboxMemoryLimit(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)

	// 1) memory.grow 循环到 2 MiB（32 页）上限后 unreachable
	bomb := compileFixture(t, h, "mem-bomb.wasm")
	_, err := h.InvokeHook(ctx, bomb, HookCheckoutFee, nil, HookOptions{TimeoutMs: 1000, MemoryMb: 2})
	if !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("mem-bomb err = %v, want ErrMemoryLimit", err)
	}
	if !strings.Contains(err.Error(), "32-page memory limit") {
		t.Fatalf("mem-bomb err = %q, want exhausted 32-page memory limit classification", err)
	}

	// 2) 模块声明 32 页初始内存，memoryMb=1 只允许 16 页
	large := compileFixture(t, h, "mem-large.wasm")
	if large.MinMemoryPages() != 32 {
		t.Fatalf("mem-large MinMemoryPages() = %d, want 32", large.MinMemoryPages())
	}
	_, err = h.InvokeHook(ctx, large, HookCheckoutFee, nil, HookOptions{TimeoutMs: 200, MemoryMb: 1})
	if !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("mem-large with memoryMb=1 err = %v, want ErrMemoryLimit", err)
	}
	if !strings.Contains(err.Error(), "32 pages") || !strings.Contains(err.Error(), "16 pages") {
		t.Fatalf("mem-large err = %q, want mention of 32 pages and 16 pages", err)
	}

	// 3) 同一模块在 memoryMb=16（256 页）下可实例化，invoke 执行 unreachable → ErrTrap
	if _, err := h.InvokeHook(ctx, large, HookCheckoutFee, nil, HookOptions{TimeoutMs: 200, MemoryMb: 16}); !errors.Is(err, ErrTrap) {
		t.Fatalf("mem-large with memoryMb=16 err = %v, want ErrTrap", err)
	}

	// 4) alloc 返回空指针 → ErrMemoryLimit
	allocFail := compileFixture(t, h, "alloc-fail.wasm")
	if _, err := h.InvokeHook(ctx, allocFail, HookCheckoutFee, nil, HookOptions{}); !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("alloc-fail err = %v, want ErrMemoryLimit", err)
	}

	// 5) 模块声明内存超过宿主最大允许值（256 MiB = 4096 页）→ Compile 返回 ErrMemoryLimit
	tooBig := buildTestWasm(true, MaxMemoryMb*PagesPerMiB+1)
	if mod, err := h.Compile(ctx, tooBig); !errors.Is(err, ErrMemoryLimit) {
		if mod != nil {
			_ = mod.Close(ctx)
		}
		t.Fatalf("Compile(4097 pages) err = %v, want ErrMemoryLimit", err)
	}
}

// TestSandboxOutputTooLarge 验证 guest 返回超过 64 KiB 输出缓冲时在读取前即被拒绝（ErrOutputTooLarge）。
func TestSandboxOutputTooLarge(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)
	mod := compileFixture(t, h, "big-output.wasm")
	_, err := h.InvokeHook(ctx, mod, HookCheckoutFee, nil, HookOptions{})
	if !errors.Is(err, ErrOutputTooLarge) {
		t.Fatalf("big-output err = %v, want ErrOutputTooLarge", err)
	}
	if !strings.Contains(err.Error(), "70000") || !strings.Contains(err.Error(), "65536") {
		t.Fatalf("big-output err = %q, want mention of 70000 and 65536", err)
	}
}

// TestSandboxTrapAndProcExit 验证 unreachable trap → ErrTrap；guest 调用 proc_exit(7) 不会退出宿主进程，
// 归类为 ErrTrap 并记录退出码，且同一个 Host 之后仍可正常调用其它模块。
func TestSandboxTrapAndProcExit(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)

	trapMod := compileFixture(t, h, "trap.wasm")
	_, err := h.InvokeHook(ctx, trapMod, HookCheckoutFee, nil, HookOptions{})
	if !errors.Is(err, ErrTrap) {
		t.Fatalf("trap err = %v, want ErrTrap", err)
	}
	if !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("trap err = %q, want mention of unreachable", err)
	}

	procMod := compileFixture(t, h, "proc-exit.wasm")
	_, err = h.InvokeHook(ctx, procMod, HookCheckoutFee, nil, HookOptions{})
	if !errors.Is(err, ErrTrap) {
		t.Fatalf("proc-exit err = %v, want ErrTrap", err)
	}
	if !strings.Contains(err.Error(), "proc_exit(7)") {
		t.Fatalf("proc-exit err = %q, want recorded exit code proc_exit(7)", err)
	}

	// proc_exit 没有终止宿主进程：同一个 Host 与其它模块仍可正常调用
	feeMod := compileFixture(t, h, "wasm-fee.wasm")
	res, err := h.InvokeHook(ctx, feeMod, HookCheckoutFee, json.RawMessage(`{"subtotalMinor":9999}`), HookOptions{})
	if err != nil || !res.OK || len(res.Fees) != 1 || res.Fees[0].AmountMinor != 500 {
		t.Fatalf("after proc_exit, fee probe failed: result=%+v err=%v", res, err)
	}
}

// TestInvalidOutputHandling 验证非 JSON 输出、缺 output 字段、越界输出指针均返回 ErrInvalidOutput。
func TestInvalidOutputHandling(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)
	for _, fixture := range []string{"bad-output.wasm", "missing-output.wasm", "bad-pointer.wasm"} {
		t.Run(fixture, func(t *testing.T) {
			mod := compileFixture(t, h, fixture)
			res, err := h.InvokeHook(ctx, mod, HookCheckoutFee, nil, HookOptions{})
			if !errors.Is(err, ErrInvalidOutput) {
				t.Fatalf("%s err = %v, want ErrInvalidOutput", fixture, err)
			}
			if res != nil {
				t.Fatalf("%s result = %+v, want nil", fixture, res)
			}
		})
	}
}
