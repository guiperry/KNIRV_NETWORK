//go:build windows

package knirvgateway

import (
	"os"
	"syscall"
)

// newProcessGroupAttr has no process-group setting on Windows: the agent starts without one.
func newProcessGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}

// killProcessGroup kills the agent process on Windows. Windows has no process groups and
// no kill(-pid), so only the process itself is terminated.
func killProcessGroup(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}
