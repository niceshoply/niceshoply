// spec: UC-EXT-025
package sidecar

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestKillSwitchDisableAndRestart(t *testing.T) {
	sup := NewSupervisor(Options{
		Logger:                  testLogger(t),
		StartupTimeout:          2 * time.Second,
		HealthInterval:          200 * time.Millisecond,
		CircuitFailureThreshold: 100,
	})
	closeSupervisor(t, sup)
	ctx := context.Background()

	spec := Spec{
		InstallationID: "inst-kill",
		Command:        helperCommand(),
		Env:            helperEnv(map[string]string{"HELPER_TAG": "kill"}),
		TimeoutMs:      500,
		Hooks: map[string]HookPolicy{
			"checkout.fee": {TimeoutMs: 500, OnFailure: OnFailureReject},
		},
	}
	inst := mustStart(t, sup, spec)
	pid1 := inst.PID()
	addr1 := inst.Addr()
	h1, err := inst.Health(ctx)
	if err != nil {
		t.Fatalf("health before disable: %v", err)
	}
	digest1, _, _ := parseHelperVersion(t, h1.Version)
	if res, err := inst.InvokeHook(ctx, "checkout.fee", echoHookInput()); err != nil || res.Fallback {
		t.Fatalf("echo before disable: fallback=%v err=%v", res.Fallback, err)
	}

	// Kill Switch: Disable returns after the process is dead, reaped and the loop stopped.
	if err := inst.Disable(ctx); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if got := inst.State(); got != StateDisabled {
		t.Fatalf("state after disable = %s, want disabled", got)
	}
	select {
	case <-inst.Done():
	default:
		t.Fatalf("Done channel not closed after Disable")
	}
	if pid := inst.PID(); pid != 0 {
		t.Fatalf("PID after disable = %d, want 0", pid)
	}
	if res, err := inst.InvokeHook(ctx, "checkout.fee", echoHookInput()); !errors.Is(err, ErrDisabled) || res.Fallback {
		t.Fatalf("invoke after disable: fallback=%v err=%v, want ErrDisabled", res.Fallback, err)
	}
	if _, err := inst.Health(ctx); !errors.Is(err, ErrDisabled) {
		t.Fatalf("health after disable err = %v, want ErrDisabled", err)
	}
	if err := inst.DeliverEvent(ctx, "d-1", EventEnvelope{ID: "e-1", Type: "helper.accept"}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("deliver after disable err = %v, want ErrDisabled", err)
	}
	// Disable is idempotent.
	if err := inst.Disable(ctx); err != nil {
		t.Fatalf("second disable: %v", err)
	}
	if err := sup.Disable(ctx, "missing-installation"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disable unknown err = %v, want ErrNotFound", err)
	}

	// The child process is really gone and its port is released and unreachable.
	waitFor(t, 2*time.Second, "disabled process gone", func() bool { return !processAlive(pid1) })
	waitFor(t, 2*time.Second, "disabled port released", func() bool { return bindable(addr1) })
	client := &http.Client{Timeout: 300 * time.Millisecond}
	req, err := http.NewRequest(http.MethodPost, "http://"+addr1+rpcPathPrefix+methodHealth, nil)
	if err != nil {
		t.Fatalf("build probe request: %v", err)
	}
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("disabled sidecar still answers RPC: status %d", resp.StatusCode)
	}

	// A disabled installation can be started again as a brand-new instance with a fresh
	// process and token; the old instance stays disabled.
	inst2, err := sup.Start(ctx, spec)
	if err != nil {
		t.Fatalf("restart after disable: %v", err)
	}
	if inst2 == inst {
		t.Fatalf("Start after disable reused the old instance")
	}
	if old := inst.State(); old != StateDisabled {
		t.Fatalf("old instance state = %s, want disabled", old)
	}
	if got, ok := sup.Get("inst-kill"); !ok || got != inst2 {
		t.Fatalf("Get after restart did not return the new instance")
	}
	if inst2.PID() == 0 || inst2.PID() == pid1 {
		t.Fatalf("new instance pid = %d, want new PID (old %d)", inst2.PID(), pid1)
	}
	h2, err := inst2.Health(ctx)
	if err != nil {
		t.Fatalf("health after restart: %v", err)
	}
	digest2, _, _ := parseHelperVersion(t, h2.Version)
	if digest2 == digest1 {
		t.Fatalf("restarted instance reused token digest %q", digest2)
	}
	if res, err := inst2.InvokeHook(ctx, "checkout.fee", echoHookInput()); err != nil || res.Fallback {
		t.Fatalf("echo after restart: fallback=%v err=%v", res.Fallback, err)
	}

	// Disable the replacement via Supervisor.Disable.
	pid2 := inst2.PID()
	addr2 := inst2.Addr()
	if err := sup.Disable(ctx, "inst-kill"); err != nil {
		t.Fatalf("supervisor disable: %v", err)
	}
	if got := inst2.State(); got != StateDisabled {
		t.Fatalf("state after supervisor disable = %s, want disabled", got)
	}
	if _, err := inst2.InvokeHook(ctx, "checkout.fee", echoHookInput()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("invoke after supervisor disable err = %v, want ErrDisabled", err)
	}
	waitFor(t, 2*time.Second, "replacement process gone and port released", func() bool {
		return !processAlive(pid2) && bindable(addr2)
	})
}

func TestSupervisorShutdownAllInstances(t *testing.T) {
	sup := NewSupervisor(Options{
		Logger:                  testLogger(t),
		StartupTimeout:          2 * time.Second,
		HealthInterval:          200 * time.Millisecond,
		CircuitFailureThreshold: 100,
	})
	ctx := context.Background()

	ids := []string{"inst-a", "inst-b", "inst-c"}
	insts := make([]*Instance, 0, len(ids))
	for _, id := range ids {
		inst := mustStart(t, sup, Spec{
			InstallationID: id,
			Command:        helperCommand(),
			Env:            helperEnv(map[string]string{"HELPER_TAG": id}),
			TimeoutMs:      500,
			Hooks: map[string]HookPolicy{
				"checkout.fee": {TimeoutMs: 500, OnFailure: OnFailureReject},
			},
		})
		insts = append(insts, inst)
	}
	if got := len(sup.List()); got != 3 {
		t.Fatalf("List = %d, want 3", got)
	}

	type snapshot struct {
		pid  int
		addr string
	}
	snaps := make([]snapshot, len(insts))
	for idx, inst := range insts {
		snaps[idx] = snapshot{pid: inst.PID(), addr: inst.Addr()}
		if snaps[idx].pid <= 0 || snaps[idx].addr == "" {
			t.Fatalf("%s has no live process", inst.InstallationID())
		}
	}

	// Disable one instance before Shutdown to verify both paths combine cleanly.
	if err := insts[2].Disable(ctx); err != nil {
		t.Fatalf("pre-shutdown disable: %v", err)
	}

	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := sup.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	for idx, inst := range insts {
		if got := inst.State(); got != StateDisabled {
			t.Fatalf("%s state after shutdown = %s, want disabled", ids[idx], got)
		}
		select {
		case <-inst.Done():
		default:
			t.Fatalf("%s Done channel not closed after shutdown", ids[idx])
		}
		if pid := inst.PID(); pid != 0 {
			t.Fatalf("%s PID after shutdown = %d, want 0", ids[idx], pid)
		}
		if _, err := inst.InvokeHook(ctx, "checkout.fee", echoHookInput()); !errors.Is(err, ErrDisabled) {
			t.Fatalf("%s invoke after shutdown err = %v, want ErrDisabled", ids[idx], err)
		}
		if _, err := inst.Health(ctx); !errors.Is(err, ErrDisabled) {
			t.Fatalf("%s health after shutdown err = %v, want ErrDisabled", ids[idx], err)
		}
		if err := inst.DeliverEvent(ctx, "d-1", EventEnvelope{ID: "e-1", Type: "helper.accept"}); !errors.Is(err, ErrDisabled) {
			t.Fatalf("%s deliver after shutdown err = %v, want ErrDisabled", ids[idx], err)
		}
	}
	for idx, snap := range snaps {
		waitFor(t, 3*time.Second, "process "+ids[idx]+" gone and port released", func() bool {
			return !processAlive(snap.pid) && bindable(snap.addr)
		})
	}
	if got := len(sup.List()); got != 3 {
		t.Fatalf("List after shutdown = %d, want 3 (disabled entries retained)", got)
	}

	// Shutdown is idempotent and does not change state.
	if err := sup.Shutdown(ctx); err != nil {
		t.Fatalf("second shutdown: %v", err)
	}
	for idx, inst := range insts {
		if got := inst.State(); got != StateDisabled {
			t.Fatalf("%s state changed by second shutdown: %s", ids[idx], got)
		}
	}

	// Cleanup hook: final Shutdown after the test must also be a no-op.
	closeSupervisor(t, sup)
}
