package sidecar

import (
	"context"
	"errors"
	"fmt"
)

// Sentinel errors returned by the supervisor and instances. Callers can test them with
// errors.Is; wrapped errors preserve the sentinel via %w.
var (
	// ErrDisabled is returned by every call once the instance has been disabled by the
	// Kill Switch (Disable/Shutdown). It is never replaced by an onFailure fallback.
	ErrDisabled = errors.New("sidecar: instance disabled")
	// ErrCircuitOpen is returned when the circuit breaker is open (or a half-open probe is
	// already in flight) and the hook policy is reject. InvokeHook with onFailure=use_default
	// returns a Fallback result instead.
	ErrCircuitOpen = errors.New("sidecar: circuit open")
	// ErrBusy is returned immediately when MaxConcurrency calls are already in flight.
	ErrBusy = errors.New("sidecar: concurrency limit reached")
	// ErrConcurrencyLimit is an alias of ErrBusy.
	ErrConcurrencyLimit = ErrBusy
	// ErrTimeout matches both the supervisor timeout sentinel and context.DeadlineExceeded.
	ErrTimeout = fmt.Errorf("sidecar: timeout: %w", context.DeadlineExceeded)
	// ErrNotFound is returned by Supervisor.Disable when the installation is unknown.
	ErrNotFound = errors.New("sidecar: instance not found")
	// ErrInstanceExists is returned by Supervisor.Start when an active instance already
	// exists for the installation ID (only disabled/failed entries may be replaced).
	ErrInstanceExists = errors.New("sidecar: instance already exists")
	// ErrStartFailed is returned by Supervisor.Start when the child process cannot be
	// spawned or does not become healthy within StartupTimeout. The process is killed and
	// reaped before returning and the instance is not registered.
	ErrStartFailed = errors.New("sidecar: start failed")
	// ErrUnavailable is returned when the instance has no usable process (starting,
	// restarting, failed) or a transport/protocol failure occurred talking to it.
	ErrUnavailable = errors.New("sidecar: instance unavailable")
	// ErrPermissionDenied maps Sidecar RPC error code PERMISSION_DENIED.
	ErrPermissionDenied = errors.New("sidecar: permission denied")
	// ErrHookNotDeclared is returned by InvokeHook for hooks absent from Spec.Hooks.
	ErrHookNotDeclared = errors.New("sidecar: hook not declared")
	// ErrEventRejected is returned by DeliverEvent when the extension answered
	// accepted=false successfully (delivery retry is the Outbox's responsibility).
	ErrEventRejected = errors.New("sidecar: event rejected")
	// ErrInvalidSpec is returned by Supervisor.Start for an invalid Spec.
	ErrInvalidSpec = errors.New("sidecar: invalid spec")
	// ErrInvalidArgument is returned for caller-supplied invalid arguments (for example a
	// hook input that is not valid JSON).
	ErrInvalidArgument = errors.New("sidecar: invalid argument")
)

// Sidecar RPC error codes (wire contract v1) used for classification.
const (
	rpcCodePermissionDenied = "PERMISSION_DENIED"
	rpcCodeDeadlineExceeded = "DEADLINE_EXCEEDED"
	rpcCodeInvalidArgument  = "INVALID_ARGUMENT"
	rpcCodeInternal         = "INTERNAL"
	rpcCodeUnavailable      = "UNAVAILABLE"
	rpcCodeResourceExh      = "RESOURCE_EXHAUSTED"
)

// RPCError is a structured error returned by the sidecar over Sidecar RPC v1.
type RPCError struct {
	Code    string
	Message string
	Status  int
}

func (e *RPCError) Error() string { return e.Code + ": " + e.Message }

// Is maps well-known RPC error codes to the supervisor sentinel errors.
func (e *RPCError) Is(target error) bool {
	switch e.Code {
	case rpcCodePermissionDenied:
		return target == ErrPermissionDenied
	case rpcCodeDeadlineExceeded:
		return target == ErrTimeout || target == context.DeadlineExceeded
	case rpcCodeUnavailable, rpcCodeResourceExh:
		return target == ErrUnavailable
	}
	return false
}

// transportError marks a failure to reach the extension process (dial, connection reset,
// EOF). It maps to ErrUnavailable and counts as an availability failure for the breaker.
type transportError struct{ err error }

func (e *transportError) Error() string { return "sidecar transport error: " + e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }
func (e *transportError) Is(target error) bool {
	return target == ErrUnavailable
}

// protocolError marks a malformed HTTP/JSON response from the extension process. It maps
// to ErrUnavailable and counts as an availability failure for the breaker.
type protocolError struct{ msg string }

func (e *protocolError) Error() string { return "sidecar protocol error: " + e.msg }
func (e *protocolError) Is(target error) bool {
	return target == ErrUnavailable
}

// failureKind classifies an RPC invocation failure.
type failureKind int

const (
	failureOther failureKind = iota
	failureTimeout
	failureTransport
	failureServer
	failurePermission
	failureClient
)

// countsForCircuit reports whether the failure reflects extension availability and thus
// advances the circuit breaker. PERMISSION_DENIED/INVALID_ARGUMENT mean the process
// answered, so they are not availability failures.
func (k failureKind) countsForCircuit() bool {
	return k == failureTimeout || k == failureTransport || k == failureServer
}

func classifyFailure(err error) failureKind {
	if err == nil {
		return failureOther
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case rpcCodePermissionDenied:
			return failurePermission
		case rpcCodeDeadlineExceeded:
			return failureTimeout
		case rpcCodeInternal, rpcCodeUnavailable, rpcCodeResourceExh, "UNIMPLEMENTED":
			return failureServer
		case rpcCodeInvalidArgument, "NOT_FOUND", "FAILED_PRECONDITION", "OUT_OF_RANGE":
			return failureClient
		}
		if rpcErr.Status >= 500 {
			return failureServer
		}
		if rpcErr.Status >= 400 {
			return failureClient
		}
		return failureServer
	}
	if errors.Is(err, ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return failureTimeout
	}
	if errors.Is(err, context.Canceled) {
		return failureOther
	}
	if errors.Is(err, ErrUnavailable) {
		return failureTransport
	}
	return failureTransport
}
