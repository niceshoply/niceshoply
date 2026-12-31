package sidecar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os/exec"
	"sort"
	"strconv"
	"sync"
	"time"
)

// State is the lifecycle state of a supervised sidecar instance.
type State string

const (
	// StateStarting: Start has been called and the first health check is pending.
	StateStarting State = "starting"
	// StateHealthy: the process is alive and the last health check succeeded.
	StateHealthy State = "healthy"
	// StateUnhealthy: at least one health check failed but the failure threshold has not
	// been reached yet (calls are still attempted while a process is alive).
	StateUnhealthy State = "unhealthy"
	// StateRestarting: the process crashed or failed health checks and is being restarted.
	StateRestarting State = "restarting"
	// StateDisabled: the Kill Switch (Disable/Shutdown) was applied; every call returns
	// ErrDisabled and the child process is terminated.
	StateDisabled State = "disabled"
	// StateFailed: restarts were exhausted; every call returns ErrUnavailable.
	StateFailed State = "failed"
)

// Supervisor owns all sidecar instances keyed by installation ID.
type Supervisor struct {
	opts Options
	log  *slog.Logger

	mu        sync.Mutex
	instances map[string]*Instance
}

// NewSupervisor creates a Supervisor. Zero Options fields use documented defaults; a nil
// Logger falls back to slog.Default().
func NewSupervisor(opts Options) *Supervisor {
	opts = opts.withDefaults()
	return &Supervisor{
		opts:      opts,
		log:       opts.Logger,
		instances: make(map[string]*Instance),
	}
}

// Start validates spec, launches the child process, waits for the Sidecar RPC v1 Health
// method to succeed within Options.StartupTimeout and registers the instance.
//
// An existing enabled instance for the same InstallationID yields ErrInstanceExists. A
// disabled or failed entry is replaced by the new instance (fresh token, new process).
// On failure the child process is killed and reaped, the instance is not registered and
// ErrStartFailed (or ErrInvalidSpec/ErrInstanceExists) is returned.
func (s *Supervisor) Start(ctx context.Context, spec Spec) (*Instance, error) {
	norm, err := normalizeSpec(spec, s.opts)
	if err != nil {
		return nil, err
	}
	id := norm.InstallationID

	s.mu.Lock()
	old, exists := s.instances[id]
	if exists {
		if st := old.State(); st != StateDisabled && st != StateFailed {
			s.mu.Unlock()
			return nil, fmt.Errorf("%w: installation %s is %s", ErrInstanceExists, id, st)
		}
		delete(s.instances, id)
	}
	s.mu.Unlock()

	if exists {
		select {
		case <-old.done:
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: previous instance still stopping: %v", ErrStartFailed, ctx.Err())
		}
	}

	inst := newInstance(s.opts, norm, s.log)
	s.mu.Lock()
	if dup, ok := s.instances[id]; ok {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: installation %s is %s", ErrInstanceExists, id, dup.State())
	}
	s.instances[id] = inst
	s.mu.Unlock()

	if err := inst.start(ctx); err != nil {
		s.mu.Lock()
		if s.instances[id] == inst {
			delete(s.instances, id)
		}
		s.mu.Unlock()
		return nil, err
	}
	return inst, nil
}

// Get returns the instance registered for installationID, if any.
func (s *Supervisor) Get(installationID string) (*Instance, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.instances[installationID]
	return inst, ok
}

// List returns all registered instances sorted by installation ID. Disabled and failed
// entries remain listed until replaced by a later Start.
func (s *Supervisor) List() []*Instance {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.instances))
	for id := range s.instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]*Instance, 0, len(ids))
	for _, id := range ids {
		out = append(out, s.instances[id])
	}
	return out
}

// Disable applies the Kill Switch to installationID: new and in-flight calls are rejected
// with ErrDisabled and the child process is terminated and reaped. Unknown IDs return
// ErrNotFound. Disabling an already disabled instance is idempotent.
func (s *Supervisor) Disable(ctx context.Context, installationID string) error {
	inst, ok := s.Get(installationID)
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, installationID)
	}
	return inst.Disable(ctx)
}

// Shutdown gracefully disables every registered instance (best-effort Shutdown RPC, then
// kill + reap) and waits for all supervision goroutines to finish, bounded by ctx. It is
// idempotent: calling it again with no active instances returns nil. If ctx expires while
// waiting, processes are force-killed and the context error is returned.
func (s *Supervisor) Shutdown(ctx context.Context) error {
	instances := s.List()
	if len(instances) == 0 {
		return nil
	}
	errs := make([]error, len(instances))
	var wg sync.WaitGroup
	for idx, inst := range instances {
		wg.Add(1)
		go func(idx int, inst *Instance) {
			defer wg.Done()
			errs[idx] = inst.Disable(ctx)
		}(idx, inst)
	}
	wg.Wait()
	return errors.Join(errs...)
}

// HookResult is the outcome of InvokeHook.
type HookResult struct {
	// Output is the hook output JSON (nil when Fallback is true).
	Output json.RawMessage
	// Explanation carries structured explanations from the extension.
	Explanation []Explanation
	// Fallback is true when onFailure=use_default replaced a failed invocation (including
	// an open circuit) with the platform default behaviour; err is nil in that case.
	Fallback bool
	// Duration is the wall time spent on the invocation.
	Duration time.Duration
}

type circuitState int

const (
	circuitClosed circuitState = iota
	circuitOpen
	circuitHalfOpen
)

type watchResult int

const (
	watchStopped watchResult = iota
	watchCrash
)

// Instance is one supervised sidecar process (with automatic restart support).
type Instance struct {
	opts Options
	spec Spec
	log  *slog.Logger

	lifeCtx    context.Context
	cancelLife context.CancelFunc

	mu       sync.Mutex
	state    State
	disabled bool
	proc     *procSession
	logBuf   *boundedBuffer
	restarts int

	sem        chan struct{}
	done       chan struct{}
	finishOnce sync.Once

	cbMu        sync.Mutex
	cbState     circuitState
	cbFailures  int
	cbOpenUntil time.Time
	cbProbe     bool
}

func newInstance(opts Options, spec Spec, logger *slog.Logger) *Instance {
	lifeCtx, cancel := context.WithCancel(context.Background())
	log := logger.With("component", "extension.sidecar", "installation_id", spec.InstallationID)
	return &Instance{
		opts:       opts,
		spec:       spec,
		log:        log,
		lifeCtx:    lifeCtx,
		cancelLife: cancel,
		state:      StateStarting,
		sem:        make(chan struct{}, spec.MaxConcurrency),
		done:       make(chan struct{}),
	}
}

// InstallationID returns the installation ID this instance was started for.
func (i *Instance) InstallationID() string { return i.spec.InstallationID }

// State returns the current lifecycle state.
func (i *Instance) State() State {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.state
}

// PID returns the current child process PID, or 0 when no process is attached.
func (i *Instance) PID() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.proc == nil {
		return 0
	}
	return i.proc.pid()
}

// Addr returns the current loopback address (127.0.0.1:<port>) of the child process, or
// "" when no process is attached.
func (i *Instance) Addr() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.proc == nil {
		return ""
	}
	return i.proc.addr
}

// Logs returns the tail (up to 4 KiB) of the child's captured stdout/stderr for
// diagnostics. The supervisor never writes the sidecar token there.
func (i *Instance) Logs() string {
	i.mu.Lock()
	buf := i.logBuf
	i.mu.Unlock()
	if buf == nil {
		return ""
	}
	return buf.String()
}

// Done returns a channel closed when the instance supervision loop has fully stopped
// (disabled or failed, child process reaped).
func (i *Instance) Done() <-chan struct{} { return i.done }

func (i *Instance) finish() {
	i.finishOnce.Do(func() { close(i.done) })
}

func (i *Instance) isDisabled() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.disabled
}

func (i *Instance) stopped() bool {
	return i.lifeCtx.Err() != nil || i.isDisabled()
}

// readyProc returns the active process session, or a sentinel error describing why no RPC
// may be attempted right now.
func (i *Instance) readyProc() (*procSession, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.disabled || i.state == StateDisabled {
		return nil, ErrDisabled
	}
	if i.state == StateFailed {
		return nil, fmt.Errorf("%w: instance failed", ErrUnavailable)
	}
	if i.proc == nil || i.state == StateStarting || i.state == StateRestarting {
		return nil, fmt.Errorf("%w: instance %s", ErrUnavailable, i.state)
	}
	return i.proc, nil
}

// start launches the initial process, waits for health and starts the supervision loop.
// It always closes Done on failure (no loop started).
func (i *Instance) start(ctx context.Context) error {
	sess, err := i.launchProcess()
	if err != nil {
		i.finish()
		if i.isDisabled() {
			return fmt.Errorf("%w: disabled during startup", ErrDisabled)
		}
		return err
	}

	startupCtx, cancel := context.WithTimeout(ctx, i.opts.StartupTimeout)
	stopLife := context.AfterFunc(i.lifeCtx, cancel)
	err = i.waitHealthy(startupCtx, sess)
	stopLife()
	cancel()
	if err != nil {
		i.cleanupSession(sess)
		i.finish()
		if i.isDisabled() {
			return fmt.Errorf("%w: disabled during startup", ErrDisabled)
		}
		return fmt.Errorf("%w: %v", ErrStartFailed, err)
	}

	i.mu.Lock()
	if i.disabled {
		i.mu.Unlock()
		i.cleanupSession(sess)
		i.finish()
		return fmt.Errorf("%w: disabled during startup", ErrDisabled)
	}
	i.proc = sess
	i.state = StateHealthy
	i.mu.Unlock()

	i.log.Info("sidecar_started", "pid", sess.pid(), "addr", sess.addr)
	go i.run(sess)
	return nil
}

// launchProcess allocates a port, generates a fresh token, spawns the child (argv only,
// never through a shell) and registers the session as the active process.
func (i *Instance) launchProcess() (*procSession, error) {
	if i.lifeCtx.Err() != nil {
		return nil, fmt.Errorf("%w: instance stopping", ErrUnavailable)
	}
	port, err := allocatePort()
	if err != nil {
		return nil, fmt.Errorf("%w: allocate port: %v", ErrStartFailed, err)
	}
	token, err := generateToken()
	if err != nil {
		return nil, fmt.Errorf("%w: generate sidecar token: %v", ErrStartFailed, err)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	logs := &boundedBuffer{max: childLogBufferSize}

	cmd := exec.Command(i.spec.Command[0], i.spec.Command[1:]...)
	cmd.Env = buildChildEnv(i.spec.Env, addr, port, token)
	cmd.Dir = i.spec.WorkDir
	cmd.Stdout = logs
	cmd.Stderr = logs
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%w: start process: %v", ErrStartFailed, err)
	}

	sess := newProcSession(cmd, addr, port, token, logs)
	go func() {
		sess.waitErr = cmd.Wait()
		close(sess.done)
	}()

	i.mu.Lock()
	i.logBuf = logs
	if i.disabled {
		i.mu.Unlock()
		sess.terminate()
		i.waitSessionExit(sess)
		sess.client.close()
		return nil, fmt.Errorf("%w: disabled during startup", ErrDisabled)
	}
	i.proc = sess
	i.mu.Unlock()
	i.log.Info("sidecar_process_started", "pid", sess.pid(), "addr", addr)
	return sess, nil
}

// waitHealthy polls the Sidecar RPC v1 Health method until it succeeds, the process exits
// or ctx is done (StartupTimeout). Health polling starts immediately, then every 50ms.
func (i *Instance) waitHealthy(ctx context.Context, sess *procSession) error {
	probeTimeout := i.opts.HealthTimeout
	if probeTimeout < 100*time.Millisecond {
		probeTimeout = 100 * time.Millisecond
	}
	if probeTimeout > 500*time.Millisecond {
		probeTimeout = 500 * time.Millisecond
	}
	var lastErr error
	for {
		select {
		case <-sess.done:
			return fmt.Errorf("process exited during startup: %v", sess.waitError())
		case <-ctx.Done():
			return wrapStartupTimeout(ctx.Err(), lastErr)
		default:
		}
		probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
		err := sess.client.call(probeCtx, methodHealth, HealthRequest{}, &HealthResponse{})
		cancel()
		if err == nil {
			return nil
		}
		lastErr = err
		timer := time.NewTimer(startupPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return wrapStartupTimeout(ctx.Err(), lastErr)
		case <-sess.done:
			timer.Stop()
			return fmt.Errorf("process exited during startup: %v", sess.waitError())
		case <-timer.C:
		}
	}
}

func wrapStartupTimeout(err error, lastErr error) error {
	if lastErr != nil {
		return fmt.Errorf("%w (last health error: %v)", err, lastErr)
	}
	return err
}

// run is the single supervision loop for an instance: watches the current process, cleans
// it up on crash and performs bounded exponential-backoff restarts until the restart
// budget is exhausted (StateFailed), or exits when disabled.
func (i *Instance) run(initial *procSession) {
	defer i.finish()
	cur := initial
	for {
		res := i.watch(cur)
		i.cleanupSession(cur)
		if i.stopped() || res != watchCrash {
			return
		}
		for {
			if i.stopped() {
				return
			}
			i.mu.Lock()
			if i.disabled {
				i.mu.Unlock()
				return
			}
			if i.restarts >= i.opts.MaxRestarts {
				restarts := i.restarts
				i.state = StateFailed
				i.proc = nil
				i.mu.Unlock()
				i.log.Error("sidecar_failed", "restarts", restarts)
				return
			}
			i.restarts++
			attempt := i.restarts
			i.state = StateRestarting
			i.proc = nil
			i.mu.Unlock()

			backoff := i.backoffFor(attempt)
			i.log.Warn("sidecar_restarting", "attempt", attempt, "backoff_ms", backoff.Milliseconds(), "max_restarts", i.opts.MaxRestarts)
			if !i.sleep(backoff) {
				return
			}
			sess, err := i.launchProcess()
			if err == nil {
				startupCtx, cancel := context.WithTimeout(i.lifeCtx, i.opts.StartupTimeout)
				err = i.waitHealthy(startupCtx, sess)
				cancel()
				if err != nil {
					i.cleanupSession(sess)
				}
			}
			if err != nil {
				if i.stopped() {
					return
				}
				i.log.Warn("sidecar_restart_failed", "attempt", attempt, "error", err.Error())
				continue
			}
			i.mu.Lock()
			if i.disabled {
				i.mu.Unlock()
				i.cleanupSession(sess)
				return
			}
			i.proc = sess
			i.state = StateHealthy
			i.mu.Unlock()
			i.log.Info("sidecar_restarted", "attempt", attempt, "pid", sess.pid(), "addr", sess.addr)
			cur = sess
			break
		}
	}
}

// watch monitors one process generation until it exits/crashes, health checks fail
// consecutively HealthFailureThreshold times, or the instance is stopped (Disable).
func (i *Instance) watch(sess *procSession) watchResult {
	ticker := time.NewTicker(i.opts.HealthInterval)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-i.lifeCtx.Done():
			return watchStopped
		case <-sess.done:
			if i.lifeCtx.Err() != nil {
				return watchStopped
			}
			i.log.Warn("sidecar_process_exit", "pid", sess.pid(), "error", errorString(sess.waitErr))
			return watchCrash
		case <-ticker.C:
			if i.lifeCtx.Err() != nil {
				return watchStopped
			}
			probeCtx, cancel := context.WithTimeout(i.lifeCtx, i.opts.HealthTimeout)
			err := sess.client.call(probeCtx, methodHealth, HealthRequest{}, &HealthResponse{})
			cancel()
			if i.lifeCtx.Err() != nil {
				return watchStopped
			}
			if err == nil {
				if failures > 0 {
					i.log.Info("sidecar_health_recovered", "pid", sess.pid(), "failures", failures)
					failures = 0
					i.setStateIf(StateUnhealthy, StateHealthy)
				}
				continue
			}
			failures++
			if failures == 1 {
				i.setStateIf(StateHealthy, StateUnhealthy)
			}
			i.log.Warn("sidecar_health_check_failed", "pid", sess.pid(), "consecutive", failures, "error", err.Error())
			if failures >= i.opts.HealthFailureThreshold {
				i.log.Warn("sidecar_health_failed", "pid", sess.pid(), "consecutive", failures, "threshold", i.opts.HealthFailureThreshold)
				return watchCrash
			}
		}
	}
}

func (i *Instance) setStateIf(expected, next State) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.disabled {
		return
	}
	if i.state == expected {
		i.state = next
	}
}

// cleanupSession kills the process, waits for cmd.Wait to reap it and closes idle HTTP
// connections. It is idempotent for the same session.
func (i *Instance) cleanupSession(sess *procSession) {
	if sess == nil {
		return
	}
	sess.terminate()
	i.waitSessionExit(sess)
	sess.client.close()
	i.mu.Lock()
	if i.proc == sess {
		i.proc = nil
	}
	i.mu.Unlock()
}

func (i *Instance) waitSessionExit(sess *procSession) {
	select {
	case <-sess.done:
	case <-time.After(5 * time.Second):
		sess.terminate()
		select {
		case <-sess.done:
		case <-time.After(time.Second):
			i.log.Error("sidecar_process_reap_timeout", "pid", sess.pid())
		}
	}
}

func (i *Instance) backoffFor(attempt int) time.Duration {
	d := i.opts.RestartBackoff
	for n := 1; n < attempt; n++ {
		if d >= i.opts.RestartBackoffMax {
			return i.opts.RestartBackoffMax
		}
		d *= 2
	}
	if d > i.opts.RestartBackoffMax {
		d = i.opts.RestartBackoffMax
	}
	return d
}

func (i *Instance) sleep(d time.Duration) bool {
	if d <= 0 {
		return i.lifeCtx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-i.lifeCtx.Done():
		return false
	}
}

// Disable applies the Kill Switch to this instance: the state becomes disabled
// atomically (all subsequent calls return ErrDisabled), the instance context is cancelled
// (in-flight RPCs are aborted), a best-effort Shutdown RPC is sent (500ms timeout), the
// process is killed and reaped and Disable waits for the supervision goroutine to finish.
// It is idempotent and bounds the wait by ctx.
func (i *Instance) Disable(ctx context.Context) error {
	i.mu.Lock()
	first := !i.disabled
	i.disabled = true
	i.state = StateDisabled
	sess := i.proc
	i.mu.Unlock()

	if first {
		i.cancelLife()
		i.log.Info("sidecar_disabled")
	}
	if sess != nil && !sess.exited() {
		sctx, cancel := context.WithTimeout(context.Background(), shutdownRPCTimeout)
		var resp ShutdownResponse
		_ = sess.client.call(sctx, methodShutdown, ShutdownRequest{}, &resp)
		cancel()
	}
	if sess != nil {
		sess.terminate()
	}
	select {
	case <-i.done:
		return nil
	case <-ctx.Done():
		if sess != nil {
			sess.terminate()
		}
		return ctx.Err()
	}
}

// InvokeHook invokes a synchronously declared hook with Sidecar RPC v1 InvokeHook.
//
// Check order:
//  1. disabled -> ErrDisabled (Kill Switch, never applies onFailure);
//  2. hook not declared in Spec.Hooks -> ErrHookNotDeclared;
//  3. input not valid JSON -> ErrInvalidArgument;
//  4. failed/restarting/starting instance -> ErrUnavailable;
//  5. circuit open (or half-open probe busy) -> onFailure policy: use_default returns
//     HookResult{Fallback:true}, nil; reject returns ErrCircuitOpen; no RPC is made;
//  6. concurrency semaphore full -> ErrBusy immediately (no queueing, no onFailure);
//  7. RPC InvokeHook with deadlineMs = clamp(hook timeout or runtime timeout, 1..2000)
//     and a matching context timeout. Any RPC failure (timeout, transport, 5xx, protocol,
//     PERMISSION_DENIED, other RPC error) applies onFailure: use_default ->
//     HookResult{Fallback:true}, nil; reject -> the classified error. Only availability
//     failures (timeout/transport/5xx/server codes) advance the circuit breaker.
func (i *Instance) InvokeHook(ctx context.Context, hook string, input json.RawMessage) (HookResult, error) {
	start := time.Now()
	if i.isDisabled() {
		return HookResult{}, ErrDisabled
	}
	policy, ok := i.spec.Hooks[hook]
	if !ok {
		return HookResult{}, fmt.Errorf("%w: %q", ErrHookNotDeclared, hook)
	}
	if len(input) > 0 && !json.Valid(input) {
		return HookResult{}, fmt.Errorf("%w: hook input must be valid JSON", ErrInvalidArgument)
	}
	if _, err := i.readyProc(); err != nil {
		return HookResult{}, err
	}

	probe, allowed := i.circuitAllow()
	if !allowed {
		return i.applyOnFailure(policy, ErrCircuitOpen, time.Since(start))
	}

	select {
	case i.sem <- struct{}{}:
		defer func() { <-i.sem }()
	default:
		if probe {
			i.circuitReleaseProbe()
		}
		return HookResult{}, fmt.Errorf("%w: max concurrency %d reached", ErrBusy, i.spec.MaxConcurrency)
	}

	if i.isDisabled() {
		if probe {
			i.circuitReleaseProbe()
		}
		return HookResult{}, ErrDisabled
	}
	sess, err := i.readyProc()
	if err != nil {
		if probe {
			i.circuitReleaseProbe()
		}
		return HookResult{}, err
	}

	timeout := i.hookTimeout(policy)
	deadlineMs := int(timeout / time.Millisecond)
	callCtx, cancel := mergeContext(i.lifeCtx, ctx, timeout)
	defer cancel()
	req := InvokeHookRequest{
		Hook:         hook,
		InvocationID: newInvocationID(),
		DeadlineMS:   deadlineMs,
		Token:        sess.token,
		Input:        input,
	}
	var resp InvokeHookResponse
	err = sess.client.call(callCtx, methodInvokeHook, req, &resp)
	if err != nil {
		if i.isDisabled() {
			if probe {
				i.circuitReleaseProbe()
			}
			return HookResult{}, ErrDisabled
		}
		if errors.Is(ctx.Err(), context.Canceled) && !errors.Is(err, ErrTimeout) {
			if probe {
				i.circuitReleaseProbe()
			}
			return HookResult{}, ctx.Err()
		}
		i.recordFailure(probe, err)
		return i.applyOnFailure(policy, err, time.Since(start))
	}
	i.circuitRecordSuccess(probe)
	return HookResult{
		Output:      resp.Output,
		Explanation: resp.Explanation,
		Fallback:    false,
		Duration:    time.Since(start),
	}, nil
}

// DeliverEvent delivers one event through Sidecar RPC v1 DeliverEvent. It uses
// Spec.TimeoutMs as timeout (default 3s, not clamped to 2000ms: the wire request has no
// deadlineMs field), shares the concurrency semaphore and circuit breaker with hooks and
// never retries (retry is the Outbox's responsibility). accepted=false returns
// ErrEventRejected. Errors are direct (no onFailure policy applies to events).
func (i *Instance) DeliverEvent(ctx context.Context, deliveryID string, event EventEnvelope) error {
	if i.isDisabled() {
		return ErrDisabled
	}
	if deliveryID == "" || event.ID == "" {
		return fmt.Errorf("%w: deliveryId and event.id are required", ErrInvalidArgument)
	}
	if _, err := i.readyProc(); err != nil {
		return err
	}

	probe, allowed := i.circuitAllow()
	if !allowed {
		return ErrCircuitOpen
	}

	select {
	case i.sem <- struct{}{}:
		defer func() { <-i.sem }()
	default:
		if probe {
			i.circuitReleaseProbe()
		}
		return fmt.Errorf("%w: max concurrency %d reached", ErrBusy, i.spec.MaxConcurrency)
	}

	if i.isDisabled() {
		if probe {
			i.circuitReleaseProbe()
		}
		return ErrDisabled
	}
	sess, err := i.readyProc()
	if err != nil {
		if probe {
			i.circuitReleaseProbe()
		}
		return err
	}

	timeout := time.Duration(i.spec.TimeoutMs) * time.Millisecond
	callCtx, cancel := mergeContext(i.lifeCtx, ctx, timeout)
	defer cancel()
	req := DeliverEventRequest{Event: event, DeliveryID: deliveryID, Token: sess.token}
	var resp DeliverEventResponse
	err = sess.client.call(callCtx, methodDeliverEvent, req, &resp)
	if err != nil {
		if i.isDisabled() {
			if probe {
				i.circuitReleaseProbe()
			}
			return ErrDisabled
		}
		if errors.Is(ctx.Err(), context.Canceled) && !errors.Is(err, ErrTimeout) {
			if probe {
				i.circuitReleaseProbe()
			}
			return ctx.Err()
		}
		i.recordFailure(probe, err)
		return fmt.Errorf("deliver event: %w", err)
	}
	i.circuitRecordSuccess(probe)
	if !resp.Accepted {
		return fmt.Errorf("%w: delivery %s", ErrEventRejected, deliveryID)
	}
	return nil
}

// Health calls Sidecar RPC v1 Health with Options.HealthTimeout, bounded by ctx. It is
// not gated by the circuit breaker and never applies onFailure. Disabled instances return
// ErrDisabled; instances without a usable process return ErrUnavailable.
func (i *Instance) Health(ctx context.Context) (HealthResponse, error) {
	if i.isDisabled() {
		return HealthResponse{}, ErrDisabled
	}
	sess, err := i.readyProc()
	if err != nil {
		return HealthResponse{}, err
	}
	callCtx, cancel := mergeContext(i.lifeCtx, ctx, i.opts.HealthTimeout)
	defer cancel()
	var resp HealthResponse
	if err := sess.client.call(callCtx, methodHealth, HealthRequest{}, &resp); err != nil {
		if i.isDisabled() {
			return HealthResponse{}, ErrDisabled
		}
		if errors.Is(ctx.Err(), context.Canceled) && !errors.Is(err, ErrTimeout) {
			return HealthResponse{}, ctx.Err()
		}
		return HealthResponse{}, err
	}
	return resp, nil
}

// applyOnFailure maps an invocation failure to the hook's onFailure policy.
func (i *Instance) applyOnFailure(policy HookPolicy, cause error, dur time.Duration) (HookResult, error) {
	if policy.OnFailure == OnFailureUseDefault {
		i.log.Warn("sidecar_hook_fallback", "duration_ms", dur.Milliseconds(), "cause", cause.Error())
		return HookResult{Fallback: true, Duration: dur}, nil
	}
	return HookResult{Fallback: false, Duration: dur}, fmt.Errorf("sidecar hook failed: %w", cause)
}

// mergeContext derives a context that is cancelled by the instance lifetime, the caller
// context or the timeout, whichever happens first.
func mergeContext(life, parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(life, timeout)
	if parent.Done() == nil {
		return ctx, cancel
	}
	stop := context.AfterFunc(parent, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ---- circuit breaker ----

// circuitAllow reports whether a call may proceed. In open state it refuses until the
// cooldown has elapsed; after cooldown it lazily transitions to half-open and admits a
// single probe call (other concurrent calls are refused until the probe finishes).
func (i *Instance) circuitAllow() (probe bool, allowed bool) {
	now := time.Now()
	i.cbMu.Lock()
	defer i.cbMu.Unlock()
	switch i.cbState {
	case circuitOpen:
		if now.Before(i.cbOpenUntil) {
			return false, false
		}
		i.cbState = circuitHalfOpen
		i.cbProbe = true
		return true, true
	case circuitHalfOpen:
		if i.cbProbe {
			return false, false
		}
		i.cbProbe = true
		return true, true
	default:
		return false, true
	}
}

// circuitReleaseProbe releases a half-open probe slot without changing the breaker state
// (used when the probe never reached an RPC, e.g. ErrBusy/ErrDisabled/caller cancel).
func (i *Instance) circuitReleaseProbe() {
	i.cbMu.Lock()
	defer i.cbMu.Unlock()
	if i.cbState == circuitHalfOpen {
		i.cbProbe = false
	}
}

func (i *Instance) recordFailure(probe bool, err error) {
	kind := classifyFailure(err)
	if kind.countsForCircuit() {
		i.circuitRecordFailure(probe)
	} else {
		i.circuitRecordReachable(probe)
	}
}

func (i *Instance) circuitRecordFailure(probe bool) {
	now := time.Now()
	i.cbMu.Lock()
	if probe {
		i.cbProbe = false
		i.cbState = circuitOpen
		i.cbOpenUntil = now.Add(i.opts.CircuitCooldown)
		i.cbFailures = 0
		i.cbMu.Unlock()
		i.log.Warn("sidecar_circuit_open", "reason", "half_open_probe_failed", "cooldown_ms", i.opts.CircuitCooldown.Milliseconds())
		return
	}
	if i.cbState != circuitClosed {
		i.cbMu.Unlock()
		return
	}
	i.cbFailures++
	if i.cbFailures >= i.opts.CircuitFailureThreshold {
		threshold := i.cbFailures
		i.cbState = circuitOpen
		i.cbOpenUntil = now.Add(i.opts.CircuitCooldown)
		i.cbFailures = 0
		i.cbMu.Unlock()
		i.log.Warn("sidecar_circuit_open", "reason", "failure_threshold", "failures", threshold, "cooldown_ms", i.opts.CircuitCooldown.Milliseconds())
		return
	}
	failures := i.cbFailures
	i.cbMu.Unlock()
	i.log.Warn("sidecar_call_failed", "consecutive_failures", failures, "threshold", i.opts.CircuitFailureThreshold)
}

// circuitRecordReachable is recorded when the sidecar answered but the failure is not an
// availability failure (PERMISSION_DENIED / INVALID_ARGUMENT). In closed state the
// consecutive availability-failure streak is unchanged; a half-open probe is considered
// reachable and closes the circuit.
func (i *Instance) circuitRecordReachable(probe bool) {
	if !probe {
		return
	}
	i.cbMu.Lock()
	i.cbProbe = false
	closed := false
	if i.cbState == circuitHalfOpen {
		i.cbState = circuitClosed
		i.cbFailures = 0
		closed = true
	}
	i.cbMu.Unlock()
	if closed {
		i.log.Info("sidecar_circuit_closed", "reason", "probe_reachable")
	}
}

func (i *Instance) circuitRecordSuccess(probe bool) {
	i.cbMu.Lock()
	i.cbProbe = false
	if probe && i.cbState == circuitHalfOpen {
		i.cbState = circuitClosed
		i.cbFailures = 0
		i.cbMu.Unlock()
		i.log.Info("sidecar_circuit_closed", "reason", "probe_success")
		return
	}
	i.cbFailures = 0
	i.cbMu.Unlock()
}
