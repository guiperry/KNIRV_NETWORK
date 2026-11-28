//go:build windows

package knirvulora

import (
	"errors"
	"syscall"
)

// newProcessGroupAttr has no process-group setting on Windows.
func newProcessGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}

// errGroupSignalWindows is returned because Windows has no process-group signals. The caller
// (killGroup) then falls back to signalling the process alone.
var errGroupSignalWindows = errors.New("knirvulora: process-group signals are not supported on windows")

// signalGroup always fails on Windows, so killGroup falls back to Process.Signal.
func signalGroup(pid int, sig syscall.Signal) error {
	return errGroupSignalWindows
}
