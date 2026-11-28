//go:build windows

package server

// diskUsage reports no disk figures on Windows, where syscall.Statfs does not exist.
// The metrics endpoint then omits the disk block, as it does when statfs fails on unix.
func diskUsage(path string) (total, available uint64, ok bool) {
	return 0, 0, false
}
