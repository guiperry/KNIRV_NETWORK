//go:build windows

package transactionchain

import (
	"os"
	"syscall"
)

// newProcessGroupAttr returns empty attributes on Windows, which has no Setpgid.
func newProcessGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}

// signalProcessGroup stops the process pid on Windows, which has no process groups and no
// SIGTERM delivery. Every signal therefore ends the process directly.
func signalProcessGroup(pid int, sig syscall.Signal) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}
