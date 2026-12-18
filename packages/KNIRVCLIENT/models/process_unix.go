//go:build !windows

package models

import (
	"os/exec"
	"syscall"
)

func configureChildProcess(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
func terminateChild(cmd *exec.Cmd) error  { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
func killChild(cmd *exec.Cmd) error       { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
