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
)

const q87FakeToken = "KNIRV_BAO_TOKEN=fake-admin-token-q87-not-real"

// q87Env sets a FAKE admin token and a sentinel in the test process env only.
func q87Env(t *testing.T) {
	t.Helper()
	t.Setenv("KNIRV_BAO_TOKEN", "fake-admin-token-q87-not-real")
	t.Setenv("KNIRV_Q87_SENTINEL", "keep-me")
}

func q87AssertClean(t *testing.T, name string, env []string, inherits bool) {
	t.Helper()
	sawSentinel := false
	for _, e := range env {
		if strings.HasPrefix(e, "KNIRV_BAO_TOKEN=") {
			t.Fatalf("%s: child env carries KNIRV_BAO_TOKEN: %q", name, e)
		}
		if e == "KNIRV_Q87_SENTINEL=keep-me" {
			sawSentinel = true
		}
	}
	if inherits && !sawSentinel {
		t.Fatalf("%s: child env lost unrelated inherited entries (sentinel missing)", name)
	}
}

// TestQ87ChildSitesStripAdminToken is the table over every launcher-owned spawn site's
// env builder. A bypass of the helper at any of these builders makes its row fail.
func TestQ87ChildSitesStripAdminToken(t *testing.T) {
	q87Env(t)
	sites := []struct {
		name     string
		env      func() []string
		want     string // required KEY= entry, "" for none
		inherits bool   // true when the site inherits the launcher environment
	}{
		{"ipfs-cli-and-daemon", func() []string { return ipfsChildEnv("/fake/ipfs") }, "IPFS_PATH=/fake/ipfs", true},
		{"xion-init-and-start", xionChildEnv, "", true},
		{"text-embedder", textEmbedderChildEnv, "PORT=8089", true},
		{"backend-server", func() []string {
			return childEnv(buildBackendEnv(os.Environ(), "KNIRV_API_HOST=127.0.0.1"))
		}, "KNIRV_API_HOST=127.0.0.1", true},
		{"tool-nil-env (pkill/fuser/lsof/ss)", func() []string { return childEnv(nil) }, "", true},
		{"explicit-base-env", func() []string { return childEnv([]string{"A=1", "KNIRV_BAO_TOKEN=x"}) }, "", false},
	}
	for _, s := range sites {
		t.Run(s.name, func(t *testing.T) {
			env := s.env()
			q87AssertClean(t, s.name, env, s.inherits)
			if s.want != "" {
				found := false
				for _, e := range env {
					if e == s.want {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: missing required entry %q", s.name, s.want)
				}
			}
		})
	}
}

// TestQ87NewChildCmdStripsEnv proves the constructor used by every site sets a clean Env,
// both for an explicit env and for the nil (inherit) case.
func TestQ87NewChildCmdStripsEnv(t *testing.T) {
	q87Env(t)
	cases := map[string][]string{
		"nil-inherit":    nil,
		"explicit-token": {"A=1", "KNIRV_BAO_TOKEN=fake"},
	}
	for name, base := range cases {
		cmd := newChildCmd(context.Background(), base, "true")
		if cmd.Env == nil {
			t.Fatalf("%s: newChildCmd left Env nil (would inherit the token)", name)
		}
		q87AssertClean(t, name, cmd.Env, base == nil)
	}
}

// TestQ87FakeBinaryDoesNotReceiveToken is the end-to-end check: a fake child dumps its
// environment and we assert the admin token did not reach it.
func TestQ87FakeBinaryDoesNotReceiveToken(t *testing.T) {
	q87Env(t)
	dir := t.TempDir()
	dump := filepath.Join(dir, "env.txt")
	script := filepath.Join(dir, "fake-child.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nenv > \"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := newChildCmd(context.Background(), xionChildEnv(), script, dump)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fake child failed: %v: %s", err, out)
	}
	raw, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "KNIRV_BAO_TOKEN=") {
		t.Fatalf("fake child environment contains KNIRV_BAO_TOKEN")
	}
	if !strings.Contains(string(raw), "KNIRV_Q87_SENTINEL=keep-me") {
		t.Fatalf("fake child lost inherited environment")
	}
}

// TestQ87NoBypassedSpawnSites is the site-coverage seam: in every non-test source file of
// this package, exec.Command/exec.CommandContext may only be called inside newChildCmd,
// and every assignment to a .Env field must take its value from the strip helpers.
func TestQ87NoBypassedSpawnSites(t *testing.T) {
	// Q87_SCAN_DIR lets the mutation harness point the scan at a patched copy; unset = package dir.
	dir := "."
	if d := os.Getenv("Q87_SCAN_DIR"); d != "" {
		dir = d
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	allowedEnv := map[string]bool{
		"childEnv": true, "ipfsChildEnv": true, "xionChildEnv": true,
		"textEmbedderChildEnv": true, "buildBackendEnv": true, "newChildCmd": true,
	}
	fset := token.NewFileSet()
	sites, envAssigns := 0, 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok && id.Name == "exec" &&
							(sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext") {
							sites++
							if fn.Name.Name != "newChildCmd" {
								t.Errorf("%s: %s calls exec.%s directly; use newChildCmd", fset.Position(x.Pos()), fn.Name.Name, sel.Sel.Name)
							}
						}
					}
				case *ast.AssignStmt:
					for i, lhs := range x.Lhs {
						sel, ok := lhs.(*ast.SelectorExpr)
						if !ok || sel.Sel.Name != "Env" || i >= len(x.Rhs) {
							continue
						}
						envAssigns++
						call, ok := x.Rhs[i].(*ast.CallExpr)
						if !ok {
							t.Errorf("%s: .Env assigned a non-helper value", fset.Position(x.Pos()))
							continue
						}
						name := ""
						switch fx := call.Fun.(type) {
						case *ast.Ident:
							name = fx.Name
						case *ast.SelectorExpr:
							name = fx.Sel.Name
						}
						if !allowedEnv[name] {
							t.Errorf("%s: .Env assigned via %q, not a strip helper", fset.Position(x.Pos()), name)
						}
					}
				}
				return true
			})
		}
	}
	if sites == 0 {
		t.Fatal("scan found no exec call sites; scanner is broken")
	}
	t.Logf("scanned exec call sites (all via newChildCmd): %d; .Env assignments checked: %d", sites, envAssigns)
}
