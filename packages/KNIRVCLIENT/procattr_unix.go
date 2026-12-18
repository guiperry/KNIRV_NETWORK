//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// detachProc puts cmd into a new session so it is not a member of the
// calling terminal's process group.  When the terminal closes and sends
// SIGHUP, the detached child is unaffected.
func detachProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// killProcessGroup force-kills the process group led by pid.
func killProcessGroup(pid int) error {
	return syscall.Kill(-pid, syscall.SIGKILL)
}
