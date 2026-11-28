//go:build !windows

package transactionchain

import "syscall"

// newProcessGroupAttr starts a child in its own process group, so Stop can signal the
// whole group with signalProcessGroup.
func newProcessGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// signalProcessGroup sends sig to the process group led by pid (kill(-pid, sig)).
func signalProcessGroup(pid int, sig syscall.Signal) error {
	return syscall.Kill(-pid, sig)
}
