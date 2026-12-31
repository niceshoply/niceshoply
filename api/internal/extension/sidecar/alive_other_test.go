//go:build !unix && !windows

package sidecar

func processAlive(pid int) bool { return false }
