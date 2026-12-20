//go:build !windows

package services

import (
	"os/exec"
	"syscall"
)

// DetachProc puts cmd into a new session so it is not a member of the
// calling terminal's process group.  When the terminal closes and sends
// SIGHUP, the detached child is unaffected.
func DetachProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// KillProcessGroup force-kills the process group led by pid.
func KillProcessGroup(pid int) error {
	return syscall.Kill(-pid, syscall.SIGKILL)
}
