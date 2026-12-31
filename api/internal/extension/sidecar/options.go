package sidecar

import (
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// Hook onFailure policy values, matching contracts/manifests/plugin.schema.json
// (hooks[].onFailure enum is exactly ["use_default", "reject"], default "use_default").
const (
	OnFailureUseDefault = "use_default"
	OnFailureReject     = "reject"
)

// Defaults and wire constraints.
const (
	defaultTimeout                 = 3 * time.Second
	defaultHealthInterval          = time.Second
	defaultHealthFailureThreshold  = 3
	defaultHealthTimeout           = 500 * time.Millisecond
	defaultStartupTimeout          = 5 * time.Second
	defaultMaxRestarts             = 3
	defaultRestartBackoff          = 200 * time.Millisecond
	defaultRestartBackoffMax       = 5 * time.Second
	defaultCircuitFailureThreshold = 5
	defaultCircuitCooldown         = 5 * time.Second
	defaultMaxConcurrency          = 4
	defaultRuntimeTimeoutMs        = 3000
	maxRuntimeTimeoutMs            = 60000
	minDeadlineMs                  = 1
	maxDeadlineMs                  = 2000
	startupPollInterval            = 50 * time.Millisecond
	shutdownRPCTimeout             = 500 * time.Millisecond
	childLogBufferSize             = 4096
	maxRPCResponseBytes            = 1 << 20
)

// Options configures a Supervisor. Zero values select the documented defaults; tests can
// inject short timings.
type Options struct {
	// Logger receives lifecycle events (start, exit, restart, circuit, disable). Never pass
	// nil-sensitive data: tokens and child environment values are never logged. nil uses
	// slog.Default().
	Logger *slog.Logger
	// DefaultTimeout is the fallback runtime timeout when Spec.TimeoutMs is zero (3s).
	DefaultTimeout time.Duration
	// HealthInterval is the background health-check period (1s).
	HealthInterval time.Duration
	// HealthFailureThreshold is the number of consecutive failed health checks that turns
	// the instance unhealthy and triggers crash/restart handling (3).
	HealthFailureThreshold int
	// HealthTimeout bounds a single Health RPC made by the background loop and by
	// Instance.Health (500ms).
	HealthTimeout time.Duration
	// StartupTimeout bounds waiting for the first successful Health RPC after spawning a
	// process (5s).
	StartupTimeout time.Duration
	// MaxRestarts is the maximum number of automatic restarts allowed over the lifetime of
	// one Instance. Zero selects the default (3); a negative value means no restarts.
	MaxRestarts int
	// RestartBackoff is the base delay before the first restart; each further attempt
	// doubles it, capped by RestartBackoffMax (200ms).
	RestartBackoff time.Duration
	// RestartBackoffMax caps the exponential restart backoff (5s).
	RestartBackoffMax time.Duration
	// CircuitFailureThreshold is the number of consecutive availability failures that
	// opens the circuit breaker (5).
	CircuitFailureThreshold int
	// CircuitCooldown is how long an open circuit rejects calls before a half-open probe
	// is allowed (5s).
	CircuitCooldown time.Duration
}

func (o Options) withDefaults() Options {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.DefaultTimeout <= 0 {
		o.DefaultTimeout = defaultTimeout
	}
	if o.HealthInterval <= 0 {
		o.HealthInterval = defaultHealthInterval
	}
	if o.HealthFailureThreshold <= 0 {
		o.HealthFailureThreshold = defaultHealthFailureThreshold
	}
	if o.HealthTimeout <= 0 {
		o.HealthTimeout = defaultHealthTimeout
	}
	if o.StartupTimeout <= 0 {
		o.StartupTimeout = defaultStartupTimeout
	}
	switch {
	case o.MaxRestarts == 0:
		o.MaxRestarts = defaultMaxRestarts
	case o.MaxRestarts < 0:
		o.MaxRestarts = 0
	}
	if o.RestartBackoff <= 0 {
		o.RestartBackoff = defaultRestartBackoff
	}
	if o.RestartBackoffMax <= 0 {
		o.RestartBackoffMax = defaultRestartBackoffMax
	}
	if o.RestartBackoffMax < o.RestartBackoff {
		o.RestartBackoffMax = o.RestartBackoff
	}
	if o.CircuitFailureThreshold <= 0 {
		o.CircuitFailureThreshold = defaultCircuitFailureThreshold
	}
	if o.CircuitCooldown <= 0 {
		o.CircuitCooldown = defaultCircuitCooldown
	}
	return o
}

// HookPolicy mirrors the Manifest hook fields relevant to the runtime:
// timeoutMs (clamped to 1..2000 per Sidecar RPC v1) and onFailure (use_default | reject).
type HookPolicy struct {
	TimeoutMs int    `json:"timeoutMs,omitempty"`
	OnFailure string `json:"onFailure,omitempty"`
}

// Spec describes one sidecar instance to launch.
type Spec struct {
	// InstallationID uniquely identifies the extension installation and the instance in
	// the supervisor registry. Required.
	InstallationID string
	// TenantID is carried for logging/diagnostics only (no cross-tenant access here).
	TenantID string
	// Command is the argv executed directly (never through a shell). Required, non-empty.
	Command []string
	// Env is merged into the child environment. Reserved keys SIDECAR_ADDR, PORT and
	// SIDECAR_TOKEN are ignored so the caller cannot hijack the injected address/token.
	Env map[string]string
	// WorkDir is the child working directory (empty inherits the supervisor's cwd).
	WorkDir string
	// Healthcheck is the manifest HTTP health path (default "/healthz"). It is recorded
	// for diagnostics only: health probing always uses the Sidecar RPC v1 Health method.
	Healthcheck string
	// TimeoutMs is the runtime timeout used for DeliverEvent and as the fallback for hooks
	// without timeoutMs. Zero selects Options.DefaultTimeout (3s). Valid range 1..60000.
	TimeoutMs int
	// MaxConcurrency caps concurrent InvokeHook/DeliverEvent calls. Zero selects 4.
	MaxConcurrency int
	// Hooks declares the hooks the extension may be invoked with, keyed by hook name.
	Hooks map[string]HookPolicy
}

// normalizeSpec validates spec and returns a defensive copy with defaults applied.
func normalizeSpec(spec Spec, opts Options) (Spec, error) {
	out := Spec{
		InstallationID: spec.InstallationID,
		TenantID:       spec.TenantID,
		WorkDir:        spec.WorkDir,
	}
	if strings.TrimSpace(out.InstallationID) == "" {
		return Spec{}, fmt.Errorf("%w: installationId is required", ErrInvalidSpec)
	}
	if len(spec.Command) == 0 || strings.TrimSpace(spec.Command[0]) == "" {
		return Spec{}, fmt.Errorf("%w: command is required", ErrInvalidSpec)
	}
	out.Command = append([]string(nil), spec.Command...)

	out.Healthcheck = spec.Healthcheck
	if out.Healthcheck == "" {
		out.Healthcheck = "/healthz"
	}
	if !strings.HasPrefix(out.Healthcheck, "/") || strings.ContainsAny(out.Healthcheck, " \t\r\n") {
		return Spec{}, fmt.Errorf("%w: healthcheck must be an absolute path without whitespace", ErrInvalidSpec)
	}

	if spec.TimeoutMs < 0 || spec.TimeoutMs > maxRuntimeTimeoutMs {
		return Spec{}, fmt.Errorf("%w: timeoutMs must be within 0..%d", ErrInvalidSpec, maxRuntimeTimeoutMs)
	}
	out.TimeoutMs = spec.TimeoutMs
	if out.TimeoutMs == 0 {
		out.TimeoutMs = int(opts.DefaultTimeout / time.Millisecond)
		if out.TimeoutMs < 1 {
			out.TimeoutMs = 1
		}
	}

	if spec.MaxConcurrency < 0 {
		return Spec{}, fmt.Errorf("%w: maxConcurrency must be >= 0", ErrInvalidSpec)
	}
	out.MaxConcurrency = spec.MaxConcurrency
	if out.MaxConcurrency == 0 {
		out.MaxConcurrency = defaultMaxConcurrency
	}

	out.Env = make(map[string]string, len(spec.Env))
	for k, v := range spec.Env {
		if k == "" || reservedEnvKeys[k] {
			continue
		}
		out.Env[k] = v
	}

	out.Hooks = make(map[string]HookPolicy, len(spec.Hooks))
	for name, policy := range spec.Hooks {
		if strings.TrimSpace(name) == "" {
			return Spec{}, fmt.Errorf("%w: hook name is required", ErrInvalidSpec)
		}
		if policy.TimeoutMs < 0 {
			return Spec{}, fmt.Errorf("%w: hook %q timeoutMs must be >= 0", ErrInvalidSpec, name)
		}
		if policy.OnFailure == "" {
			policy.OnFailure = OnFailureUseDefault
		}
		if policy.OnFailure != OnFailureUseDefault && policy.OnFailure != OnFailureReject {
			return Spec{}, fmt.Errorf("%w: hook %q onFailure %q must be %q or %q", ErrInvalidSpec, name, policy.OnFailure, OnFailureUseDefault, OnFailureReject)
		}
		out.Hooks[name] = policy
	}
	return out, nil
}

// hookTimeout returns the effective hook timeout clamped to Sidecar RPC v1 deadlineMs
// constraints (1..2000ms). The same value is sent as deadlineMs and used for the call
// context timeout.
func (i *Instance) hookTimeout(policy HookPolicy) time.Duration {
	ms := policy.TimeoutMs
	if ms <= 0 {
		ms = i.spec.TimeoutMs
	}
	if ms < minDeadlineMs {
		ms = minDeadlineMs
	}
	if ms > maxDeadlineMs {
		ms = maxDeadlineMs
	}
	return time.Duration(ms) * time.Millisecond
}
