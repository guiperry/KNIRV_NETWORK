package arenahome

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// simulatedMarkers names the simulated Arena mechanics that a Home code path must never
// reach (ArenaTraining.md row 9 and AT0.1: epochs, stress test, LoRA calls, keyword scoring,
// sabotage economy). Matched case-insensitively against import paths of this package.
var simulatedMarkers = []string{
	"simulat",
	"lorax",
	"stresstest",
	"stress_test",
	"runepoch",
	"verifier",
	"sabotage",
	"keywordscor",
}

// TestHomeDoesNotImportSimulatedModules fails if any file in this package imports a path
// that names a simulated module. It parses imports only and is a guard, not a proof of
// absence: a dependency that reaches a simulated module through a transitive import is
// not visible here.
func TestHomeDoesNotImportSimulatedModules(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no Go files found in arenahome; the honesty test would pass vacuously")
	}
	fset := token.NewFileSet()
	for _, name := range files {
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s: bad import literal %s", name, imp.Path.Value)
			}
			lower := strings.ToLower(path)
			for _, marker := range simulatedMarkers {
				if strings.Contains(lower, marker) {
					t.Errorf("%s imports %q, which names simulated module marker %q", name, path, marker)
				}
			}
		}
	}
}
