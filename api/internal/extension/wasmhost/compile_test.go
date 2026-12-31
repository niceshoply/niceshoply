// spec: UC-EXT-041

package wasmhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestCompileAcceptsValidModules 验证合法模块可编译并暴露 ABI 元数据；手工构造的最小合法模块也可通过。
func TestCompileAcceptsValidModules(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)
	fixtures := []string{
		"wasm-fee.wasm", "loop.wasm", "trap.wasm", "proc-exit.wasm", "big-output.wasm",
		"mem-bomb.wasm", "mem-large.wasm", "env-probe.wasm", "counter.wasm",
		"bad-output.wasm", "missing-output.wasm", "bad-pointer.wasm", "alloc-fail.wasm",
	}
	for _, name := range fixtures {
		data := readFixture(t, name)
		mod, err := h.Compile(ctx, data)
		if err != nil {
			t.Fatalf("Compile(%s) err = %v", name, err)
		}
		sum := sha256.Sum256(data)
		if mod.SHA256() != hex.EncodeToString(sum[:]) {
			t.Fatalf("Compile(%s).SHA256() = %s, want %s", name, mod.SHA256(), hex.EncodeToString(sum[:]))
		}
		if mod.Size() != len(data) || mod.MinMemoryPages() == 0 || mod.Closed() {
			t.Fatalf("Compile(%s) metadata = size %d minPages %d closed %v", name, mod.Size(), mod.MinMemoryPages(), mod.Closed())
		}
		if err := mod.Close(ctx); err != nil {
			t.Fatalf("Close(%s): %v", name, err)
		}
	}

	// 手工构造的最小合法模块（17 页内存 + 正确签名 alloc/dealloc/invoke）
	manual, err := h.Compile(ctx, buildTestWasm(true, 17))
	if err != nil {
		t.Fatalf("Compile(manual minimal module) err = %v", err)
	}
	if manual.MinMemoryPages() != 17 {
		t.Fatalf("manual module MinMemoryPages() = %d, want 17", manual.MinMemoryPages())
	}
	_ = manual.Close(ctx)
}

// TestCompileRejectsInvalidModules 验证非法二进制、缺导出、缺 memory、签名不符与超大模块均返回 ErrInvalidModule。
func TestCompileRejectsInvalidModules(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)
	valid := readFixture(t, "wasm-fee.wasm")

	cases := []struct {
		name     string
		wasm     []byte
		contains string
	}{
		{"empty", nil, "empty"},
		{"garbage", []byte("not a wasm binary"), "invalid module"},
		{"truncated", valid[:64], "invalid module"},
		{"missing export invoke", readFixture(t, "missing-export.wasm"), "invoke"},
		{"wrong signature", readFixture(t, "bad-signature.wasm"), "signature"},
		{"missing memory export", buildTestWasm(false, 0), "memory"},
		{"module too large", make([]byte, MaxModuleBytes+1), "limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mod, err := h.Compile(ctx, tc.wasm)
			if err == nil {
				_ = mod.Close(ctx)
				t.Fatalf("Compile() succeeded, want ErrInvalidModule")
			}
			if mod != nil {
				t.Fatalf("Compile() module = %+v, want nil", mod)
			}
			if !errors.Is(err, ErrInvalidModule) {
				t.Fatalf("err = %v, want ErrInvalidModule", err)
			}
			if !strings.Contains(err.Error(), tc.contains) {
				t.Fatalf("err = %q, want substring %q", err, tc.contains)
			}
		})
	}
}

// TestCompileRejectsDeniedImports 验证白名单之外的导入（WASI 时钟/随机/文件打开、未知模块函数、导入内存）
// 在 Compile 阶段即被拒绝，错误信息列出被拒导入名。
func TestCompileRejectsDeniedImports(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)
	cases := []struct {
		fixture string
		denied  []string
	}{
		{"import-clock.wasm", []string{"wasi_snapshot_preview1.clock_time_get", "wasi_snapshot_preview1.random_get"}},
		{"import-path-open.wasm", []string{"wasi_snapshot_preview1.path_open"}},
		{"import-env-missing.wasm", []string{"env.missing"}},
		{"import-memory.wasm", []string{"env.memory"}},
	}
	for _, tc := range cases {
		t.Run(tc.fixture, func(t *testing.T) {
			mod, err := h.Compile(ctx, readFixture(t, tc.fixture))
			if err == nil {
				_ = mod.Close(ctx)
				t.Fatalf("Compile(%s) succeeded, want ErrImportDenied", tc.fixture)
			}
			if !errors.Is(err, ErrImportDenied) {
				t.Fatalf("Compile(%s) err = %v, want ErrImportDenied", tc.fixture, err)
			}
			for _, name := range tc.denied {
				if !strings.Contains(err.Error(), name) {
					t.Fatalf("Compile(%s) err = %q, want denied import %q listed", tc.fixture, err, name)
				}
			}
		})
	}

	// 仅导入白名单函数的 wasm-fee（4 个导入）与环境探针（6 个导入）均可通过。
	for _, name := range []string{"wasm-fee.wasm", "env-probe.wasm"} {
		mod, err := h.Compile(ctx, readFixture(t, name))
		if err != nil {
			t.Fatalf("Compile(%s) err = %v, want success (whitelisted imports)", name, err)
		}
		_ = mod.Close(ctx)
	}
}

// TestEnvProbeNoEnvironmentOrArgs 验证 WASI 桩不暴露任何环境变量/参数：guest 内 std::env::var("PATH") 为空、
// env/args 数量为 0；fd_write 桩丢弃 stdout 输出并返回成功（不触碰真实终端）。
func TestEnvProbeNoEnvironmentOrArgs(t *testing.T) {
	ctx := context.Background()
	h := newTestHost(t)
	mod := compileFixture(t, h, "env-probe.wasm")
	res, err := h.InvokeHook(ctx, mod, HookCheckoutFee, json.RawMessage(`{}`), HookOptions{})
	if err != nil {
		t.Fatalf("InvokeHook(env-probe): %v", err)
	}
	if !res.OK {
		t.Fatalf("env-probe result = %+v, want OK", res)
	}
	var out struct {
		HasPath  bool `json:"hasPath"`
		EnvCount int  `json:"envCount"`
		ArgCount int  `json:"argCount"`
		WriteOK  bool `json:"writeOk"`
	}
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatalf("unmarshal env-probe output %q: %v", res.Output, err)
	}
	if out.HasPath || out.EnvCount != 0 || out.ArgCount != 0 {
		t.Fatalf("guest observed environment/args: %+v, want none", out)
	}
	if !out.WriteOK {
		t.Fatalf("fd_write stub should discard stdout and report success: %+v", out)
	}
}
