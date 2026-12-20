//go:build windows

package models

import (
	"os"
	"os/exec"
)

// Windows has neither Unix process groups nor syscall.Kill. Keep launch defaults
// and let the native process API terminate the direct child.
func configureChildProcess(cmd *exec.Cmd) {}
func terminateChild(cmd *exec.Cmd) error  { return cmd.Process.Signal(os.Interrupt) }
func killChild(cmd *exec.Cmd) error       { return cmd.Process.Kill() }
