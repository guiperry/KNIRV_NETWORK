//go:build !windows

package knirvagent

import (
	"os"
	"syscall"
)

// processAlive reports whether proc is still running. On unix, signal 0 is the
// existence probe: it delivers nothing and fails once the process has exited.
func processAlive(proc *os.Process) bool {
	return proc.Signal(syscall.Signal(0)) == nil
}
