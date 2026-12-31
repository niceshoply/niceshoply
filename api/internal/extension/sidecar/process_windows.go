//go:build windows

package sidecar

import "os/exec"

// configureProcessGroup is a no-op on Windows: the supervisor kills only the direct child
// process (grandchildren are not tracked; Windows Job Objects are a documented follow-up).
func configureProcessGroup(cmd *exec.Cmd) {}

func terminateProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
