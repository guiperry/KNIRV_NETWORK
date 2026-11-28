//go:build windows

package pidstop

import (
	"errors"
	"syscall"
)

// errUnsupportedWindows is returned by every pid record operation on Windows. Windows
// has no /proc identity check and no kill(2), so pid records are never signalled there.
var errUnsupportedWindows = errors.New("pidstop: pid records are not supported on windows")

// killSignal refuses on Windows: StopRecorded never reaches it because the run dir
// owner check (fileOwnerUID) already refuses every record on Windows.
func killSignal(pid int, sig syscall.Signal) error {
	return errUnsupportedWindows
}
