//go:build windows

package pidstop

import (
	"errors"
	"syscall"
)

// errUnsupportedWindows is returned for every pid record stop on Windows.
// Windows has no /proc identity check and no kill(2), so a recorded process is
// never signalled there.
var errUnsupportedWindows = errors.New("pidstop: stopping a recorded process is not supported on windows")

// killSignal refuses on Windows. StopRecorded returns refuseUnsupported first.
func killSignal(pid int, sig syscall.Signal) error {
	return errUnsupportedWindows
}

// refuseUnsupported makes StopRecorded refuse before it reads or removes a record.
func refuseUnsupported() error {
	return errUnsupportedWindows
}
