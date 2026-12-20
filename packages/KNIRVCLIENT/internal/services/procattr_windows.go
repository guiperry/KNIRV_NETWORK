//go:build windows

package services

import (
	"os/exec"
	"syscall"
)

const detachedProcess = 0x00000008 // CREATE_DETACHED_PROCESS — no console window

// DetachProc creates a new process group with no inherited console on Windows,
// so the GUI monitor is not terminated when the installer terminal closes.
func DetachProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | detachedProcess,
	}
}
