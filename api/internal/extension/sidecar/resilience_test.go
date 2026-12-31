// spec: UC-EXT-023, UC-EXT-024
package sidecar

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCrashIsolationAutoRestartAndFailedState(t *testing.T) {
	sup := NewSupervisor(Options{
		Logger:                  testLogger(t),
		StartupTimeout:          2 * time.Second,
		HealthInterval:          150 * time.Millisecond,
		HealthFailureThreshold:  5,
		MaxRestarts:             1,
		RestartBackoff:          30 * time.Millisecond,
		RestartBackoffMax:       100 * time.Millisecond,
		CircuitFailureThreshold: 100,
	})
	closeSupervisor(t, sup)

	spec := Spec{
		InstallationID: "inst-crash",
		Command:        helperCommand(),
		Env:            helperEnv(map[string]string{"HELPER_TAG": "crash"}),
		TimeoutMs:      500,
		Hooks: map[string]HookPolicy{
			"payment.filter": {TimeoutMs: 500, OnFailure: OnFailureReject},
			"checkout.fee":   {TimeoutMs: 500, OnFailure: OnFailureUseDefault},
		},
	}
	inst := mustStart(t, sup, spec)
	ctx := context.Background()

	if res, err := inst.InvokeHook(ctx, "payment.filter", echoHookInput()); err != nil || res.Fallback {
		t.Fatalf("initial echo: fallback=%v err=%v", res.Fallback, err)
	}
	h1, err := inst.Health(ctx)
	if err != nil {
		t.Fatalf("initial health: %v", err)
	}
	digest1, _, _ := parseHelperVersion(t, h1.Version)
	pid1 := inst.PID()
	addr1 := inst.Addr()
	if pid1 <= 0 || addr1 == "" {
		t.Fatalf("initial pid/addr = %d/%q", pid1, addr1)
	}

	// A crashing hook request kills the helper process; the supervisor (main process) is
	// unaffected and the call fails with a classified error.
	_, err = inst.InvokeHook(ctx, "payment.filter", hookInput("crash"))
	if err == nil {
		t.Fatalf("crash hook must return an error")
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("crash hook err = %v, want transport failure mapped to ErrUnavailable", err)
	}

	// Automatic restart: new PID (and fresh token), healthy again, calls succeed.
	waitFor(t, 4*time.Second, "instance restarted and healthy with a new PID", func() bool {
		return inst.State() == StateHealthy && inst.PID() > 0 && inst.PID() != pid1
	})
	pid2 := inst.PID()
	addr2 := inst.Addr()
	h2, err := inst.Health(ctx)
	if err != nil {
		t.Fatalf("health after restart: %v", err)
	}
	digest2, _, _ := parseHelperVersion(t, h2.Version)
	if digest2 == digest1 {
		t.Fatalf("token digest unchanged across restart: %q", digest2)
	}
	if res, err := inst.InvokeHook(ctx, "payment.filter", echoHookInput()); err != nil || res.Fallback {
		t.Fatalf("echo after restart: fallback=%v err=%v", res.Fallback, err)
	}

	// Second crash exhausts MaxRestarts=1 -> StateFailed, process gone, port released.
	_, err = inst.InvokeHook(ctx, "payment.filter", hookInput("crash"))
	if err == nil {
		t.Fatalf("second crash hook must return an error")
	}
	waitFor(t, 4*time.Second, "instance reaches failed state", func() bool {
		return inst.State() == StateFailed
	})
	waitFor(t, 2*time.Second, "failed instance has no process and released its port", func() bool {
		return inst.PID() == 0 && bindable(addr2)
	})
	waitFor(t, 2*time.Second, "crashed process gone", func() bool { return !processAlive(pid2) })

	// Failed instance rejects every call with ErrUnavailable (onFailure is NOT applied);
	// it stays registered for Get/List until a new Start replaces it.
	if res, err := inst.InvokeHook(ctx, "checkout.fee", echoHookInput()); !errors.Is(err, ErrUnavailable) || res.Fallback {
		t.Fatalf("invoke on failed: fallback=%v err=%v, want ErrUnavailable", res.Fallback, err)
	}
	if _, err := inst.Health(ctx); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("health on failed err = %v, want ErrUnavailable", err)
	}
	if err := inst.DeliverEvent(ctx, "d-1", EventEnvelope{ID: "e-1", Type: "helper.accept"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("deliver on failed err = %v, want ErrUnavailable", err)
	}
	if got, ok := sup.Get("inst-crash"); !ok || got != inst {
		t.Fatalf("failed instance missing from registry")
	}
	if list := sup.List(); len(list) != 1 {
		t.Fatalf("List = %d entries, want 1", len(list))
	}

	// Kill Switch on a failed instance is idempotent-safe and moves it to disabled.
	if err := sup.Disable(ctx, "inst-crash"); err != nil {
		t.Fatalf("disable failed instance: %v", err)
	}
	if got := inst.State(); got != StateDisabled {
		t.Fatalf("state after disable = %s, want disabled", got)
	}
	if _, err := inst.InvokeHook(ctx, "checkout.fee", echoHookInput()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("invoke after disable err = %v, want ErrDisabled", err)
	}
}

func TestHealthFailuresTriggerRestart(t *testing.T) {
	sup := NewSupervisor(Options{
		Logger:                  testLogger(t),
		StartupTimeout:          2 * time.Second,
		HealthInterval:          50 * time.Millisecond,
		HealthFailureThreshold:  2,
		HealthTimeout:           100 * time.Millisecond,
		MaxRestarts:             2,
		RestartBackoff:          30 * time.Millisecond,
		RestartBackoffMax:       100 * time.Millisecond,
		CircuitFailureThreshold: 100,
	})
	closeSupervisor(t, sup)

	inst := mustStart(t, sup, Spec{
		InstallationID: "inst-sicken",
		Command:        helperCommand(),
		Env:            helperEnv(nil),
		TimeoutMs:      500,
		Hooks: map[string]HookPolicy{
			"checkout.fee": {TimeoutMs: 500, OnFailure: OnFailureReject},
		},
	})
	ctx := context.Background()

	pid1 := inst.PID()
	h1, err := inst.Health(ctx)
	if err != nil {
		t.Fatalf("initial health: %v", err)
	}
	digest1, _, _ := parseHelperVersion(t, h1.Version)

	// The hook succeeds but makes the helper answer Health with 503 from now on.
	res, err := inst.InvokeHook(ctx, "checkout.fee", hookInput("sicken"))
	if err != nil || res.Fallback {
		t.Fatalf("sicken hook: fallback=%v err=%v", res.Fallback, err)
	}

	// Consecutive health failures mark the instance unhealthy, then trigger a restart.
	waitFor(t, 2*time.Second, "instance becomes unhealthy", func() bool {
		return inst.State() == StateUnhealthy
	})
	waitFor(t, 4*time.Second, "instance restarts after health failure threshold", func() bool {
		return inst.State() == StateHealthy && inst.PID() > 0 && inst.PID() != pid1
	})
	if !processAlive(inst.PID()) {
		t.Fatalf("restarted helper is not alive")
	}
	h2, err := inst.Health(ctx)
	if err != nil {
		t.Fatalf("health after restart: %v", err)
	}
	digest2, _, _ := parseHelperVersion(t, h2.Version)
	if digest2 == digest1 {
		t.Fatalf("token digest unchanged across health-triggered restart")
	}
	if res, err := inst.InvokeHook(ctx, "checkout.fee", echoHookInput()); err != nil || res.Fallback {
		t.Fatalf("echo after health-triggered restart: fallback=%v err=%v", res.Fallback, err)
	}
}

func helperInvocations(t *testing.T, inst *Instance) int {
	t.Helper()
	h, err := inst.Health(context.Background())
	if err != nil {
		t.Fatalf("health while reading invocation counter: %v", err)
	}
	_, _, n := parseHelperVersion(t, h.Version)
	return n
}

func TestCircuitBreakerOpenHalfOpenClose(t *testing.T) {
	sup := NewSupervisor(Options{
		Logger:                  testLogger(t),
		StartupTimeout:          2 * time.Second,
		HealthInterval:          500 * time.Millisecond,
		HealthFailureThreshold:  5,
		CircuitFailureThreshold: 2,
		CircuitCooldown:         300 * time.Millisecond,
		MaxRestarts:             1,
		RestartBackoff:          30 * time.Millisecond,
	})
	closeSupervisor(t, sup)

	inst := mustStart(t, sup, Spec{
		InstallationID: "inst-circuit",
		Command:        helperCommand(),
		Env:            helperEnv(nil),
		TimeoutMs:      500,
		Hooks: map[string]HookPolicy{
			"payment.filter": {TimeoutMs: 500, OnFailure: OnFailureReject},
			"checkout.fee":   {TimeoutMs: 500, OnFailure: OnFailureUseDefault},
		},
	})
	ctx := context.Background()

	mustEcho := func(hook string) {
		t.Helper()
		res, err := inst.InvokeHook(ctx, hook, echoHookInput())
		if err != nil || res.Fallback {
			t.Fatalf("echo %s: fallback=%v err=%v", hook, res.Fallback, err)
		}
	}
	mustFail500 := func(hook string) {
		t.Helper()
		if _, err := inst.InvokeHook(ctx, hook, hookInput("error500")); err == nil {
			t.Fatalf("error500 %s unexpectedly succeeded", hook)
		}
	}

	// A single availability failure must not open a threshold-2 circuit; a success resets
	// the consecutive failure streak.
	mustEcho("payment.filter")
	mustFail500("payment.filter")
	mustEcho("payment.filter")
	mustFail500("payment.filter")
	mustEcho("payment.filter")

	// Two consecutive failures open the circuit.
	mustFail500("payment.filter")
	mustFail500("payment.filter")
	base := helperInvocations(t, inst)

	// Open circuit: reject hooks fail fast with ErrCircuitOpen; use_default hooks return
	// the fallback result with nil error. Neither sends an RPC.
	begin := time.Now()
	res, err := inst.InvokeHook(ctx, "payment.filter", echoHookInput())
	elapsed := time.Since(begin)
	if !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("open circuit reject err = %v, want ErrCircuitOpen", err)
	}
	if res.Fallback {
		t.Fatalf("reject policy must not set Fallback on open circuit")
	}
	if elapsed > 150*time.Millisecond {
		t.Fatalf("open circuit was not a fast failure: %v", elapsed)
	}
	res, err = inst.InvokeHook(ctx, "checkout.fee", echoHookInput())
	if err != nil || !res.Fallback {
		t.Fatalf("open circuit use_default: fallback=%v err=%v, want fallback+nil", res.Fallback, err)
	}
	// Health is not gated by the circuit breaker; its version counter proves no hook RPC
	// was attempted while open.
	if got := helperInvocations(t, inst); got != base {
		t.Fatalf("invocations while circuit open = %d, want %d (no RPC allowed)", got, base)
	}

	// After cooldown the next call is the single half-open probe; success closes the
	// circuit and clears failure counters.
	time.Sleep(400 * time.Millisecond)
	mustEcho("payment.filter")
	if got := helperInvocations(t, inst); got != base+1 {
		t.Fatalf("half-open probe invocations = %d, want %d", got, base+1)
	}
	mustEcho("payment.filter")
	if got := helperInvocations(t, inst); got != base+2 {
		t.Fatalf("closed circuit invocations = %d, want %d", got, base+2)
	}

	// Re-open with two failures, then let a failing probe re-open the circuit.
	mustFail500("payment.filter")
	mustFail500("payment.filter")
	time.Sleep(400 * time.Millisecond)
	if _, err := inst.InvokeHook(ctx, "payment.filter", hookInput("error500")); err == nil {
		t.Fatalf("failing half-open probe unexpectedly succeeded")
	}
	before := helperInvocations(t, inst)
	if _, err := inst.InvokeHook(ctx, "payment.filter", echoHookInput()); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("after failed probe err = %v, want ErrCircuitOpen", err)
	}
	if got := helperInvocations(t, inst); got != before {
		t.Fatalf("invocations after failed probe changed: %d -> %d", before, got)
	}

	// Another cooldown: a successful echo probe closes the circuit for good.
	time.Sleep(400 * time.Millisecond)
	mustEcho("payment.filter")
	mustEcho("payment.filter")
}
