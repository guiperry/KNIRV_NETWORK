package clientmode

// T-678 import guard (test-authoring, t2v). The cut makes internal/ui the top
// of the package graph: every other internal package must stay below it. The
// gate's shell import check (importcheck.txt) is not part of `go test`, so
// this test pins the same rule in the suite. Non-test files only: a test
// importing ui from a lower package would still be a cycle, but the compiler
// rejects that anyway.

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const uiImport = "knirv-installer/internal/ui"

// internalRoot is ../ from this package directory (internal/clientmode).
const internalRoot = ".."

func lowerPackageFiles(t *testing.T) map[string][]string {
	t.Helper()
	files := map[string][]string{}
	err := filepath.WalkDir(internalRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// The ui package is the top of the graph; skip it and its subtree.
			if filepath.Clean(path) == filepath.Join(internalRoot, "ui") {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		dir := filepath.Dir(path)
		files[dir] = append(files[dir], path)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", internalRoot, err)
	}
	return files
}

// forbiddenImports returns "file -> import" for every import of uiImport in
// the given files.
func forbiddenImports(t *testing.T, paths []string) []string {
	t.Helper()
	var hits []string
	fset := token.NewFileSet()
	for _, p := range paths {
		f, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", p, err)
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import in %s: %v", p, err)
			}
			if path == uiImport {
				hits = append(hits, p+" -> "+path)
			}
		}
	}
	return hits
}

// TestLowerPackagesDoNotImportUI pins the cut direction: no package under
// internal/ except internal/ui imports internal/ui.
func TestLowerPackagesDoNotImportUI(t *testing.T) {
	var all []string
	for _, paths := range lowerPackageFiles(t) {
		all = append(all, paths...)
	}
	if len(all) == 0 {
		t.Fatal("found no lower-package files; the walk is broken, not the graph")
	}
	if hits := forbiddenImports(t, all); len(hits) > 0 {
		t.Fatalf("lower packages import internal/ui (cycle direction broken):\n%s", strings.Join(hits, "\n"))
	}
}

// TestGuardSeesAUIImport proves the guard is not vacuous: a fixture file that
// imports ui must be reported.
func TestGuardSeesAUIImport(t *testing.T) {
	dir := t.TempDir()
	fixture := filepath.Join(dir, "fixture.go")
	src := "package fixture\n\nimport _ \"" + uiImport + "\"\n"
	if err := os.WriteFile(fixture, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if hits := forbiddenImports(t, []string{fixture}); len(hits) != 1 {
		t.Fatalf("guard missed a ui import in the fixture: %v", hits)
	}
}

// TestLowerPackagesAreFound checks the three packages the cut moves into
// exist below internal/, so the guard's walk covers them.
func TestLowerPackagesAreFound(t *testing.T) {
	files := lowerPackageFiles(t)
	for _, want := range []string{"knirvserver", "host", "modelbridge"} {
		found := false
		for dir := range files {
			if filepath.Base(dir) == want {
				found = true
			}
		}
		if !found {
			t.Errorf("package internal/%s not found by the guard walk", want)
		}
	}
}
