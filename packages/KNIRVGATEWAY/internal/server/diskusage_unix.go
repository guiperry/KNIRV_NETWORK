//go:build !windows

package server

import "syscall"

// diskUsage returns the total and available bytes of the filesystem holding path.
// ok is false when statfs fails.
func diskUsage(path string) (total, available uint64, ok bool) {
	var disk syscall.Statfs_t
	if err := syscall.Statfs(path, &disk); err != nil {
		return 0, 0, false
	}
	return disk.Blocks * uint64(disk.Bsize), disk.Bavail * uint64(disk.Bsize), true
}
