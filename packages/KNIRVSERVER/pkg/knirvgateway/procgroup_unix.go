//go:build !windows

package knirvgateway

import "syscall"

// newProcessGroupAttr starts the child in its own process group, so a stop can signal
// the whole group (the agent may run helpers of its own).
func newProcessGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// killProcessGroup sends SIGKILL to process group pid (kill(2) with -pid).
func killProcessGroup(pid int) error {
	return syscall.Kill(-pid, syscall.SIGKILL)
}
