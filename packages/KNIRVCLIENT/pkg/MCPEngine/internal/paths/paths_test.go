package paths

import (
	"os"
	"testing"
)

func TestGetAppDataDir(t *testing.T) {
	dir, err := GetAppDataDir()
	if err != nil {
		t.Fatalf("GetAppDataDir failed: %v", err)
	}
	if dir == "" {
		t.Fatal("expected non-empty dir")
	}
}

func TestGetMCPServersDir(t *testing.T) {
	dir, err := GetMCPServersDir()
	if err != nil {
		t.Fatalf("GetMCPServersDir failed: %v", err)
	}
	if dir == "" {
		t.Fatal("expected non-empty dir")
	}
}

func TestGetDBPath(t *testing.T) {
	p, err := GetDBPath()
	if err != nil {
		t.Fatalf("GetDBPath failed: %v", err)
	}
	if p == "" {
		t.Fatal("expected non-empty path")
	}
}

func TestEnsureDir(t *testing.T) {
	tmp := t.TempDir()
	testDir := tmp + "/test/subdir"
	err := EnsureDir(testDir)
	if err != nil {
		t.Fatalf("EnsureDir failed: %v", err)
	}
	if _, err := os.Stat(testDir); os.IsNotExist(err) {
		t.Fatal("directory was not created")
	}
}

func TestEnsureAppDataDirs(t *testing.T) {
	err := EnsureAppDataDirs()
	if err != nil {
		t.Fatalf("EnsureAppDataDirs failed: %v", err)
	}
}

func TestEnsureDir_EmptyPath(t *testing.T) {
	err := EnsureDir("")
	if err == nil {
		t.Fatal("expected error for empty path")
	}
}

func TestEnsureDir_Existing(t *testing.T) {
	tmp := t.TempDir()
	err := EnsureDir(tmp)
	if err != nil {
		t.Fatalf("EnsureDir on existing dir failed: %v", err)
	}
}
