//go:build !windows

package pidstop

import "syscall"

// killSignal sends sig to pid with the kernel's kill(2). It is the production Signal
// used by DefaultOps on every non-Windows platform.
func killSignal(pid int, sig syscall.Signal) error {
	return syscall.Kill(pid, sig)
}

// refuseUnsupported returns nil: pid records are supported on this platform.
func refuseUnsupported() error {
	return nil
}
