//go:build !windows

package knirvgraph

import (
	"os/exec"
	"syscall"
)

// newTestGroupAttr starts a test child in its own process group, so cleanup can kill the group.
func newTestGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// killTestGroup kills the process group of cmd (kill(2) with -pid). Only a child the test started.
func killTestGroup(cmd *exec.Cmd) {
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
