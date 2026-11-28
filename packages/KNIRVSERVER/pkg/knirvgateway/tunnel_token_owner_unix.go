//go:build !windows

package knirvgateway

import (
	"io/fs"
	"syscall"
)

// fileOwnerUID returns the owner uid of a file from its stat record. ok is false when the
// record carries no uid. On windows the owner is not reported this way, so the token checks
// refuse and the gateway starts without a tunnel token (see tunnel_token_owner_windows.go).
func fileOwnerUID(fi fs.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
