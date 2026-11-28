//go:build windows

package knirvgateway

import "io/fs"

// fileOwnerUID reports no owner on windows: the uid rule cannot be applied there, so every
// token file and token directory check refuses (fail closed). The gateway then starts
// without a tunnel token on windows.
func fileOwnerUID(fi fs.FileInfo) (int, bool) {
	return 0, false
}
