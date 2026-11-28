//go:build windows

package knirvgraph

import (
	"os/exec"
	"syscall"
)

// newTestGroupAttr has no process-group setting on Windows.
func newTestGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}

// killTestGroup kills the test child itself on Windows, which has no process groups.
func killTestGroup(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
}
