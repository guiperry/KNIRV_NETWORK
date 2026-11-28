//go:build !windows

package knirvulora

import "syscall"

// signalProbe is kill(pid, 0): nil while pid exists and may be signalled.
func signalProbe(pid int) error {
	return syscall.Kill(pid, 0)
}
