package sidecar

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testLogger(t *testing.T) *slog.Logger {
	t.Helper()
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// helperCommand returns the argv that re-executes the current test binary as the helper
// sidecar process (GO_WANT_SIDECAR_HELPER=1 is supplied via Spec.Env).
func helperCommand() []string {
	exe := os.Args[0]
	if !filepath.IsAbs(exe) {
		if abs, err := filepath.Abs(exe); err == nil {
			exe = abs
		}
	}
	return []string{exe, "-test.run=^TestHelperSidecarProcess$"}
}

func helperEnv(extra map[string]string) map[string]string {
	env := map[string]string{"GO_WANT_SIDECAR_HELPER": "1"}
	for k, v := range extra {
		env[k] = v
	}
	return env
}

func closeSupervisor(t *testing.T, sup *Supervisor) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := sup.Shutdown(ctx); err != nil {
			t.Errorf("shutdown supervisor: %v", err)
		}
	})
}

func mustStart(t *testing.T, sup *Supervisor, spec Spec) *Instance {
	t.Helper()
	inst, err := sup.Start(context.Background(), spec)
	if err != nil {
		t.Fatalf("start %s: %v", spec.InstallationID, err)
	}
	return inst
}

func waitFor(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", desc)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// parseHelperVersion decodes "helper|<token-digest8>|<tag>|<invocations>".
func parseHelperVersion(t *testing.T, version string) (digest, tag string, invocations int) {
	t.Helper()
	parts := strings.Split(version, "|")
	if len(parts) != 4 || parts[0] != "helper" || len(parts[1]) != 8 {
		t.Fatalf("unexpected helper version %q", version)
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil {
		t.Fatalf("unexpected helper version invocations %q: %v", version, err)
	}
	return parts[1], parts[2], n
}

func readPIDFile(t *testing.T, path string) int {
	t.Helper()
	var pid int
	waitFor(t, time.Second, "pid file "+path, func() bool {
		b, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		n, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || n <= 0 {
			return false
		}
		pid = n
		return true
	})
	return pid
}

func echoHookInput() json.RawMessage { return json.RawMessage(`{"behavior":"echo"}`) }

func hookInput(behavior string) json.RawMessage {
	return json.RawMessage(`{"behavior":"` + behavior + `"}`)
}

func bindable(addr string) bool {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}
