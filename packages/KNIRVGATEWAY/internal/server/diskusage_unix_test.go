//go:build !windows

package server

import (
	"path/filepath"
	"syscall"
	"testing"
)

// TestDiskUsageMatchesStatfs: diskUsage reports Blocks*Bsize as total and Bavail*Bsize as
// available (not Bfree, which includes blocks reserved for root).
func TestDiskUsageMatchesStatfs(t *testing.T) {
	dir := t.TempDir()
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		t.Skipf("statfs unavailable: %v", err)
	}
	total, avail, ok := diskUsage(dir)
	if !ok {
		t.Fatalf("diskUsage(%s) ok=false for an existing dir", dir)
	}
	if want := st.Blocks * uint64(st.Bsize); total != want {
		t.Fatalf("total = %d, want Blocks*Bsize = %d", total, want)
	}
	if want := st.Bavail * uint64(st.Bsize); avail != want {
		t.Fatalf("available = %d, want Bavail*Bsize = %d", avail, want)
	}
}

// TestDiskUsageMissingPathIsNotOK: a missing path is reported as not ok, so the disk block is omitted.
func TestDiskUsageMissingPathIsNotOK(t *testing.T) {
	if _, _, ok := diskUsage(filepath.Join(t.TempDir(), "missing")); ok {
		t.Fatal("diskUsage ok=true for a missing path")
	}
}
