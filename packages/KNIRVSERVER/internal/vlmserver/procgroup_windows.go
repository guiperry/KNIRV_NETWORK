//go:build windows

package vlmserver

import (
	"os"
	"syscall"
)

// newProcessGroupAttr returns empty attributes on Windows, which has no Setpgid. The child
// is started normally and stopped through signalProcessGroup.
func newProcessGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}

// signalProcessGroup stops the process pid on Windows, which has no process groups and no
// SIGTERM delivery. Every signal therefore ends the process, so the graceful SIGTERM window
// in stopChild is skipped on Windows.
func signalProcessGroup(pid int, sig syscall.Signal) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}
