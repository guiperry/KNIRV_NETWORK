//go:build !windows

package pidstop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A symbolic link at the record name is refused, never followed: the target is not read,
// nothing is signalled, and neither the link nor the target is removed. The record names
// this test process, which StopRecorded never signals, so a regression that followed the
// link cannot reach another process.
func TestSymlinkRecordRefusedNotFollowed(t *testing.T) {
	dir := privateRunTempDir(t)
	target := filepath.Join(dir, "target.pid")
	if err := os.WriteFile(target, []byte(fmt.Sprintf("%d\nchild\n1\n", os.Getpid())), FileMode); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "child.pid")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}
	ops, signals := refusingOps(nil)
	out, err := StopRecorded(link, ops)
	if out != Refused || !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("symlinked record: outcome %d err %v, want Refused with ELOOP", out, err)
	}
	if len(*signals) != 0 {
		t.Fatalf("signals sent through a symlinked record: %v", *signals)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlinked record removed or replaced: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("symlink target removed: %v", err)
	}
}

// A directory at the record name is a non-regular file: Refused, and the directory is kept.
func TestDirectoryAtRecordNameRefusedNotRemoved(t *testing.T) {
	path := filepath.Join(privateRunTempDir(t), "child.pid")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	ops, signals := refusingOps(nil)
	out, err := StopRecorded(path, ops)
	if out != Refused || err == nil {
		t.Fatalf("directory at record name: outcome %d err %v, want Refused", out, err)
	}
	if len(*signals) != 0 {
		t.Fatalf("signals sent for a directory record: %v", *signals)
	}
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		t.Fatalf("directory at record name removed or replaced: %v", err)
	}
}
