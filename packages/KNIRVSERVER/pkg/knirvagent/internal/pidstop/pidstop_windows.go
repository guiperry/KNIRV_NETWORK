//go:build windows

package pidstop

import (
	"errors"
	"os"
	"syscall"
)

// errUnsupportedWindows is returned for every pid record stop on Windows. Windows has no
// /proc identity check and no kill(2), so a recorded process is never signalled there.
var errUnsupportedWindows = errors.New("pidstop: stopping a recorded process is not supported on windows")

// killSignal refuses on Windows. StopRecorded never reaches it: refuseUnsupported
// returns first.
func killSignal(pid int, sig syscall.Signal) error {
	return errUnsupportedWindows
}

// refuseUnsupported makes StopRecorded refuse on Windows before it reads or removes any record.
func refuseUnsupported() error {
	return errUnsupportedWindows
}

// openNoFollow refuses on Windows: pid records are never opened there. StopRecorded
// returns at refuseUnsupported first, so this is not reached.
func openNoFollow(path string) (*os.File, error) {
	return nil, errUnsupportedWindows
}
