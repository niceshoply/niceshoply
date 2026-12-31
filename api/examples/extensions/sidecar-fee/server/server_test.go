// spec: UC-EXT-046, UC-EXT-047, UC-EXT-048

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "sidecar-test-token-0123456789abcdef"

func discardLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

func newTestServer(t *testing.T, mutate func(*Config)) *Server {
	t.Helper()
	cfg := Config{Token: testToken, Logger: discardLogger(), ShutdownDelay: 5 * time.Millisecond}
	if mutate != nil {
		mutate(&cfg)
	}
	return NewServer(cfg)
}

func rpcRequest(t *testing.T, method, bearer string, body any) *http.Request {
	t.Helper()
	var rd io.Reader
	if body != nil {
		switch v := body.(type) {
		case []byte:
			rd = bytes.NewReader(v)
		case string:
			rd = strings.NewReader(v)
		default:
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("marshal rpc body: %v", err)
			}
			rd = bytes.NewReader(b)
		}
	}
	req := httptest.NewRequest(http.MethodPost, RPCPathPrefix+method, rd)
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return req
}

func call(t *testing.T, h http.Handler, req *http.Request) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func invokeBody(hook string, token string, deadlineMs int, input map[string]any) map[string]any {
	return map[string]any{
		"hook":         hook,
		"invocationId": "inv-test-0001",
		"deadlineMs":   deadlineMs,
		"token":        token,
		"input":        input,
	}
}

// UC：Health 返回 SERVING + 版本；Bearer 缺失/错误返回 401 UNAUTHENTICATED；/healthz 诊断路径可用。
func TestRPCHealthAndAuth(t *testing.T) {
	s := newTestServer(t, nil)

	rec, out := call(t, s, rpcRequest(t, MethodHealth, testToken, map[string]any{}))
	if rec.Code != http.StatusOK {
		t.Fatalf("Health status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if out["status"] != "SERVING" || out["version"] != "example-sidecar-fee/1.0.0" {
		t.Fatalf("unexpected Health response: %v", out)
	}

	for _, tc := range []struct {
		name   string
		bearer string
	}{
		{"missing_bearer", ""},
		{"wrong_bearer", "wrong-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, out := call(t, s, rpcRequest(t, MethodHealth, tc.bearer, map[string]any{}))
			if rec.Code != http.StatusUnauthorized || out["code"] != "UNAUTHENTICATED" {
				t.Fatalf("status=%d body=%v, want 401 UNAUTHENTICATED", rec.Code, out)
			}
		})
	}

	// 未配置服务端令牌时拒绝任何请求。
	empty := newTestServer(t, func(c *Config) { c.Token = "" })
	rec, _ = call(t, empty, rpcRequest(t, MethodHealth, testToken, map[string]any{}))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("empty configured token: status = %d, want 401", rec.Code)
	}

	// GET /healthz（Manifest healthcheck 诊断路径）
	req := httptest.NewRequest(http.MethodGet, HealthzPath, nil)
	rec, out = call(t, s, req)
	if rec.Code != http.StatusOK || out["status"] != "ok" {
		t.Fatalf("GET /healthz = %d %v, want 200 status ok", rec.Code, out)
	}
	rec, _ = call(t, s, httptest.NewRequest(http.MethodPost, HealthzPath, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /healthz status = %d, want 405", rec.Code)
	}
}

// UC：checkout.fee 规则（<5000 收 200，>=5000 收 0）、未知 hook / 非法输入 / 错误令牌的 400/401 映射。
func TestRPCInvokeHookCheckoutFee(t *testing.T) {
	s := newTestServer(t, nil)

	for _, tc := range []struct {
		name       string
		subtotal   int64
		wantAmount int64
		wantExps   int
	}{
		{"small_4000", 4000, 200, 1},
		{"boundary_4999", 4999, 200, 1},
		{"boundary_5000", 5000, 0, 0},
		{"large_10000", 10000, 0, 0},
		{"zero", 0, 200, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := rpcRequest(t, MethodInvokeHook, testToken, invokeBody(HookCheckoutFee, testToken, 200, map[string]any{"subtotalMinor": tc.subtotal}))
			rec, out := call(t, s, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("InvokeHook status = %d, want 200; body=%s", rec.Code, rec.Body.String())
			}
			output, _ := out["output"].(map[string]any)
			fees, _ := output["fees"].([]any)
			if len(fees) != 1 {
				t.Fatalf("fees = %v, want exactly 1 fee entry", output["fees"])
			}
			fee, _ := fees[0].(map[string]any)
			if fee["code"] != "example-sidecar-fee" || fee["label"] != "Small order fee" || fee["amountMinor"] != float64(tc.wantAmount) {
				t.Fatalf("unexpected fee entry: %v", fee)
			}
			exps, ok := out["explanation"].([]any)
			if !ok {
				t.Fatalf("explanation must be a JSON array, got %T: %v", out["explanation"], out["explanation"])
			}
			if len(exps) != tc.wantExps {
				t.Fatalf("explanation len = %d, want %d: %v", len(exps), tc.wantExps, exps)
			}
			if tc.wantExps == 1 {
				exp, _ := exps[0].(map[string]any)
				if exp["code"] != "SMALL_ORDER" || exp["message"] != "subtotal < 5000 minor units" {
					t.Fatalf("unexpected explanation: %v", exp)
				}
			}
		})
	}

	t.Run("unknown_hook", func(t *testing.T) {
		req := rpcRequest(t, MethodInvokeHook, testToken, invokeBody("discount.calculate", testToken, 200, map[string]any{"subtotalMinor": 4000}))
		rec, out := call(t, s, req)
		if rec.Code != http.StatusBadRequest || out["code"] != "INVALID_ARGUMENT" {
			t.Fatalf("unknown hook: status=%d body=%v, want 400 INVALID_ARGUMENT", rec.Code, out)
		}
	})
	t.Run("invalid_input", func(t *testing.T) {
		for name, input := range map[string]map[string]any{
			"missing":      {},
			"string_value": {"subtotalMinor": "4000"},
			"negative":     {"subtotalMinor": -1},
		} {
			req := rpcRequest(t, MethodInvokeHook, testToken, invokeBody(HookCheckoutFee, testToken, 200, input))
			rec, out := call(t, s, req)
			if rec.Code != http.StatusBadRequest || out["code"] != "INVALID_ARGUMENT" {
				t.Fatalf("%s: status=%d body=%v, want 400 INVALID_ARGUMENT", name, rec.Code, out)
			}
		}
	})
	t.Run("bad_deadline", func(t *testing.T) {
		for _, d := range []int{0, 2001} {
			req := rpcRequest(t, MethodInvokeHook, testToken, invokeBody(HookCheckoutFee, testToken, d, map[string]any{"subtotalMinor": 4000}))
			rec, out := call(t, s, req)
			if rec.Code != http.StatusBadRequest || out["code"] != "INVALID_ARGUMENT" {
				t.Fatalf("deadlineMs=%d: status=%d body=%v, want 400 INVALID_ARGUMENT", d, rec.Code, out)
			}
		}
	})
	t.Run("body_token_mismatch", func(t *testing.T) {
		req := rpcRequest(t, MethodInvokeHook, testToken, invokeBody(HookCheckoutFee, "wrong-body-token", 200, map[string]any{"subtotalMinor": 4000}))
		rec, out := call(t, s, req)
		if rec.Code != http.StatusUnauthorized || out["code"] != "UNAUTHENTICATED" {
			t.Fatalf("wrong body token: status=%d body=%v, want 401 UNAUTHENTICATED", rec.Code, out)
		}
	})
	t.Run("missing_bearer", func(t *testing.T) {
		req := rpcRequest(t, MethodInvokeHook, "", invokeBody(HookCheckoutFee, testToken, 200, map[string]any{"subtotalMinor": 4000}))
		rec, out := call(t, s, req)
		if rec.Code != http.StatusUnauthorized || out["code"] != "UNAUTHENTICATED" {
			t.Fatalf("missing bearer: status=%d body=%v, want 401 UNAUTHENTICATED", rec.Code, out)
		}
	})
	t.Run("invalid_json", func(t *testing.T) {
		req := rpcRequest(t, MethodInvokeHook, testToken, "{not-json")
		rec, out := call(t, s, req)
		if rec.Code != http.StatusBadRequest || out["code"] != "INVALID_ARGUMENT" {
			t.Fatalf("invalid json: status=%d body=%v, want 400 INVALID_ARGUMENT", rec.Code, out)
		}
	})
}

// UC：DeliverEvent 返回 accepted=true 并校验令牌/必填字段；Shutdown 返回 accepted=true 后异步退出。
func TestRPCDeliverEventAndShutdown(t *testing.T) {
	exitCh := make(chan int, 1)
	s := newTestServer(t, func(c *Config) {
		c.ShutdownDelay = 5 * time.Millisecond
		c.Exit = func(code int) { exitCh <- code }
	})

	eventBody := map[string]any{
		"deliveryId": "dlv-1",
		"token":      testToken,
		"event": map[string]any{
			"id": "evt-1", "type": "order.paid", "source": "niceshoply", "time": time.Now().UTC().Format(time.RFC3339),
			"subject": "order/ord-1", "data_version": 1, "tenant_id": "tenant-1",
			"data": map[string]any{"order_id": "ord-1"},
		},
	}
	rec, out := call(t, s, rpcRequest(t, MethodDeliverEvent, testToken, eventBody))
	if rec.Code != http.StatusOK || out["accepted"] != true {
		t.Fatalf("DeliverEvent = %d %v, want 200 accepted=true", rec.Code, out)
	}

	// 非法参数 / 错误令牌
	bad := map[string]any{"deliveryId": "", "token": testToken, "event": map[string]any{"id": "evt-1"}}
	rec, out = call(t, s, rpcRequest(t, MethodDeliverEvent, testToken, bad))
	if rec.Code != http.StatusBadRequest || out["code"] != "INVALID_ARGUMENT" {
		t.Fatalf("DeliverEvent missing fields = %d %v, want 400 INVALID_ARGUMENT", rec.Code, out)
	}
	wrongToken := map[string]any{"deliveryId": "dlv-2", "token": "wrong", "event": map[string]any{"id": "evt-2"}}
	rec, out = call(t, s, rpcRequest(t, MethodDeliverEvent, testToken, wrongToken))
	if rec.Code != http.StatusUnauthorized || out["code"] != "UNAUTHENTICATED" {
		t.Fatalf("DeliverEvent wrong token = %d %v, want 401 UNAUTHENTICATED", rec.Code, out)
	}

	// Shutdown 错误 Bearer → 401，不触发退出
	rec, out = call(t, s, rpcRequest(t, MethodShutdown, "wrong-token", map[string]any{}))
	if rec.Code != http.StatusUnauthorized || out["code"] != "UNAUTHENTICATED" {
		t.Fatalf("Shutdown wrong bearer = %d %v, want 401 UNAUTHENTICATED", rec.Code, out)
	}
	select {
	case code := <-exitCh:
		t.Fatalf("unauthorized shutdown must not exit, got code %d", code)
	case <-time.After(30 * time.Millisecond):
	}

	// Shutdown 正确 Bearer（请求体无 token 字段）→ 200 accepted 并异步退出码 0
	rec, out = call(t, s, rpcRequest(t, MethodShutdown, testToken, map[string]any{}))
	if rec.Code != http.StatusOK || out["accepted"] != true {
		t.Fatalf("Shutdown = %d %v, want 200 accepted=true", rec.Code, out)
	}
	select {
	case code := <-exitCh:
		if code != 0 {
			t.Fatalf("Shutdown exit code = %d, want 0", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown did not trigger exit")
	}
}

// UC：故障注入 env（hang 超时语义 / crash-on-invoke / bad-token）、未知方法与并发安全。
func TestFaultInjectionEnv(t *testing.T) {
	t.Run("hang", func(t *testing.T) {
		s := newTestServer(t, func(c *Config) {
			c.Fault = FaultHang
			c.HangDelay = 120 * time.Millisecond
		})
		start := time.Now()
		rec, out := call(t, s, rpcRequest(t, MethodInvokeHook, testToken, invokeBody(HookCheckoutFee, testToken, 200, map[string]any{"subtotalMinor": 4000})))
		elapsed := time.Since(start)
		if rec.Code != http.StatusOK {
			t.Fatalf("hang after delay status = %d, want 200", rec.Code)
		}
		if elapsed < 100*time.Millisecond {
			t.Fatalf("hang returned too early: %v", elapsed)
		}
		if output, _ := out["output"].(map[string]any); output == nil {
			t.Fatalf("hang response missing output: %v", out)
		}

		// 调用方取消（例如 Supervisor 超时）时立即返回，不等待完整 HangDelay。
		slow := newTestServer(t, func(c *Config) {
			c.Fault = FaultHang
			c.HangDelay = 5 * time.Second
		})
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		req := rpcRequest(t, MethodInvokeHook, testToken, invokeBody(HookCheckoutFee, testToken, 200, map[string]any{"subtotalMinor": 4000})).WithContext(ctx)
		start = time.Now()
		rec = httptest.NewRecorder()
		slow.ServeHTTP(rec, req)
		if elapsed = time.Since(start); elapsed > time.Second {
			t.Fatalf("cancelled hang request took %v, want prompt abort", elapsed)
		}
	})

	t.Run("crash_on_invoke", func(t *testing.T) {
		exitCh := make(chan int, 2)
		s := newTestServer(t, func(c *Config) {
			c.Fault = FaultCrashOnInvoke
			c.Exit = func(code int) { exitCh <- code }
		})
		req := func() *http.Request {
			return rpcRequest(t, MethodInvokeHook, testToken, invokeBody(HookCheckoutFee, testToken, 200, map[string]any{"subtotalMinor": 4000}))
		}
		rec, out := call(t, s, req())
		if rec.Code != http.StatusInternalServerError || out["code"] != "INTERNAL" {
			t.Fatalf("crash-on-invoke status=%d body=%v, want 500 INTERNAL (simulated)", rec.Code, out)
		}
		select {
		case code := <-exitCh:
			if code != 2 {
				t.Fatalf("crash-on-invoke exit code = %d, want 2", code)
			}
		case <-time.After(time.Second):
			t.Fatal("crash-on-invoke did not call Exit(2)")
		}
		// 仅首次触发退出（真实进程中 os.Exit 不会返回）。
		_, _ = call(t, s, req())
		select {
		case code := <-exitCh:
			t.Fatalf("crash-on-invoke must exit only once, got code %d", code)
		default:
		}
	})

	t.Run("bad_token_accepts_any", func(t *testing.T) {
		s := newTestServer(t, func(c *Config) { c.Fault = FaultBadToken })
		rec, _ := call(t, s, rpcRequest(t, MethodHealth, "arbitrary-bearer", map[string]any{}))
		if rec.Code != http.StatusOK {
			t.Fatalf("bad-token Health status = %d, want 200", rec.Code)
		}
		rec, out := call(t, s, rpcRequest(t, MethodInvokeHook, "arbitrary-bearer", invokeBody(HookCheckoutFee, "arbitrary-body-token", 200, map[string]any{"subtotalMinor": 4000})))
		if rec.Code != http.StatusOK || out["output"] == nil {
			t.Fatalf("bad-token InvokeHook = %d %v, want 200 with output", rec.Code, out)
		}
	})

	t.Run("routing_errors", func(t *testing.T) {
		s := newTestServer(t, nil)
		rec, out := call(t, s, rpcRequest(t, "NoSuchMethod", testToken, map[string]any{}))
		if rec.Code != http.StatusNotFound || out["code"] != "NOT_FOUND" {
			t.Fatalf("unknown method = %d %v, want 404 NOT_FOUND", rec.Code, out)
		}
		rec, out = call(t, s, httptest.NewRequest(http.MethodGet, RPCPathPrefix+MethodHealth, nil))
		if rec.Code != http.StatusMethodNotAllowed || out["code"] != "INVALID_ARGUMENT" {
			t.Fatalf("GET RPC = %d %v, want 405 INVALID_ARGUMENT", rec.Code, out)
		}
	})

	t.Run("concurrent_calls", func(t *testing.T) {
		s := newTestServer(t, nil)
		const workers = 16
		codes := make([]int, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				rec, _ := call(t, s, rpcRequest(t, MethodInvokeHook, testToken, invokeBody(HookCheckoutFee, testToken, 200, map[string]any{"subtotalMinor": 4000 + i})))
				codes[i] = rec.Code
			}(i)
		}
		wg.Wait()
		for i, code := range codes {
			if code != http.StatusOK {
				t.Fatalf("worker %d status = %d, want 200", i, code)
			}
		}
	})
}
