//go:build !windows

package knirvgraph

import "syscall"

// signalChild sends sig to pid with kill(2). It is only reached for a pid that
// isOwnedChild has just confirmed.
func signalChild(pid int, sig syscall.Signal) error {
	return syscall.Kill(pid, sig)
}

// stopSupported reports that stale KNIRVGRAPH children can be stopped on this platform.
func stopSupported() error {
	return nil
}
