//go:build !windows

package services

import "os/exec"

// stopProcess signals the child's whole process group. DetachProc puts the
// child in its own group, so grandchildren are signalled too. Errors (such as
// an already-exited process) are returned for the caller to ignore.
func stopProcess(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return KillProcessGroup(cmd.Process.Pid)
}
