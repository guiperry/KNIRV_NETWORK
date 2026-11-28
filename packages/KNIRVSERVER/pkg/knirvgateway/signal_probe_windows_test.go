//go:build windows

package knirvgateway

import "errors"

// signalProbe has no kill(pid, 0) on Windows. It always reports "not signalable", so
// liveness checks built on it read as gone. The tests that use it are unix-only in
// practice (they run sh and /proc); this file only keeps the package compiling.
func signalProbe(pid int) error {
	return errors.New("signal probe is unix-only")
}
