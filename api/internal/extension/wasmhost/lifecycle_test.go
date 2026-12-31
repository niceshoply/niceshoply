// spec: UC-EXT-043

package wasmhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestFreshInstancePerCall 验证每次调用都是全新 guest 实例：guest 全局计数器每次从 0 自增，
// 因此连续调用的 count 均为 1 且输出逐字节一致（全局状态/内存不跨调用残留）。
func TestFreshInstancePerCall(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)
	mod := compileFixture(t, h, "counter.wasm")

	var outputs [][]byte
	for i := 0; i < 3; i++ {
		res, err := h.InvokeHook(ctx, mod, HookCheckoutFee, json.RawMessage(`{}`), HookOptions{})
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		if !res.OK {
			t.Fatalf("call %d: result = %+v, want OK", i, res)
		}
		var out struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal(res.Output, &out); err != nil {
			t.Fatalf("call %d: unmarshal output %q: %v", i, res.Output, err)
		}
		if out.Count != 1 {
			t.Fatalf("call %d: count = %d, want 1 (fresh instance per call)", i, out.Count)
		}
		outputs = append(outputs, res.Output)
	}
	for i := 1; i < len(outputs); i++ {
		if !bytes.Equal(outputs[0], outputs[i]) {
			t.Fatalf("call %d output %q differs from call 0 output %q", i, outputs[i], outputs[0])
		}
	}
}

// TestConcurrentInvokeHook 验证 8 路并发调用同一 Module 的安全性：各自独立实例，互不干扰。
func TestConcurrentInvokeHook(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)
	mod := compileFixture(t, h, "wasm-fee.wasm")

	const workers = 8
	const iterations = 4
	var wg sync.WaitGroup
	errCh := make(chan error, workers*iterations)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				subtotal := 10000
				wantAmount := int64(0)
				if (worker+i)%2 == 1 {
					subtotal = 9999
					wantAmount = 500
				}
				input, err := json.Marshal(map[string]int{"subtotalMinor": subtotal})
				if err != nil {
					errCh <- fmt.Errorf("worker %d iter %d: marshal input: %w", worker, i, err)
					return
				}
				res, err := h.InvokeHook(ctx, mod, HookCheckoutFee, input, HookOptions{TimeoutMs: 500, MemoryMb: 8})
				if err != nil {
					errCh <- fmt.Errorf("worker %d iter %d: %w", worker, i, err)
					return
				}
				if !res.OK || len(res.Fees) != 1 || res.Fees[0].AmountMinor != wantAmount {
					errCh <- fmt.Errorf("worker %d iter %d: result=%+v want amountMinor=%d", worker, i, res, wantAmount)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

// TestCloseIdempotentAndAfterClose 验证 Module.Close 与 Host.Close 幂等、Close 后拒绝调用/编译、
// Host.Close 会级联关闭已知模块。
func TestCloseIdempotentAndAfterClose(t *testing.T) {
	ctx := context.Background()
	h := NewHost(Options{Logger: discardLogger()})
	mod, err := h.Compile(ctx, readFixture(t, "wasm-fee.wasm"))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if _, err := h.InvokeHook(ctx, mod, HookCheckoutFee, json.RawMessage(`{"subtotalMinor":10000}`), HookOptions{}); err != nil {
		t.Fatalf("InvokeHook before close: %v", err)
	}

	// Module.Close 幂等，Close 后不可再调用
	if err := mod.Close(ctx); err != nil {
		t.Fatalf("mod.Close: %v", err)
	}
	if err := mod.Close(ctx); err != nil {
		t.Fatalf("second mod.Close: %v", err)
	}
	if !mod.Closed() {
		t.Fatal("mod.Closed() = false after Close")
	}
	if _, err := h.InvokeHook(ctx, mod, HookCheckoutFee, nil, HookOptions{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("InvokeHook after module close err = %v, want ErrClosed", err)
	}

	// Host.Close 幂等，Close 后拒绝 Compile/InvokeHook
	if err := h.Close(ctx); err != nil {
		t.Fatalf("h.Close: %v", err)
	}
	if err := h.Close(ctx); err != nil {
		t.Fatalf("second h.Close: %v", err)
	}
	if _, err := h.Compile(ctx, readFixture(t, "wasm-fee.wasm")); !errors.Is(err, ErrClosed) {
		t.Fatalf("Compile after host close err = %v, want ErrClosed", err)
	}
	if _, err := h.InvokeHook(ctx, mod, HookCheckoutFee, nil, HookOptions{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("InvokeHook after host close err = %v, want ErrClosed", err)
	}

	// Host.Close 级联关闭其已知模块
	h2 := NewHost(Options{Logger: discardLogger()})
	mod2, err := h2.Compile(ctx, readFixture(t, "wasm-fee.wasm"))
	if err != nil {
		t.Fatalf("Compile on h2: %v", err)
	}
	if err := h2.Close(ctx); err != nil {
		t.Fatalf("h2.Close: %v", err)
	}
	if !mod2.Closed() {
		t.Fatal("module not closed by host close")
	}
	if err := mod2.Close(ctx); err != nil {
		t.Fatalf("mod2.Close after host close: %v", err)
	}

	// nil 接收者安全
	var nilHost *Host
	if err := nilHost.Close(ctx); err != nil {
		t.Fatalf("nil host Close: %v", err)
	}
	if _, err := nilHost.Compile(ctx, nil); !errors.Is(err, ErrInvalidModule) {
		t.Fatalf("nil host Compile err = %v, want ErrInvalidModule", err)
	}
	var nilMod *Module
	if err := nilMod.Close(ctx); err != nil {
		t.Fatalf("nil module Close: %v", err)
	}
}

// TestCloseWaitsForInFlightInvoke 验证 Module.Close 会等待在途调用结束后再释放 Runtime（不产生竞态/panic）。
func TestCloseWaitsForInFlightInvoke(t *testing.T) {
	ctx := context.Background()
	h := NewHost(Options{Logger: discardLogger()})
	defer func() { _ = h.Close(ctx) }()
	loopMod, err := h.Compile(ctx, readFixture(t, "loop.wasm"))
	if err != nil {
		t.Fatalf("Compile(loop): %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, callErr := h.InvokeHook(ctx, loopMod, HookCheckoutFee, nil, HookOptions{TimeoutMs: 150})
		done <- callErr
	}()
	time.Sleep(30 * time.Millisecond)

	closeStart := time.Now()
	if err := loopMod.Close(ctx); err != nil {
		t.Fatalf("Close during in-flight invoke: %v", err)
	}
	closeElapsed := time.Since(closeStart)
	invokeErr := <-done
	if !errors.Is(invokeErr, ErrTimeout) {
		t.Fatalf("in-flight invoke err = %v, want ErrTimeout", invokeErr)
	}
	if closeElapsed < 50*time.Millisecond {
		t.Fatalf("Close returned after %v, expected to wait for in-flight invoke", closeElapsed)
	}
}
