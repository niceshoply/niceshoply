//go:build unix

package sidecar

import (
	"errors"
	"syscall"
)

// processAlive reports whether pid refers to a live (non-zombie) process. Killed helper
// processes are always reaped by the supervisor's cmd.Wait goroutine before assertions run.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}
