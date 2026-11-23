package launcher

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// q87f2FakeToken is a FAKE admin token. It is written only to a scratch .env in t.TempDir.
const q87f2FakeToken = "fake-admin-token-q87-fix2-not-real"

// q87f2Sentinel proves the child really inherited the process environment.
const q87f2Sentinel = "Q87F2_SENTINEL"

// q87f2ChildEnvDump runs `env` with the given command constructor and returns its output.
func q87f2ChildEnvDump(t *testing.T, build func(envBin string) *exec.Cmd) string {
	t.Helper()
	envBin, err := exec.LookPath("env")
	if err != nil {
		t.Fatalf("env binary not found: %v", err)
	}
	cmd := build(envBin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child env dump failed: %v (%s)", err, out)
	}
	return string(out)
}

// TestQ87F2EnvFileReloadIsScrubbed: a .env in the launcher's working directory that carries
// KNIRV_BAO_TOKEN is loaded by the shared loader AFTER the init scrub. The loader must scrub
// again: the variable is absent afterwards, the accessor holds the fake token, and a child
// spawned afterwards (both an inheriting exec and the production newChildCmd path) does not
// receive it, while an inherited sentinel does arrive.
func TestQ87F2EnvFileReloadIsScrubbed(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"),
		[]byte(baoAdminTokenEnv+"="+q87f2FakeToken+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv(q87f2Sentinel, "inherited")
	t.Setenv(baoAdminTokenEnv, "")
	os.Unsetenv(baoAdminTokenEnv)
	setBaoAdminTokenForTest(t, "")

	loadSharedEnv()

	if v, ok := os.LookupEnv(baoAdminTokenEnv); ok {
		t.Fatalf("environment carries %s after the shared .env load (value len %d)", baoAdminTokenEnv, len(v))
	}
	if got := baoAdminToken(); got != q87f2FakeToken {
		t.Fatalf("accessor after .env load = len %d, want the captured fake token", len(got))
	}

	raw := q87f2ChildEnvDump(t, func(envBin string) *exec.Cmd {
		return exec.CommandContext(context.Background(), envBin) // inherits os.Environ()
	})
	prod := q87f2ChildEnvDump(t, func(envBin string) *exec.Cmd {
		return newChildCmd(context.Background(), nil, envBin)
	})
	for name, dump := range map[string]string{"inheriting exec": raw, "newChildCmd": prod} {
		if strings.Contains(dump, baoAdminTokenEnv+"=") || strings.Contains(dump, q87f2FakeToken) {
			t.Fatalf("%s child received the admin token after .env load", name)
		}
		if !strings.Contains(dump, q87f2Sentinel+"=inherited") {
			t.Fatalf("%s child did not inherit the sentinel; dump is not a real environment", name)
		}
	}
}

// TestQ87F2EnvReloadWithoutEnvFileKeepsToken: a repeated shared load with no .env (or a
// .env without the key) must not erase the already-captured token.
func TestQ87F2EnvReloadWithoutEnvFileKeepsToken(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv(baoAdminTokenEnv, "")
	os.Unsetenv(baoAdminTokenEnv)
	setBaoAdminTokenForTest(t, q87f2FakeToken)

	loadSharedEnv()

	if got := baoAdminToken(); got != q87f2FakeToken {
		t.Fatalf("shared load without .env erased the captured token (len %d)", len(got))
	}
	if _, ok := os.LookupEnv(baoAdminTokenEnv); ok {
		t.Fatalf("shared load without .env left %s in the environment", baoAdminTokenEnv)
	}
}

// TestQ87F2EveryEnvLoaderGoesThroughSharedLoader: every gotenv.Load/Overload call in the
// launcher package must sit inside loadSharedEnv, and loadSharedEnv must scrub after loading.
// The source directory is Q87F2_SCAN_DIR (default "."); point it at a patched copy when the
// tree is only patched through go -overlay, because this test reads files from disk.
func TestQ87F2EveryEnvLoaderGoesThroughSharedLoader(t *testing.T) {
	dir := os.Getenv("Q87F2_SCAN_DIR")
	if dir == "" {
		dir = "."
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	loaderCalls, sharedCalls := 0, 0
	sharedScrubs := false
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
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || pkg.Name != "gotenv" || (sel.Sel.Name != "Load" && sel.Sel.Name != "Overload") {
					return true
				}
				loaderCalls++
				if fn.Name.Name != "loadSharedEnv" {
					t.Errorf("%s: gotenv.%s called in %s, not in loadSharedEnv", f, sel.Sel.Name, fn.Name.Name)
				}
				return true
			})
			if fn.Name.Name == "loadSharedEnv" {
				sharedCalls++
				// The scrub must come AFTER the gotenv load (Q87 fix3): a scrub placed
				// before the load leaves the token in the environment again.
				loadPos, scrubPos := token.NoPos, token.NoPos
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					switch fun := call.Fun.(type) {
					case *ast.Ident:
						if fun.Name == "scrubBaoAdminTokenAtStartup" {
							scrubPos = call.Pos()
						}
					case *ast.SelectorExpr:
						if pkg, ok := fun.X.(*ast.Ident); ok && pkg.Name == "gotenv" && (fun.Sel.Name == "Load" || fun.Sel.Name == "Overload") {
							loadPos = call.Pos()
						}
					}
					return true
				})
				if loadPos != token.NoPos && scrubPos != token.NoPos && scrubPos > loadPos {
					sharedScrubs = true
				}
			}
		}
	}
	if loaderCalls == 0 || sharedCalls != 1 {
		t.Fatalf("expected the gotenv loader inside exactly one loadSharedEnv; loader calls=%d shared=%d", loaderCalls, sharedCalls)
	}
	if !sharedScrubs {
		t.Fatal("loadSharedEnv does not call scrubBaoAdminTokenAtStartup after gotenv.Load")
	}
}
