package installation

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"KNIRVCHAIN/config"
)

func initOps8bResetRoleDataDirCache() {
	roleDataDirMu.Lock()
	roleDataDirCache = map[config.Role]string{}
	roleDataDirWarnOnce = sync.Once{}
	roleDataDirMu.Unlock()
}

func initOps8bCaptureLogs(t *testing.T, fn func()) string {
	t.Helper()
	prev := log.Writer()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	fn()
	return buf.String()
}

func TestInitOps8bRoleDataDirLoggedOnce(t *testing.T) {
	initOps8bResetRoleDataDirCache()
	base := t.TempDir()
	t.Setenv("KNIRV_DATA_DIR", base)

	var first, second string
	out := initOps8bCaptureLogs(t, func() {
		first = resolveRoleDataDir(config.RoleClient)
		second = resolveRoleDataDir(config.RoleClient)
	})
	if first == "" || first != second {
		t.Fatalf("role data dir unstable: %q then %q", first, second)
	}
	if n := strings.Count(out, "Using role-specific data directory:"); n != 1 {
		t.Fatalf("role data dir logged %d times, want 1: %s", n, out)
	}
	if strings.Contains(out, "Could not determine role-specific data directory") {
		t.Fatalf("unexpected warning: %s", out)
	}
}

func TestInitOps8bRoleDataDirWarningOnce(t *testing.T) {
	initOps8bResetRoleDataDirCache()
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
		t.Fatalf("create blocker: %v", err)
	}
	t.Setenv("KNIRV_DATA_DIR", filepath.Join(blocker, "child"))

	var dirs [3]string
	out := initOps8bCaptureLogs(t, func() {
		for i := range dirs {
			dirs[i] = resolveRoleDataDir(config.RoleClient)
		}
	})
	for i, dir := range dirs {
		if dir != "" {
			t.Fatalf("call %d returned %q, want empty on failure", i, dir)
		}
	}
	if n := strings.Count(out, "Could not determine role-specific data directory"); n != 1 {
		t.Fatalf("warning logged %d times, want 1: %s", n, out)
	}
}

func TestInitOps8bErrorNeverReturnsDir(t *testing.T) {
	initOps8bResetRoleDataDirCache()
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
		t.Fatalf("create blocker: %v", err)
	}
	t.Setenv("KNIRV_DATA_DIR", filepath.Join(blocker, "child"))

	if dir := resolveRoleDataDir(config.RoleClient); dir != "" {
		t.Fatalf("error path returned %q, want empty", dir)
	}
}
