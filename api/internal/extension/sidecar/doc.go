// Package sidecar implements the NiceShoply Sidecar Extension Supervisor (M2-01c).
//
// It supervises sidecar extensions as independent OS processes speaking the Sidecar RPC v1
// HTTP JSON protocol. Only the Go standard library is used: third-party extension code is
// never loaded into the main process. The supervisor owns process start, short-lived token
// injection, health checks, timeouts, concurrency limits (semaphore), circuit breaking,
// automatic restarts with exponential backoff, the Kill Switch (Disable) and graceful
// shutdown. The instance registry is keyed by installation ID.
package sidecar
