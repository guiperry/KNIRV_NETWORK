package knirvgateway

import (
	"os"
	"testing"
)

// privateRunTempDir returns a fresh temp dir with mode 0700. t.TempDir creates it with the
// umask-derived mode (0775 under umask 002), which the run dir check refuses.
func privateRunTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}
