package inference

// T-664 test sub-piece (t2f, co-author of the tests): failure paths and edge cases that
// planpolicy_test.go does not cover yet. Scratch only; not applied to the live tree.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A node script that does not exist yet (an install step creates it) is allowed: the lexical check
// keeps it inside the server folder, and the runtime must re-check it before it runs.
func TestNodeScriptNotYetCreatedIsAllowed(t *testing.T) {
	platformGOOS = "linux"
	srv := t.TempDir()
	p := basePlan(RunSpec{Command: "node", Args: []string{"dist/index.js"}, Transport: "stdio"})
	if d := CheckPlan(p, srv, DefaultPolicy()); !d.Allowed {
		t.Fatalf("not-yet-created script inside the folder refused: %v", d.Refusals())
	}
}

// A dangling symlink named as the node script is refused: it cannot be resolved, so it cannot be checked.
func TestNodeScriptBrokenSymlinkRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	platformGOOS = "linux"
	srv := t.TempDir()
	if err := os.Symlink(filepath.Join(srv, "missing.js"), filepath.Join(srv, "dangling.js")); err != nil {
		t.Fatal(err)
	}
	p := basePlan(RunSpec{Command: "node", Args: []string{"dangling.js"}, Transport: "stdio"})
	d := CheckPlan(p, srv, DefaultPolicy())
	if d.Allowed || !strings.Contains(strings.Join(d.Refusals(), "\n"), "cannot be resolved") {
		t.Fatalf("dangling symlink: allowed=%v reasons=%v", d.Allowed, d.Refusals())
	}
}

// A directory symlink inside the folder that points outside must not let node run a script out there.
func TestNodeScriptThroughDirSymlinkOutsideRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	platformGOOS = "linux"
	base := t.TempDir()
	srv := filepath.Join(base, "srv")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{srv, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "x.js"), []byte("//"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(srv, "sub")); err != nil {
		t.Fatal(err)
	}
	p := basePlan(RunSpec{Command: "node", Args: []string{"sub/x.js"}, Transport: "stdio"})
	d := CheckPlan(p, srv, DefaultPolicy())
	if d.Allowed || !strings.Contains(strings.Join(d.Refusals(), "\n"), "symlink escapes") {
		t.Fatalf("dir symlink to outside: allowed=%v reasons=%v", d.Allowed, d.Refusals())
	}
}

// EXPECTED TO FAIL on v5 (finding for T-664): install step working_dir is checked lexically only.
// A working_dir that is a symlink to a folder outside the server folder is allowed, so the step
// runs there. It must be refused like a lexical escape.
func TestWorkingDirSymlinkEscapeRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	platformGOOS = "linux"
	base := t.TempDir()
	srv := filepath.Join(base, "srv")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{srv, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(srv, "wd")); err != nil {
		t.Fatal(err)
	}
	p := basePlan(RunSpec{Command: "npx", Args: []string{"-y", "example-mcp"}, Transport: "stdio"})
	p.InstallSteps[0] = InstallStep{Command: "npx -y example-mcp", WorkingDir: "wd", Platforms: []string{"linux"}}
	d := CheckPlan(p, srv, DefaultPolicy())
	if d.Allowed || !strings.Contains(strings.Join(d.Refusals(), "\n"), "escapes") {
		t.Fatalf("working_dir symlink to outside: allowed=%v reasons=%v", d.Allowed, d.Refusals())
	}
}

// Refusal lines name the step kind and index, so the user can see which step was refused.
func TestRefusalNamesStepKindAndIndex(t *testing.T) {
	platformGOOS = "linux"
	p := basePlan(RunSpec{Command: "npx", Args: []string{"-y", "example-mcp"}, Transport: "stdio"})
	p.InstallSteps[0].Command = "pip install example"
	d := CheckPlan(p, testServerDir, DefaultPolicy())
	if d.Allowed {
		t.Fatal("pip install allowed")
	}
	joined := strings.Join(d.Refusals(), "\n")
	if !strings.Contains(joined, "install[0]") || !strings.Contains(joined, "not on the allow-list") {
		t.Fatalf("refusal does not name step: %q", joined)
	}
}

// Env names must start with a letter or underscore; a leading digit is refused.
func TestEnvNameLeadingDigitRefused(t *testing.T) {
	platformGOOS = "linux"
	p := basePlan(RunSpec{Command: "npx", Args: []string{"-y", "example-mcp"}, Transport: "stdio",
		Env: map[string]string{"1ABC": "x"}})
	d := CheckPlan(p, testServerDir, DefaultPolicy())
	if d.Allowed || !strings.Contains(strings.Join(d.Refusals(), "\n"), "invalid env var name") {
		t.Fatalf("leading-digit env name: allowed=%v reasons=%v", d.Allowed, d.Refusals())
	}
}
