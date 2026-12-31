// spec: UC-EXT-020, UC-EXT-021, UC-EXT-022
package sidecar

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStartHealthyAndHealthRPC(t *testing.T) {
	sup := NewSupervisor(Options{
		Logger:         testLogger(t),
		StartupTimeout: 2 * time.Second,
		HealthInterval: 100 * time.Millisecond,
	})
	closeSupervisor(t, sup)

	spec := Spec{
		InstallationID: "inst-start",
		TenantID:       "tenant-a",
		Command:        helperCommand(),
		Env: helperEnv(map[string]string{
			"HELPER_TAG":    "alpha",
			"HELPER_NOISY":  "1",
			"SIDECAR_ADDR":  "127.0.0.1:1",
			"PORT":          "1",
			"SIDECAR_TOKEN": "attacker-token",
		}),
		WorkDir: t.TempDir(),
		Hooks: map[string]HookPolicy{
			"checkout.fee": {OnFailure: OnFailureUseDefault},
		},
	}

	inst, err := sup.Start(context.Background(), spec)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if got := inst.State(); got != StateHealthy {
		t.Fatalf("state = %s, want healthy", got)
	}
	if inst.InstallationID() != "inst-start" {
		t.Fatalf("installation id = %q", inst.InstallationID())
	}
	if inst.PID() <= 0 {
		t.Fatalf("pid = %d, want > 0", inst.PID())
	}
	if addr := inst.Addr(); !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("addr = %q, want loopback", addr)
	}
	// Defaults normalized into the instance spec.
	if inst.spec.Healthcheck != "/healthz" {
		t.Fatalf("healthcheck = %q, want /healthz", inst.spec.Healthcheck)
	}
	if inst.spec.TimeoutMs != 3000 {
		t.Fatalf("timeoutMs = %d, want 3000", inst.spec.TimeoutMs)
	}
	if inst.spec.MaxConcurrency != 4 {
		t.Fatalf("maxConcurrency = %d, want 4", inst.spec.MaxConcurrency)
	}

	if got, ok := sup.Get("inst-start"); !ok || got != inst {
		t.Fatalf("Get returned (%v, %v), want the started instance", got, ok)
	}
	if list := sup.List(); len(list) != 1 || list[0] != inst {
		t.Fatalf("List = %v entries, want [inst-start]", len(list))
	}

	// Health RPC succeeds and proves the token injected via SIDECAR_TOKEN was accepted by
	// the helper (invalid Bearer/body token would be PERMISSION_DENIED). Spec.Env attempts
	// to override reserved keys were ignored, otherwise the helper would not be reachable.
	health, err := inst.Health(context.Background())
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	if health.Status != "ok" {
		t.Fatalf("health.status = %q, want ok", health.Status)
	}
	digest, tag, invocations := parseHelperVersion(t, health.Version)
	if digest == "" || tag != "alpha" || invocations != 0 {
		t.Fatalf("unexpected helper version %q", health.Version)
	}

	// InvokeHook echo: output/explanation pass through and deadlineMs is clamped to 2000
	// because the default runtime timeout is 3000ms but Sidecar RPC v1 allows 1..2000.
	res, err := inst.InvokeHook(context.Background(), "checkout.fee", json.RawMessage(`{"behavior":"echo","value":{"amount":100}}`))
	if err != nil {
		t.Fatalf("invoke hook: %v", err)
	}
	if res.Fallback {
		t.Fatalf("unexpected fallback result")
	}
	if len(res.Explanation) != 1 || res.Explanation[0].Code != "HELPER_OK" {
		t.Fatalf("explanation = %+v", res.Explanation)
	}
	if res.Duration <= 0 {
		t.Fatalf("duration = %v, want > 0", res.Duration)
	}
	var out struct {
		Hook       string `json:"hook"`
		DeadlineMs int    `json:"deadlineMs"`
		Value      struct {
			Amount int `json:"amount"`
		} `json:"value"`
	}
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatalf("decode hook output %s: %v", res.Output, err)
	}
	if out.Hook != "checkout.fee" || out.DeadlineMs != 2000 || out.Value.Amount != 100 {
		t.Fatalf("unexpected hook output: %+v", out)
	}

	// A second Start for an active installation is rejected.
	if _, err := sup.Start(context.Background(), spec); !errors.Is(err, ErrInstanceExists) {
		t.Fatalf("duplicate start err = %v, want ErrInstanceExists", err)
	}

	// Child stdout/stderr are captured into a bounded (4 KiB) diagnostic buffer.
	waitFor(t, time.Second, "helper stderr captured", func() bool {
		return strings.Contains(inst.Logs(), "ERR-END")
	})
	if logs := inst.Logs(); len(logs) > childLogBufferSize {
		t.Fatalf("captured logs not bounded: %d bytes", len(logs))
	}

	// Invalid specs are rejected before spawning anything.
	badCases := []struct {
		name   string
		mutate func(*Spec)
	}{
		{"missing installation id", func(s *Spec) { s.InstallationID = "" }},
		{"missing command", func(s *Spec) { s.Command = nil }},
		{"relative healthcheck", func(s *Spec) { s.Healthcheck = "healthz" }},
		{"unsupported onFailure", func(s *Spec) {
			s.Hooks = map[string]HookPolicy{"checkout.fee": {OnFailure: "fail"}}
		}},
		{"negative hook timeout", func(s *Spec) {
			s.Hooks = map[string]HookPolicy{"checkout.fee": {TimeoutMs: -1}}
		}},
		{"runtime timeout above maximum", func(s *Spec) { s.TimeoutMs = maxRuntimeTimeoutMs + 1 }},
		{"negative concurrency", func(s *Spec) { s.MaxConcurrency = -1 }},
	}
	for _, c := range badCases {
		bad := spec
		bad.InstallationID = "bad-" + strings.ReplaceAll(c.name, " ", "-")
		bad.Env = nil
		bad.Hooks = nil
		c.mutate(&bad)
		if _, err := sup.Start(context.Background(), bad); !errors.Is(err, ErrInvalidSpec) {
			t.Fatalf("%s: err = %v, want ErrInvalidSpec", c.name, err)
		}
		if _, ok := sup.Get(bad.InstallationID); ok {
			t.Fatalf("%s: invalid spec must not register an instance", c.name)
		}
	}
	if list := sup.List(); len(list) != 1 {
		t.Fatalf("invalid starts changed registry: %d instances", len(list))
	}
}

func TestStartFailureKillsProcessAndRemovesInstance(t *testing.T) {
	ctx := context.Background()

	// 1. Missing binary: cmd.Start fails, no instance registered.
	sup := NewSupervisor(Options{Logger: testLogger(t), StartupTimeout: 500 * time.Millisecond})
	closeSupervisor(t, sup)
	missing := filepath.Join(t.TempDir(), "missing-sidecar-binary")
	if _, err := sup.Start(ctx, Spec{InstallationID: "inst-missing", Command: []string{missing}}); !errors.Is(err, ErrStartFailed) {
		t.Fatalf("missing binary err = %v, want ErrStartFailed", err)
	}
	if _, ok := sup.Get("inst-missing"); ok {
		t.Fatalf("failed start must not be registered")
	}

	// 2. Process exits immediately: failure is detected promptly, process is reaped.
	pidFile := filepath.Join(t.TempDir(), "exit.pid")
	specExit := Spec{
		InstallationID: "inst-exit",
		Command:        helperCommand(),
		Env: helperEnv(map[string]string{
			"HELPER_EXIT_IMMEDIATELY": "1",
			"HELPER_PID_FILE":         pidFile,
		}),
	}
	begin := time.Now()
	if _, err := sup.Start(ctx, specExit); !errors.Is(err, ErrStartFailed) {
		t.Fatalf("early exit err = %v, want ErrStartFailed", err)
	}
	if elapsed := time.Since(begin); elapsed > 2*time.Second {
		t.Fatalf("early exit not detected promptly: %v", elapsed)
	}
	pid := readPIDFile(t, pidFile)
	waitFor(t, 2*time.Second, "early-exit process gone", func() bool { return !processAlive(pid) })
	if _, ok := sup.Get("inst-exit"); ok {
		t.Fatalf("failed start must not be registered")
	}

	// 3. Startup timeout: helper never becomes healthy (Health returns 503); Start fails
	// after StartupTimeout, kills the process and leaves the registry empty.
	supTimeout := NewSupervisor(Options{
		Logger:         testLogger(t),
		StartupTimeout: 200 * time.Millisecond,
		HealthTimeout:  100 * time.Millisecond,
	})
	closeSupervisor(t, supTimeout)
	pidFile2 := filepath.Join(t.TempDir(), "unhealthy.pid")
	begin = time.Now()
	_, err := supTimeout.Start(ctx, Spec{
		InstallationID: "inst-unhealthy",
		Command:        helperCommand(),
		Env: helperEnv(map[string]string{
			"HELPER_UNHEALTHY": "1",
			"HELPER_PID_FILE":  pidFile2,
		}),
	})
	if !errors.Is(err, ErrStartFailed) {
		t.Fatalf("startup timeout err = %v, want ErrStartFailed", err)
	}
	elapsed := time.Since(begin)
	if elapsed < 150*time.Millisecond {
		t.Fatalf("startup timeout fired too early: %v", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("startup timeout fired too late: %v", elapsed)
	}
	pid2 := readPIDFile(t, pidFile2)
	waitFor(t, 2*time.Second, "timed-out startup process gone", func() bool { return !processAlive(pid2) })
	if list := supTimeout.List(); len(list) != 0 {
		t.Fatalf("timed-out start left %d instance(s) registered", len(list))
	}
	if list := sup.List(); len(list) != 0 {
		t.Fatalf("supervisor registry not empty after failures: %d", len(list))
	}
}

func TestInvokeHookSuccessTimeoutAndOnFailure(t *testing.T) {
	sup := NewSupervisor(Options{
		Logger:                  testLogger(t),
		StartupTimeout:          2 * time.Second,
		HealthInterval:          200 * time.Millisecond,
		HealthFailureThreshold:  5,
		CircuitFailureThreshold: 100,
		CircuitCooldown:         time.Second,
	})
	closeSupervisor(t, sup)

	spec := Spec{
		InstallationID: "inst-hooks",
		Command:        helperCommand(),
		Env:            helperEnv(nil),
		TimeoutMs:      120,
		Hooks: map[string]HookPolicy{
			"checkout.fee":   {TimeoutMs: 150, OnFailure: OnFailureUseDefault},
			"payment.filter": {TimeoutMs: 150, OnFailure: OnFailureReject},
			"shipping.rate":  {TimeoutMs: 5000, OnFailure: OnFailureReject},
			"cart.validate":  {OnFailure: OnFailureReject},
		},
	}
	inst := mustStart(t, sup, spec)
	ctx := context.Background()

	decodeOutput := func(t *testing.T, res HookResult) struct {
		Hook       string `json:"hook"`
		DeadlineMs int    `json:"deadlineMs"`
		Value      struct {
			X int `json:"x"`
		} `json:"value"`
	} {
		t.Helper()
		var out struct {
			Hook       string `json:"hook"`
			DeadlineMs int    `json:"deadlineMs"`
			Value      struct {
				X int `json:"x"`
			} `json:"value"`
		}
		if err := json.Unmarshal(res.Output, &out); err != nil {
			t.Fatalf("decode output %s: %v", res.Output, err)
		}
		return out
	}

	// Normal invocation: output/explanation forwarded, declared hook timeout used.
	res, err := inst.InvokeHook(ctx, "payment.filter", json.RawMessage(`{"behavior":"echo","value":{"x":7}}`))
	if err != nil {
		t.Fatalf("echo payment.filter: %v", err)
	}
	if res.Fallback {
		t.Fatalf("echo must not be a fallback")
	}
	if len(res.Explanation) != 1 || res.Explanation[0].Code != "HELPER_OK" {
		t.Fatalf("explanation = %+v", res.Explanation)
	}
	if res.Duration <= 0 {
		t.Fatalf("duration = %v", res.Duration)
	}
	if out := decodeOutput(t, res); out.Hook != "payment.filter" || out.DeadlineMs != 150 || out.Value.X != 7 {
		t.Fatalf("unexpected echo output: %+v", out)
	}

	// Hook without timeoutMs falls back to Spec.TimeoutMs (120ms).
	res, err = inst.InvokeHook(ctx, "cart.validate", json.RawMessage(`{"behavior":"echo"}`))
	if err != nil {
		t.Fatalf("echo cart.validate: %v", err)
	}
	if out := decodeOutput(t, res); out.DeadlineMs != 120 {
		t.Fatalf("cart.validate deadlineMs = %d, want runtime timeout 120", out.DeadlineMs)
	}

	// Hook timeoutMs above 2000 is clamped to the Sidecar RPC v1 maximum.
	res, err = inst.InvokeHook(ctx, "shipping.rate", json.RawMessage(`{"behavior":"echo"}`))
	if err != nil {
		t.Fatalf("echo shipping.rate: %v", err)
	}
	if out := decodeOutput(t, res); out.DeadlineMs != 2000 {
		t.Fatalf("shipping.rate deadlineMs = %d, want clamped 2000", out.DeadlineMs)
	}

	// Timeout with onFailure=use_default -> Fallback result and nil error.
	begin := time.Now()
	res, err = inst.InvokeHook(ctx, "checkout.fee", json.RawMessage(`{"behavior":"sleep","delayMs":700}`))
	elapsed := time.Since(begin)
	if err != nil || !res.Fallback {
		t.Fatalf("timeout use_default: fallback=%v err=%v", res.Fallback, err)
	}
	if res.Output != nil || res.Explanation != nil {
		t.Fatalf("fallback result must not carry extension output")
	}
	if elapsed < 140*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("timeout use_default elapsed = %v, want about 150ms", elapsed)
	}
	if res.Duration < 140*time.Millisecond {
		t.Fatalf("fallback duration = %v, want >= 140ms", res.Duration)
	}

	// Timeout with onFailure=reject -> classified timeout error.
	begin = time.Now()
	res, err = inst.InvokeHook(ctx, "payment.filter", json.RawMessage(`{"behavior":"sleep","delayMs":700}`))
	elapsed = time.Since(begin)
	if err == nil {
		t.Fatalf("timeout reject must return an error")
	}
	if !errors.Is(err, ErrTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout reject err = %v, want ErrTimeout and context.DeadlineExceeded", err)
	}
	if res.Fallback {
		t.Fatalf("reject timeout must not set Fallback")
	}
	if elapsed < 140*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("timeout reject elapsed = %v, want about 150ms", elapsed)
	}

	// PERMISSION_DENIED maps to ErrPermissionDenied and maps to *RPCError.
	_, err = inst.InvokeHook(ctx, "payment.filter", json.RawMessage(`{"behavior":"permission"}`))
	if !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("permission err = %v, want ErrPermissionDenied", err)
	}
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != "PERMISSION_DENIED" {
		t.Fatalf("permission err does not wrap RPCError PERMISSION_DENIED: %v", err)
	}
	res, err = inst.InvokeHook(ctx, "checkout.fee", json.RawMessage(`{"behavior":"permission"}`))
	if err != nil || !res.Fallback {
		t.Fatalf("permission use_default: fallback=%v err=%v", res.Fallback, err)
	}

	// 5xx RPC error maps to RPCError INTERNAL.
	_, err = inst.InvokeHook(ctx, "payment.filter", json.RawMessage(`{"behavior":"error500"}`))
	if err == nil {
		t.Fatalf("error500 must fail")
	}
	var rpcErr500 *RPCError
	if !errors.As(err, &rpcErr500) || rpcErr500.Code != "INTERNAL" || rpcErr500.Status != 500 {
		t.Fatalf("error500 err = %v, want RPCError INTERNAL/500", err)
	}
	res, err = inst.InvokeHook(ctx, "checkout.fee", json.RawMessage(`{"behavior":"error500"}`))
	if err != nil || !res.Fallback {
		t.Fatalf("error500 use_default: fallback=%v err=%v", res.Fallback, err)
	}

	// Malformed JSON response -> protocol failure mapped to ErrUnavailable.
	_, err = inst.InvokeHook(ctx, "payment.filter", json.RawMessage(`{"behavior":"badjson"}`))
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("badjson err = %v, want ErrUnavailable", err)
	}

	// Undeclared hook is rejected before any RPC.
	if _, err := inst.InvokeHook(ctx, "unknown.hook", json.RawMessage(`{}`)); !errors.Is(err, ErrHookNotDeclared) {
		t.Fatalf("undeclared hook err = %v, want ErrHookNotDeclared", err)
	}
	// Invalid JSON input is rejected before any RPC.
	if _, err := inst.InvokeHook(ctx, "payment.filter", json.RawMessage(`{bad`)); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("invalid input err = %v, want ErrInvalidArgument", err)
	}
}

func TestDeliverEventSemantics(t *testing.T) {
	sup := NewSupervisor(Options{
		Logger:                  testLogger(t),
		StartupTimeout:          2 * time.Second,
		HealthInterval:          200 * time.Millisecond,
		CircuitFailureThreshold: 100,
	})
	closeSupervisor(t, sup)

	inst := mustStart(t, sup, Spec{
		InstallationID: "inst-events",
		Command:        helperCommand(),
		Env:            helperEnv(nil),
		TimeoutMs:      200,
	})
	ctx := context.Background()

	// Accepted event.
	if err := inst.DeliverEvent(ctx, "delivery-1", EventEnvelope{ID: "evt-1", Type: "helper.accept", Data: json.RawMessage(`{}`)}); err != nil {
		t.Fatalf("deliver accepted event: %v", err)
	}
	// accepted=false -> ErrEventRejected.
	err := inst.DeliverEvent(ctx, "delivery-2", EventEnvelope{ID: "evt-2", Type: "helper.reject"})
	if !errors.Is(err, ErrEventRejected) {
		t.Fatalf("rejected event err = %v, want ErrEventRejected", err)
	}
	// RPC 5xx surfaces as RPCError.
	err = inst.DeliverEvent(ctx, "delivery-3", EventEnvelope{ID: "evt-3", Type: "helper.error"})
	var rpcErr *RPCError
	if err == nil || !errors.As(err, &rpcErr) || rpcErr.Code != "INTERNAL" {
		t.Fatalf("event 5xx err = %v, want RPCError INTERNAL", err)
	}
	// Slow event exceeds Spec.TimeoutMs (200ms) -> ErrTimeout.
	begin := time.Now()
	err = inst.DeliverEvent(ctx, "delivery-4", EventEnvelope{ID: "evt-4", Type: "helper.sleep", Data: json.RawMessage(`{"delayMs":700}`)})
	elapsed := time.Since(begin)
	if !errors.Is(err, ErrTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slow event err = %v, want ErrTimeout", err)
	}
	if elapsed < 180*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("slow event elapsed = %v, want about 200ms", elapsed)
	}
	// Missing deliveryId / event.id -> ErrInvalidArgument.
	if err := inst.DeliverEvent(ctx, "", EventEnvelope{ID: "evt-5"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("missing deliveryId err = %v, want ErrInvalidArgument", err)
	}
	if err := inst.DeliverEvent(ctx, "delivery-6", EventEnvelope{}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("missing event id err = %v, want ErrInvalidArgument", err)
	}
}

func TestInvokeHookConcurrencyLimit(t *testing.T) {
	sup := NewSupervisor(Options{
		Logger:                  testLogger(t),
		StartupTimeout:          2 * time.Second,
		HealthInterval:          200 * time.Millisecond,
		CircuitFailureThreshold: 100,
	})
	closeSupervisor(t, sup)

	inst := mustStart(t, sup, Spec{
		InstallationID: "inst-concurrency",
		Command:        helperCommand(),
		Env:            helperEnv(nil),
		MaxConcurrency: 1,
		TimeoutMs:      800,
		Hooks: map[string]HookPolicy{
			"checkout.fee": {TimeoutMs: 800, OnFailure: OnFailureUseDefault},
		},
	})
	if inst.spec.MaxConcurrency != 1 {
		t.Fatalf("maxConcurrency = %d, want 1", inst.spec.MaxConcurrency)
	}

	type outcome struct {
		res HookResult
		err error
	}
	firstCh := make(chan outcome, 1)
	go func() {
		res, err := inst.InvokeHook(context.Background(), "checkout.fee", json.RawMessage(`{"behavior":"sleep","delayMs":300}`))
		firstCh <- outcome{res: res, err: err}
	}()
	waitFor(t, time.Second, "first call to occupy the concurrency slot", func() bool {
		return len(inst.sem) == 1
	})

	// Second concurrent call is rejected immediately with ErrBusy; onFailure=use_default is
	// NOT applied to the concurrency gate.
	begin := time.Now()
	res2, err2 := inst.InvokeHook(context.Background(), "checkout.fee", echoHookInput())
	elapsed := time.Since(begin)
	if !errors.Is(err2, ErrBusy) || !errors.Is(err2, ErrConcurrencyLimit) {
		t.Fatalf("second call err = %v, want ErrBusy/ErrConcurrencyLimit", err2)
	}
	if res2.Fallback {
		t.Fatalf("ErrBusy must not fall back to default")
	}
	if elapsed > 250*time.Millisecond {
		t.Fatalf("ErrBusy rejection not immediate: %v", elapsed)
	}

	first := <-firstCh
	if first.err != nil {
		t.Fatalf("first call failed: %v", first.err)
	}
	if first.res.Fallback {
		t.Fatalf("first call unexpectedly fell back")
	}
	var out struct {
		InFlight    int `json:"inFlight"`
		MaxInFlight int `json:"maxInFlight"`
	}
	if err := json.Unmarshal(first.res.Output, &out); err != nil {
		t.Fatalf("decode first output %s: %v", first.res.Output, err)
	}
	if out.InFlight != 1 || out.MaxInFlight != 1 {
		t.Fatalf("helper observed concurrency inFlight=%d maxInFlight=%d, want 1/1", out.InFlight, out.MaxInFlight)
	}
	waitFor(t, time.Second, "semaphore released", func() bool { return len(inst.sem) == 0 })

	res3, err3 := inst.InvokeHook(context.Background(), "checkout.fee", echoHookInput())
	if err3 != nil || res3.Fallback {
		t.Fatalf("call after release: fallback=%v err=%v", res3.Fallback, err3)
	}
}

func TestSpecEnvReservedKeysCannotHijackToken(t *testing.T) {
	// Guarded by TestStartHealthyAndHealthRPC through reserved env overrides; this test
	// additionally checks buildChildEnv directly for deterministic precedence.
	env := buildChildEnv(map[string]string{
		"SIDECAR_ADDR":  "127.0.0.1:1",
		"PORT":          "1",
		"SIDECAR_TOKEN": "attacker",
		"HELPER_TAG":    "beta",
	}, "127.0.0.1:4567", 4567, "secret-token")
	seen := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		seen[k] = v
	}
	if seen["SIDECAR_ADDR"] != "127.0.0.1:4567" || seen["PORT"] != "4567" || seen["SIDECAR_TOKEN"] != "secret-token" {
		t.Fatalf("reserved env overridden: addr=%q port=%q token=%q", seen["SIDECAR_ADDR"], seen["PORT"], seen["SIDECAR_TOKEN"])
	}
	if seen["HELPER_TAG"] != "beta" {
		t.Fatalf("extra env not merged: %q", seen["HELPER_TAG"])
	}
}
