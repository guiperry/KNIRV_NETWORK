//go:build windows

package pidstop

import (
	"os"
)

// fileOwnerUID reports no owner on Windows. checkRunDirAs then refuses the run dir, so
// no pid record is read, written or signalled there.
func fileOwnerUID(fi os.FileInfo) (uint32, bool) {
	return 0, false
}

// openNoFollow refuses on Windows: pid records are never opened there.
func openNoFollow(path string) (*os.File, error) {
	return nil, errUnsupportedWindows
}
