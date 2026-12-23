package arena

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// bfFakeNPX puts an npx stand-in first on PATH. It copies version.txt from the
// working directory into the --outDir it is given. When FAKE_NPX_RC is set and
// not 0, it fails with that code instead, like a failed Vite build.
func bfFakeNPX(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("npx stand-in is a POSIX shell script")
	}
	bin := t.TempDir()
	script := `#!/bin/sh
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--outDir" ]; then out="$2"; fi
  shift
done
if [ -n "$FAKE_NPX_RC" ] && [ "$FAKE_NPX_RC" != "0" ]; then
  echo "fake vite failed" >&2
  exit "$FAKE_NPX_RC"
fi
mkdir -p "$out"
cp version.txt "$out/index.html"
`
	if err := os.WriteFile(filepath.Join(bin, "npx"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// bfSource makes a minimal KNIRVARENA checkout. node_modules exists so Build
// skips npm ci.
func bfSource(t *testing.T, version string) string {
	t.Helper()
	src := t.TempDir()
	for name, body := range map[string]string{
		"package.json": "{}\n",
		"version.txt":  version,
	} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(src, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	return src
}

func bfRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// bfGit runs git in dir with a fixed identity and returns trimmed stdout.
func bfGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{
		"-C", dir,
		"-c", "user.name=arena-test",
		"-c", "user.email=arena-test@example.invalid",
	}, args...)
	out, err := exec.Command("git", full...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// A KNIRVARENA change must show up after a rebuild, with nothing copied by hand.
func TestBuildRebuildPicksUpSourceChange(t *testing.T) {
	bfFakeNPX(t)
	src := bfSource(t, "arena v1\n")
	dist := filepath.Join(t.TempDir(), "dist")
	ctx := context.Background()

	if _, err := Build(ctx, src, dist); err != nil {
		t.Fatalf("first Build: %v", err)
	}
	if got := bfRead(t, filepath.Join(dist, "index.html")); got != "arena v1\n" {
		t.Fatalf("first build index.html = %q, want %q", got, "arena v1\n")
	}

	if err := os.WriteFile(filepath.Join(src, "version.txt"), []byte("arena v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(ctx, src, dist); err != nil {
		t.Fatalf("second Build: %v", err)
	}
	if got := bfRead(t, filepath.Join(dist, "index.html")); got != "arena v2\n" {
		t.Fatalf("rebuild index.html = %q, want %q", got, "arena v2\n")
	}
}

// A failed Vite build must leave the previous bundle in place, not an empty dist.
func TestBuildFailureKeepsPreviousDist(t *testing.T) {
	bfFakeNPX(t)
	src := bfSource(t, "arena v1\n")
	dist := filepath.Join(t.TempDir(), "dist")
	ctx := context.Background()

	if _, err := Build(ctx, src, dist); err != nil {
		t.Fatalf("first Build: %v", err)
	}

	t.Setenv("FAKE_NPX_RC", "3")
	if _, err := Build(ctx, src, dist); err == nil {
		t.Fatal("Build with failing npx returned nil error")
	}
	if got := bfRead(t, filepath.Join(dist, "index.html")); got != "arena v1\n" {
		t.Fatalf("after failed build index.html = %q, want previous %q", got, "arena v1\n")
	}
	if _, err := os.Stat(filepath.Join(dist, "build-info.json")); err != nil {
		t.Fatalf("after failed build build-info.json gone: %v", err)
	}
}

// build-info.json must record the KNIRVARENA HEAD, and Dirty must flip with
// uncommitted source changes.
func TestBuildRecordsGitCommitAndDirty(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	bfFakeNPX(t)
	src := bfSource(t, "arena v1\n")
	bfGit(t, src, "init", "-q")
	bfGit(t, src, "add", "-A")
	bfGit(t, src, "commit", "-q", "-m", "init")
	head := bfGit(t, src, "rev-parse", "HEAD")

	dist := filepath.Join(t.TempDir(), "dist")
	ctx := context.Background()

	info, err := Build(ctx, src, dist)
	if err != nil {
		t.Fatalf("clean Build: %v", err)
	}
	if info.Commit != head {
		t.Fatalf("Commit = %q, want HEAD %q", info.Commit, head)
	}
	if info.PathCommit == "" || info.PathCommit == "unknown" {
		t.Fatalf("PathCommit = %q, want a commit", info.PathCommit)
	}
	if info.Dirty {
		t.Fatal("clean checkout reported Dirty=true")
	}
	if info.BuiltAt == "" {
		t.Fatal("BuiltAt not set")
	}

	var onDisk Info
	if err := json.Unmarshal([]byte(bfRead(t, filepath.Join(dist, "build-info.json"))), &onDisk); err != nil {
		t.Fatalf("build-info.json unreadable: %v", err)
	}
	if onDisk.Commit != head || onDisk.Dirty {
		t.Fatalf("build-info.json = %+v, want Commit %q Dirty false", onDisk, head)
	}

	// Uncommitted edit: same HEAD, but the build must say Dirty.
	if err := os.WriteFile(filepath.Join(src, "version.txt"), []byte("arena local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err = Build(ctx, src, dist)
	if err != nil {
		t.Fatalf("dirty Build: %v", err)
	}
	if info.Commit != head {
		t.Fatalf("dirty Commit = %q, want unchanged HEAD %q", info.Commit, head)
	}
	if !info.Dirty {
		t.Fatal("uncommitted change reported Dirty=false")
	}
}
