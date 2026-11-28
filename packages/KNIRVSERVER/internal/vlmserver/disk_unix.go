//go:build !windows

package vlmserver

import (
	"path/filepath"
	"syscall"
)

// diskFree returns the free bytes on the filesystem that holds path, or 0 if unknown.
func diskFree(path string) uint64 {
	var st syscall.Statfs_t
	dir := path
	for dir != "" && dir != "/" {
		if err := syscall.Statfs(dir, &st); err == nil {
			return st.Bavail * uint64(st.Bsize)
		}
		dir = filepath.Dir(dir)
	}
	if err := syscall.Statfs("/", &st); err == nil {
		return st.Bavail * uint64(st.Bsize)
	}
	return 0
}
