//go:build unix

package cloudflare

import (
	"os"
	"syscall"
)

// tunnelTokenOwnerCheckSupported is true where the file owner uid is available.
const tunnelTokenOwnerCheckSupported = true

// tunnelTokenFileUID returns the owner uid of the file described by fi. ok is
// false when fi carries no unix stat data. It is a variable so tests can stand
// in for a file owner without root. Tests that swap it must not call t.Parallel;
// use stubFileUID, which restores it with t.Cleanup.
var tunnelTokenFileUID = func(fi os.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
