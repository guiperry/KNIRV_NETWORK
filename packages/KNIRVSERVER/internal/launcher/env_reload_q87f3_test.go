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

// Q87 fix3: precedence and init-time scrub, proven in a re-exec'd process.
// All token values below are FAKE and are written only to t.TempDir() or the process env
// of the helper child.

const (
	q87f3FakeAmbient = "fake-ambient-q87-fix3-not-real" // ambient token present at process start
	q87f3FakeFile    = "fake-file-q87-fix3-not-real"    // different value written to a scratch .env
	q87f3HelperEnv   = "Q87F3_HELPER_MODE"
	q87f3Sentinel    = "Q87F3_SENTINEL"
)

// q87f3ScanDir is the source directory for the static scans. Q87F3_SCAN_DIR (or the older
// Q87F2_SCAN_DIR) lets a harness point the scan at a patched copy when the tree is only
// patched through go -overlay. Default ".".
func q87f3ScanDir() string {
	for _, k := range []string{"Q87F3_SCAN_DIR", "Q87F2_SCAN_DIR"} {
		if d := os.Getenv(k); d != "" {
			return d
		}
	}
	return "."
}

// TestQ87F3HelperProcess is the body of the re-exec'd helper started by
// TestQ87F3ReexecPrecedence. It runs only when Q87F3_HELPER_MODE is set.
//
// The parent starts this binary with KNIRV_BAO_TOKEN=<ambient> in the environment. init()
// runs before any test, so if the startup scrub ran, the variable is absent here and the
// accessor already holds the ambient value (M4 killer: init does not scrub).
func TestQ87F3HelperProcess(t *testing.T) {
	mode := os.Getenv(q87f3HelperEnv)
	if mode == "" {
		t.Skip("helper process only")
	}
	if v, ok := os.LookupEnv(baoAdminTokenEnv); ok {
		t.Fatalf("%s is still in the environment at test start (value len %d): init scrub did not run", baoAdminTokenEnv, len(v))
	}
	if got := baoAdminToken(); got != q87f3FakeAmbient {
		t.Fatalf("accessor at start = len %d, want the ambient token captured at init", len(got))
	}
	if mode == "init" {
		return
	}
	// mode "dotenv": the working directory holds a .env with a different fake token.
	loadSharedEnv()
	if v, ok := os.LookupEnv(baoAdminTokenEnv); ok {
		t.Fatalf("%s is in the environment after the .env load (value len %d)", baoAdminTokenEnv, len(v))
	}
	if got := baoAdminToken(); got != q87f3FakeAmbient {
		t.Fatalf("after .env load accessor = len %d, want the ambient value (ambient must beat .env)", len(got))
	}
	envBin, err := exec.LookPath("env")
	if err != nil {
		t.Fatalf("env binary not found: %v", err)
	}
	for name, cmd := range map[string]*exec.Cmd{
		"inheriting exec": exec.CommandContext(context.Background(), envBin),
		"newChildCmd":     newChildCmd(context.Background(), nil, envBin),
	} {
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s child failed: %v (%s)", name, err, out)
		}
		dump := string(out)
		if strings.Contains(dump, baoAdminTokenEnv+"=") || strings.Contains(dump, q87f3FakeAmbient) || strings.Contains(dump, q87f3FakeFile) {
			t.Fatalf("%s child received a KNIRV_BAO_TOKEN entry or token value", name)
		}
		if !strings.Contains(dump, q87f3Sentinel+"=inherited") {
			t.Fatalf("%s child did not inherit the sentinel; dump is not a real environment", name)
		}
	}
}

// TestQ87F3ReexecPrecedence starts the test binary as a separate process with an ambient
// KNIRV_BAO_TOKEN (fake) and, in mode "dotenv", a scratch .env carrying a different fake
// value. It proves at process level that:
//   - the startup scrub ran at init (env absent, accessor = ambient), mode "init";
//   - the shared .env load keeps the ambient value and scrubs the variable again, and
//     children spawned afterwards are clean, mode "dotenv" (fix1 Note 3 / brief item 2a/2b).
func TestQ87F3ReexecPrecedence(t *testing.T) {
	for _, mode := range []string{"init", "dotenv"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			if mode == "dotenv" {
				if err := os.WriteFile(filepath.Join(dir, ".env"),
					[]byte(baoAdminTokenEnv+"="+q87f3FakeFile+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestQ87F3HelperProcess$", "-test.v", "-test.count=1")
			cmd.Dir = dir
			cmd.Env = append(StripBaoAdminToken(os.Environ()),
				baoAdminTokenEnv+"="+q87f3FakeAmbient,
				q87f3HelperEnv+"="+mode,
				q87f3Sentinel+"=inherited",
			)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("helper (%s) failed: %v\n%s", mode, err, out)
			}
			if !strings.Contains(string(out), "--- PASS: TestQ87F3HelperProcess") {
				t.Fatalf("helper (%s) did not run its body:\n%s", mode, out)
			}
		})
	}
}

// TestQ87F3AmbientBeatsEnvFileInProcess: same precedence rule without a re-exec. The
// captured ambient value must survive a .env load that carries a different value.
func TestQ87F3AmbientBeatsEnvFileInProcess(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"),
		[]byte(baoAdminTokenEnv+"="+q87f3FakeFile+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv(baoAdminTokenEnv, "")
	os.Unsetenv(baoAdminTokenEnv)
	setBaoAdminTokenForTest(t, q87f3FakeAmbient)

	loadSharedEnv()

	if v, ok := os.LookupEnv(baoAdminTokenEnv); ok {
		t.Fatalf("environment carries %s after the .env load (value len %d)", baoAdminTokenEnv, len(v))
	}
	if got := baoAdminToken(); got != q87f3FakeAmbient {
		t.Fatalf("accessor = len %d after .env load, want the ambient value (ambient must beat .env)", len(got))
	}
}

// TestQ87F3EnvFileSuppliesTokenWhenAmbientBlank: when no ambient token was captured, the
// .env value is the one the launcher uses, and it is still scrubbed from the environment.
func TestQ87F3EnvFileSuppliesTokenWhenAmbientBlank(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"),
		[]byte(baoAdminTokenEnv+"="+q87f3FakeFile+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv(baoAdminTokenEnv, "")
	os.Unsetenv(baoAdminTokenEnv)
	setBaoAdminTokenForTest(t, "   ")

	loadSharedEnv()

	if v, ok := os.LookupEnv(baoAdminTokenEnv); ok {
		t.Fatalf("environment carries %s after the .env load (value len %d)", baoAdminTokenEnv, len(v))
	}
	if got := baoAdminToken(); got != q87f3FakeFile {
		t.Fatalf("accessor = len %d, want the .env value when no ambient token was set", len(got))
	}
}

// TestQ87F3UpdaterConfigCarriesReexecEnv: the launcher's updater.Config must set ReexecEnv
// to launcherReexecEnv, otherwise the self re-exec after an update loses the captured token.
// Source scan of launcher.go in q87f3ScanDir().
func TestQ87F3UpdaterConfigCarriesReexecEnv(t *testing.T) {
	file := filepath.Join(q87f3ScanDir(), "launcher.go")
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	found := 0
	ast.Inspect(f, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := cl.Type.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Config" {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "updater" {
			return true
		}
		for _, elt := range cl.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok || key.Name != "ReexecEnv" {
				continue
			}
			if val, ok := kv.Value.(*ast.Ident); ok && val.Name == "launcherReexecEnv" {
				found++
			} else {
				t.Errorf("%s: updater.Config.ReexecEnv is not launcherReexecEnv", fset.Position(kv.Pos()))
			}
		}
		return true
	})
	if found != 1 {
		t.Fatalf("updater.Config literal sets ReexecEnv to launcherReexecEnv %d times, want 1", found)
	}
}
