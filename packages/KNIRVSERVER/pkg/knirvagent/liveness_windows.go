//go:build windows

package knirvagent

import (
	"os"
	"syscall"
)

// On Windows, os.Process.Signal only accepts os.Kill, so the signal-0 probe used on
// unix reports every live process as gone. Liveness is asked of the OS directly.
const (
	windowsProcessQueryLimitedInformation = 0x1000
	windowsStillActive                    = 259 // STILL_ACTIVE: GetExitCodeProcess value of a running process
	windowsErrorInvalidParameter          = 87  // OpenProcess: no process has this pid
)

// Known gap (low severity, not reachable today): this probe does not check whether the
// Go process handle was already released by cmd.Wait. On Windows a reused pid would then
// read as alive. Unix does not have this problem: Signal fails once Wait has run. Only
// probe agents that have not been waited. Before any new caller is added, AgentManager
// needs a done flag set on the Wait path, and that flag must gate the probe.
//
// processAlive reports whether proc is still running. It fails safe: when the answer
// cannot be determined (access denied, handle or query failure) the process is treated
// as alive, so a live agent is never reaped. Only a pid that does not exist, or an exit
// code other than STILL_ACTIVE, counts as gone.
func processAlive(proc *os.Process) bool {
	if proc == nil {
		return false
	}
	h, err := syscall.OpenProcess(windowsProcessQueryLimitedInformation, false, uint32(proc.Pid))
	if err != nil {
		if errno, ok := err.(syscall.Errno); ok && uintptr(errno) == windowsErrorInvalidParameter {
			return false
		}
		return true
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	return code == windowsStillActive
}
