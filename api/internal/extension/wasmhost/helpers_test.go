package wasmhost

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// discardLogger 返回丢弃全部输出的 logger，避免测试输出噪音。
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// readFixture 读取 testdata 下的 wasm 夹具。
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

// newTestHost 创建测试用 Host，并在测试结束时幂等关闭。
func newTestHost(t *testing.T) *Host {
	t.Helper()
	h := NewHost(Options{Logger: discardLogger()})
	t.Cleanup(func() {
		if err := h.Close(context.Background()); err != nil {
			t.Errorf("close host: %v", err)
		}
	})
	return h
}

// compileFixture 读取并编译 testdata 夹具，注册清理函数。
func compileFixture(t *testing.T, h *Host, name string) *Module {
	t.Helper()
	mod, err := h.Compile(context.Background(), readFixture(t, name))
	if err != nil {
		t.Fatalf("Compile(%s): %v", name, err)
	}
	t.Cleanup(func() {
		if err := mod.Close(context.Background()); err != nil {
			t.Errorf("close module %s: %v", name, err)
		}
	})
	return mod
}
