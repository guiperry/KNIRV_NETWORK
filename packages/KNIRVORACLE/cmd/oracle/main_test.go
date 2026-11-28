package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveSocketPathPrefersEnvWhenFlagIsDefault(t *testing.T) {
	t.Setenv("ORACLE_SOCKET_PATH", "/tmp/oracle-from-env.sock")

	got, err := resolveSocketPath("/var/run/knirv/oracle.sock")
	if err != nil {
		t.Fatalf("resolveSocketPath() error = %v", err)
	}
	if got != "/tmp/oracle-from-env.sock" {
		t.Fatalf("resolveSocketPath() = %q, want env path", got)
	}
}

func TestResolveSocketPathFallsBackToAppDataDir(t *testing.T) {
	xdgDataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdgDataHome)
	t.Setenv("ORACLE_SOCKET_PATH", "")

	got, err := resolveSocketPath("/var/run/knirv/oracle.sock")
	if err != nil {
		t.Fatalf("resolveSocketPath() error = %v", err)
	}

	want := filepath.Join(xdgDataHome, "knirvserver", "sockets", "oracle.sock")
	if got != want {
		t.Fatalf("resolveSocketPath() = %q, want %q", got, want)
	}
}

func setOracleTestAppDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("KNIRV_APP_DATA_DIR", dir)
	t.Setenv("ORACLE_SOCKET_PATH", "")
	t.Setenv("ORACLE_INTERNAL_SOCKET_PATH", "")
	return dir
}

func TestOraclePublicAndInternalSocketsShareOneDirectory(t *testing.T) {
	appDataDir := setOracleTestAppDataDir(t)

	public, err := resolveSocketPath(oracleLegacyPublicSocket)
	if err != nil {
		t.Fatal(err)
	}
	internal, err := resolveOracleSocketPath(oracleLegacyInternalSocket, oracleInternalSocketEnv, oracleInternalSocketName, oracleLegacyInternalSocket)
	if err != nil {
		t.Fatal(err)
	}

	wantDir := filepath.Join(appDataDir, oracleSocketDirName)
	if filepath.Dir(public) != wantDir || filepath.Dir(internal) != wantDir {
		t.Fatalf("socket dirs = (%q, %q), want both %q", filepath.Dir(public), filepath.Dir(internal), wantDir)
	}
	if filepath.Base(internal) != "oracle-internal.sock" {
		t.Fatalf("internal socket name = %q, want oracle-internal.sock", filepath.Base(internal))
	}
}

func TestOracleInternalSocketEnvAndExplicitFlag(t *testing.T) {
	_ = setOracleTestAppDataDir(t)

	t.Setenv("ORACLE_INTERNAL_SOCKET_PATH", "/tmp/oracle-internal-from-env.sock")
	got, err := resolveOracleSocketPath(oracleLegacyInternalSocket, oracleInternalSocketEnv, oracleInternalSocketName, oracleLegacyInternalSocket)
	if err != nil {
		t.Fatal(err)
	}
	if got != "/tmp/oracle-internal-from-env.sock" {
		t.Fatalf("internal env path = %q, want env value", got)
	}

	got, err = resolveOracleSocketPath("/tmp/oracle-internal-explicit.sock", oracleInternalSocketEnv, oracleInternalSocketName, oracleLegacyInternalSocket)
	if err != nil {
		t.Fatal(err)
	}
	if got != "/tmp/oracle-internal-explicit.sock" {
		t.Fatalf("internal explicit path = %q, want flag value", got)
	}
}

func TestOracleSocketDirectoryAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sockets")
	if err := ensureOracleSocketDir(dir); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0700 {
		t.Fatalf("socket dir mode = %o, want 700", perm)
	}

	socket := filepath.Join(dir, "oracle.sock")
	if err := os.WriteFile(socket, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := setOracleSocketPermissions(socket); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(socket)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("socket mode = %o, want 600", perm)
	}
}

// F3: a directory this code creates is private (0700).
func TestEnsureOracleSocketDirCreatesPrivateDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "app", "sockets")
	if err := ensureOracleSocketDir(dir); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0700 {
		t.Fatalf("created socket dir mode = %o, want 700", perm)
	}
}

// F3/F2: an existing shared sockets directory keeps its mode. Other services'
// sockets live there, so it must not be chmodded.
func TestEnsureOracleSocketDirLeavesExistingDirMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sockets")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil { // Mkdir is subject to umask
		t.Fatal(err)
	}
	if err := ensureOracleSocketDir(dir); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0755 {
		t.Fatalf("existing shared socket dir mode = %o, want 755 unchanged", perm)
	}
}

func TestEnsureOracleSocketDirRejectsNonDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sockets")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := ensureOracleSocketDir(path); err == nil {
		t.Fatal("ensureOracleSocketDir() on a regular file = nil, want error")
	}
}

// A Stat error other than not-exist must propagate instead of being ignored.
func TestEnsureOracleSocketDirPropagatesStatError(t *testing.T) {
	base := t.TempDir()
	locked := filepath.Join(base, "locked")
	if err := os.Mkdir(locked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0700)

	if err := ensureOracleSocketDir(filepath.Join(locked, "sockets")); err == nil {
		t.Fatal("ensureOracleSocketDir() under unreadable parent = nil, want stat error")
	}
}
