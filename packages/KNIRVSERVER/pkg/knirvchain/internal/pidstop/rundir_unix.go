//go:build !windows

package pidstop

import (
	"os"
	"syscall"
)

// fileOwnerUID returns the owning uid of fi when the platform reports it. ok is false
// when the platform does not expose a uid, and the caller then refuses the run dir.
func fileOwnerUID(fi os.FileInfo) (uint32, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Uid, true
}
