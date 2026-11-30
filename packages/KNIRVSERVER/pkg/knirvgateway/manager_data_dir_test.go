package knirvgateway

import (
	"os"
	"path/filepath"
	"testing"

	"go.uber.org/zap"
)

// redirectSystemAppDataDir points the system data dir (normally /var/lib/knirvserver) at a
// path under t.TempDir() that does not exist yet, and unsets KNIRV_APP_DATA_DIR. The real
// system dir is never touched.
func redirectSystemAppDataDir(t *testing.T) string {
	t.Helper()
	t.Setenv("KNIRV_APP_DATA_DIR", "")
	orig := gatewaySystemAppDataDir
	dir := filepath.Join(t.TempDir(), "system-knirvserver")
	gatewaySystemAppDataDir = dir
	t.Cleanup(func() { gatewaySystemAppDataDir = orig })
	return dir
}

// NewManager must not create the system app data dir: constructing a Manager has no side
// effects on the filesystem. The default models socket still points inside that dir.
func TestNewManagerDoesNotCreateSystemAppDataDir(t *testing.T) {
	dir := redirectSystemAppDataDir(t)
	m := NewManager(&ManagerConfig{}, zap.NewNop())
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("NewManager created %s (stat err: %v); it must not mkdir at construction", dir, err)
	}
	want := filepath.Join(dir, "sockets", "knirvmodels.sock")
	if m.config.ModelsSocketPath != want {
		t.Fatalf("ModelsSocketPath = %q, want %q", m.config.ModelsSocketPath, want)
	}
}

// The creating resolver still creates the dir; Start uses it before launching anything.
func TestGetGatewayAppDataDirCreatesSystemDirForStart(t *testing.T) {
	dir := redirectSystemAppDataDir(t)
	if got := getGatewayAppDataDir(); got != dir {
		t.Fatalf("getGatewayAppDataDir() = %q, want %q", got, dir)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("getGatewayAppDataDir did not create %s: %v", dir, err)
	}
}
