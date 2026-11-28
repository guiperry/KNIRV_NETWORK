//go:build windows

package knirvgraph

import (
	"errors"
	"syscall"
)

// errStopUnsupported is returned on Windows: there is no /proc identity check and no
// kill(2), so a stale KNIRVGRAPH cannot be identified or stopped safely.
var errStopUnsupported = errors.New("knirvgraph: stopping a stale process is not supported on windows; pid file kept")

// signalChild is unreachable on Windows: stopSupported refuses first.
func signalChild(pid int, sig syscall.Signal) error {
	return errStopUnsupported
}

// stopSupported refuses on Windows, so killStaleGraph neither signals nor removes the pid file.
func stopSupported() error {
	return errStopUnsupported
}
