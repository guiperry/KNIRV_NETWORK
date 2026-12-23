package arena

import (
	"context"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPkgArenaHoldsNoTypeScript: acceptance "pkg/arena holds no TypeScript".
func TestPkgArenaHoldsNoTypeScript(t *testing.T) {
	forbidden := map[string]bool{
		".ts": true, ".tsx": true, ".mts": true, ".cts": true,
	}
	forbiddenNames := map[string]bool{
		"package.json": true, "package-lock.json": true, "SUBTREE_SOURCE": true,
		"tsconfig.json": true, "vite.config.ts": true,
	}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "node_modules" {
			t.Errorf("node_modules present: %s", path)
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		if forbidden[filepath.Ext(path)] || forbiddenNames[d.Name()] {
			t.Errorf("TypeScript or Node tree file in pkg/arena: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
}

// TestMakefileHasNoSubtreeCopy: acceptance "remove make arena-sync and SUBTREE_SOURCE".
func TestMakefileHasNoSubtreeCopy(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	s := string(data)
	for _, banned := range []string{"arena-sync", "SUBTREE_SOURCE", "rsync -a --delete"} {
		if strings.Contains(s, banned) {
			t.Errorf("Makefile still contains %q", banned)
		}
	}
	if !strings.Contains(s, "pkg/arena/cmd/arenabuild") {
		t.Errorf("Makefile client-arena does not call arenabuild")
	}
}

// TestPortIsFixed: acceptance "storage survives restart (fixed port)".
func TestPortIsFixed(t *testing.T) {
	if Port != 47102 {
		t.Fatalf("Port = %d, want 47102", Port)
	}
	if Addr != "127.0.0.1:47102" {
		t.Fatalf("Addr = %q, want 127.0.0.1:47102", Addr)
	}
}

// resetServer clears the package-level singleton so Start can be tested.
func resetServer() {
	stopForTest()
}

// TestStartIsIdempotentOnFixedPort: Start returns the same loopback base.
func TestStartIsIdempotentOnFixedPort(t *testing.T) {
	resetServer()
	t.Cleanup(resetServer)
	base1, err := Start()
	if err != nil {
		t.Skipf("port %s unavailable on this host: %v", Addr, err)
	}
	base2, err := Start()
	if err != nil {
		t.Fatalf("second Start: %v", err)
	}
	if base1 != "http://127.0.0.1:47102" || base2 != base1 {
		t.Fatalf("bases %q / %q, want http://127.0.0.1:47102 both", base1, base2)
	}
}

// TestURLUsesFixedPortAndOmitsCredentials: URL shape, pair/gateway params, no token.
func TestURLUsesFixedPortAndOmitsCredentials(t *testing.T) {
	resetServer()
	t.Cleanup(resetServer)
	u, err := URL("https://gateway.example", "pair-123")
	if err != nil {
		t.Skipf("port %s unavailable on this host: %v", Addr, err)
	}
	if !strings.HasPrefix(u, "http://127.0.0.1:47102/arena/?") {
		t.Fatalf("URL %q does not use the fixed port and /arena/ prefix", u)
	}
	if !strings.Contains(u, "pair=pair-123") || !strings.Contains(u, "gateway=") {
		t.Fatalf("URL %q missing pair or gateway", u)
	}
	if strings.Contains(strings.ToLower(u), "token") {
		t.Fatalf("URL must not carry a token: %q", u)
	}
}

// TestStartFailsWithoutKillingPortHolder: a taken port is an error, the holder keeps it.
func TestStartFailsWithoutKillingPortHolder(t *testing.T) {
	resetServer()
	t.Cleanup(resetServer)
	holder, err := net.Listen("tcp", Addr)
	if err != nil {
		t.Skipf("port %s already busy on this host: %v", Addr, err)
	}
	defer holder.Close()
	if _, err := Start(); err == nil {
		t.Fatalf("Start succeeded while port %s was held by another listener", Addr)
	} else if !strings.Contains(err.Error(), Addr) {
		t.Fatalf("error %q does not name %s", err, Addr)
	}
	// The holder must still be accepting: Start must not have replaced or closed it.
	conn, err := net.Dial("tcp", Addr)
	if err != nil {
		t.Fatalf("holder no longer reachable after failed Start: %v", err)
	}
	conn.Close()
}

// TestHandlerWithoutBundleReturns503: failure path, dist holds only .keep.
func TestHandlerWithoutBundleReturns503(t *testing.T) {
	if _, err := fs.Stat(distFS, "dist/index.html"); err == nil {
		t.Skip("bundle is built into dist; this test checks the empty-dist path")
	}
	h, err := Handler()
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/arena/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503 when no bundle is built", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "make client-arena") {
		t.Fatalf("503 body does not tell the operator how to build: %q", rec.Body.String())
	}
}

// TestBuildInfoMissingIsError: failure path, no build record embedded.
func TestBuildInfoMissingIsError(t *testing.T) {
	if _, err := fs.Stat(distFS, "dist/build-info.json"); err == nil {
		t.Skip("build-info.json is embedded; this test checks the missing path")
	}
	if _, err := BuildInfo(); err == nil {
		t.Fatalf("BuildInfo returned no error with no build record")
	}
}

// TestReplaceDirKeepsKeepAndRemovesStale: Build's copy step must not leave stale files.
func TestReplaceDirKeepsKeepAndRemovesStale(t *testing.T) {
	dst := t.TempDir()
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(dst, ".keep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "stale.js"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "index.html"), []byte("<!doctype html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "assets", "app.js"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := replaceDir(dst, src); err != nil {
		t.Fatalf("replaceDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, ".keep")); err != nil {
		t.Errorf(".keep was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "stale.js")); !os.IsNotExist(err) {
		t.Errorf("stale.js survived the rebuild: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "assets", "app.js")); err != nil || string(b) != "new" {
		t.Errorf("nested build output not copied: %v %q", err, b)
	}
}

// TestSourceDirHonoursEnv: KNIRVARENA_DIR overrides the default checkout.
func TestSourceDirHonoursEnv(t *testing.T) {
	t.Setenv("KNIRVARENA_DIR", "/custom/KNIRVARENA")
	if got := SourceDir("../KNIRVARENA"); got != "/custom/KNIRVARENA" {
		t.Fatalf("SourceDir = %q, want env value", got)
	}
	t.Setenv("KNIRVARENA_DIR", "")
	if got := SourceDir("../KNIRVARENA"); got != "../KNIRVARENA" {
		t.Fatalf("SourceDir = %q, want default", got)
	}
}

// TestSourceInfoWithoutGitRecordsUnknown: a checkout without git must not fail the build record.
func TestSourceInfoWithoutGitRecordsUnknown(t *testing.T) {
	dir := t.TempDir()
	info, err := sourceInfo(context.Background(), dir)
	if err != nil {
		t.Fatalf("sourceInfo: %v", err)
	}
	if info.Commit != "unknown" || info.PathCommit != "unknown" {
		t.Fatalf("info = %+v, want unknown commits", info)
	}
}

// TestBuildRejectsMissingSource: failure path, names KNIRVARENA_DIR and runs no npm.
func TestBuildRejectsMissingSource(t *testing.T) {
	_, err := Build(context.Background(), filepath.Join(t.TempDir(), "absent"), t.TempDir())
	if err == nil {
		t.Fatalf("Build succeeded on a missing KNIRVARENA checkout")
	}
	if !strings.Contains(err.Error(), "KNIRVARENA_DIR") {
		t.Fatalf("error %q does not tell the operator to set KNIRVARENA_DIR", err)
	}
}
