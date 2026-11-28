//go:build !windows

package knirvbao

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// F1: a permissive umask must not leak the credentials with a looser mode.
func TestWriteRecoveryEnvRespectsPermissiveUmask(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	dir := t.TempDir()
	if _, err := writeRecoveryEnv(dir, "", "tok", nil); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "openbao.env"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("recovery env not 0600 under umask 0: %04o", info.Mode().Perm())
	}
}
