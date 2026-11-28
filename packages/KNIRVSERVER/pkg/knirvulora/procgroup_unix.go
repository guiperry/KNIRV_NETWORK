//go:build !windows

package knirvulora

import "syscall"

// newProcessGroupAttr starts ulorad in its own process group, so Stop can signal the
// whole group (ulorad may run Python engines).
func newProcessGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// signalGroup sends sig to process group pid with kill(2) (-pid).
func signalGroup(pid int, sig syscall.Signal) error {
	return syscall.Kill(-pid, sig)
}
