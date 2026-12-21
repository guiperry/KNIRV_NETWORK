//go:build windows

package services

import "os/exec"

// stopProcess kills the child process. Windows has no process-group signal
// here, so grandchildren are not reaped by this call.
func stopProcess(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
