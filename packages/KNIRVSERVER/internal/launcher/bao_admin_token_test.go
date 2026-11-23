package launcher

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"knirvulora"
)

// fix1FakeToken is a FAKE admin token. It never leaves the test process.
const fix1FakeToken = "fake-admin-token-q87-fix1-not-real"

// setBaoAdminTokenForTest installs a FAKE token as the launcher's captured value for one
// test and restores the previous value afterwards.
func setBaoAdminTokenForTest(t *testing.T, v string) {
	t.Helper()
	prev := launcherBaoAdminToken
	launcherBaoAdminToken = v
	t.Cleanup(func() { launcherBaoAdminToken = prev })
}

// TestFix1StartupScrubRemovesEnvAndCaptures: after the startup scrub the process
// environment no longer carries the token, and the accessor still returns it.
func TestFix1StartupScrubRemovesEnvAndCaptures(t *testing.T) {
	t.Setenv(baoAdminTokenEnv, fix1FakeToken)
	setBaoAdminTokenForTest(t, "")
	scrubBaoAdminTokenAtStartup()
	if v, ok := os.LookupEnv(baoAdminTokenEnv); ok {
		t.Fatalf("environment still carries %s after startup scrub (value len %d)", baoAdminTokenEnv, len(v))
	}
	if got := baoAdminToken(); got != fix1FakeToken {
		t.Fatalf("accessor returned %q after scrub, want the captured fake token", got)
	}
}

// TestFix1RepeatScrubKeepsCapturedToken: a later scrub with the variable absent must not
// erase the captured value.
func TestFix1RepeatScrubKeepsCapturedToken(t *testing.T) {
	setBaoAdminTokenForTest(t, fix1FakeToken)
	t.Setenv(baoAdminTokenEnv, "   ")
	scrubBaoAdminTokenAtStartup()
	if got := baoAdminToken(); got != fix1FakeToken {
		t.Fatalf("repeat scrub erased the captured token (got len %d)", len(got))
	}
	if _, ok := os.LookupEnv(baoAdminTokenEnv); ok {
		t.Fatalf("repeat scrub left %s in the environment", baoAdminTokenEnv)
	}
}

// TestFix1HelperChildDoesNotReceiveToken: a real helper spawn path (pkg knirvulora,
// Manager.Start, which execs ulorad with os.Environ()) runs after the startup scrub. A
// fake ulorad dumps its environment; the token must be absent and an inherited sentinel
// present. The launcher's read path still gets the token afterwards.
func TestFix1HelperChildDoesNotReceiveToken(t *testing.T) {
	dir := t.TempDir()
	dump := filepath.Join(dir, "env-dump.txt")
	bin := filepath.Join(dir, "q87fix1-fake-ulorad")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nenv > '"+dump+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(baoAdminTokenEnv, fix1FakeToken)
	t.Setenv("KNIRV_Q87_FIX1_SENTINEL", "keep-me")
	setBaoAdminTokenForTest(t, "")
	scrubBaoAdminTokenAtStartup()

	m := knirvulora.NewManager(knirvulora.ManagerConfig{
		BinaryPath:   bin,
		SocketPath:   filepath.Join(dir, "u.sock"),
		DataDir:      filepath.Join(dir, "data"),
		StartTimeout: 5 * time.Second,
	})
	// The fake exits without serving a socket, so Start reports an error. The
	// environment dump is what this test checks, and the spawn must have happened.
	_ = m.Start(context.Background())
	raw, err := os.ReadFile(dump)
	if err != nil {
		t.Fatalf("fake ulorad was not spawned: %v", err)
	}
	if strings.Contains(string(raw), baoAdminTokenEnv+"=") {
		t.Fatalf("helper child environment carries %s", baoAdminTokenEnv)
	}
	if strings.Contains(string(raw), fix1FakeToken) {
		t.Fatalf("helper child environment carries the token value")
	}
	if !strings.Contains(string(raw), "KNIRV_Q87_FIX1_SENTINEL=keep-me") {
		t.Fatalf("helper child lost inherited environment")
	}
	if got := baoAdminToken(); got != fix1FakeToken {
		t.Fatalf("read path lost the token after the helper spawn")
	}
}

// TestFix1ReexecEnvCarriesTokenOnlyForExec: the self re-exec environment carries the
// token exactly once; the process environment itself stays clean.
func TestFix1ReexecEnvCarriesTokenOnlyForExec(t *testing.T) {
	setBaoAdminTokenForTest(t, fix1FakeToken)
	env := launcherReexecEnv()
	want := baoAdminTokenEnv + "=" + fix1FakeToken
	hits := 0
	for _, e := range env {
		if e == want {
			hits++
		}
	}
	if hits != 1 {
		t.Fatalf("re-exec env carries the token %d times, want 1", hits)
	}
	if _, ok := os.LookupEnv(baoAdminTokenEnv); ok {
		t.Fatalf("building the re-exec env changed the process environment")
	}

	setBaoAdminTokenForTest(t, "")
	for _, e := range launcherReexecEnv() {
		if strings.HasPrefix(e, baoAdminTokenEnv+"=") {
			t.Fatalf("re-exec env carries %s with no token captured", baoAdminTokenEnv)
		}
	}
}

// TestFix1NoDirectBaoTokenEnvReads is the read-site seam: no non-test file of this package
// other than bao_admin_token.go may read KNIRV_BAO_TOKEN from the environment, and the
// launcher's read sites (launcher.go, rootregistry.go) must use baoAdminToken().
// FIX1_SCAN_DIR lets the mutation harness point the scan at a mutated copy.
func TestFix1NoDirectBaoTokenEnvReads(t *testing.T) {
	dir := "."
	if d := os.Getenv("FIX1_SCAN_DIR"); d != "" {
		dir = d
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	accessorUses := map[string]int{}
	scanned := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		base := filepath.Base(f)
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		scanned++
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "baoAdminToken" {
				accessorUses[base]++
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != "os" || (sel.Sel.Name != "Getenv" && sel.Sel.Name != "LookupEnv") {
				return true
			}
			reads := false
			switch a := call.Args[0].(type) {
			case *ast.BasicLit:
				reads = a.Value == `"KNIRV_BAO_TOKEN"`
			case *ast.Ident:
				reads = a.Name == "baoAdminTokenEnv"
			}
			if reads && base != "bao_admin_token.go" {
				t.Errorf("%s: reads %s from the environment; use baoAdminToken()", fset.Position(call.Pos()), baoAdminTokenEnv)
			}
			return true
		})
	}
	if scanned == 0 {
		t.Fatal("scan found no source files")
	}
	if accessorUses["launcher.go"] < 2 {
		t.Errorf("launcher.go uses baoAdminToken() %d times, want at least 2 (mint sites)", accessorUses["launcher.go"])
	}
	if accessorUses["rootregistry.go"] < 1 {
		t.Errorf("rootregistry.go does not use baoAdminToken()")
	}
}
