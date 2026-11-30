package knirvgateway

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// With no pid record, the stale check returns nil and signals nothing, on every platform.
func TestKillStaleGatewayNoRecordReturnsNil(t *testing.T) {
	if err := killStaleGateway(privateRunTempDir(t)); err != nil {
		t.Fatalf("killStaleGateway with no record = %v, want nil", err)
	}
}

// A symbolic link at the record name is Refused on linux and darwin: the stale check returns an
// error (so the manager does not start a second instance), and the link and its target are left
// alone. The record names this test process, which is never signalled. On Windows the platform
// gate refuses every record, so the same error is returned there.
func TestKillStaleGatewaySymlinkRecordRefused(t *testing.T) {
	dir := privateRunTempDir(t)
	target := filepath.Join(dir, "target.pid")
	if err := os.WriteFile(target, []byte(fmt.Sprintf("%d\nchild\n1\n", os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, gatewayRecord+".pid")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}
	if err := killStaleGateway(dir); err == nil {
		t.Fatal("stale check with a symlinked record = nil, want an error (Refused)")
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlinked record removed or replaced: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("symlink target removed: %v", err)
	}
}
