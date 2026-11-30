package turnserver

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The TURN package must not open an HTTP listener of its own. The TURN HTTP API
// (port 3476) was a second public HTTP surface outside the gateway router; its
// routes are now served only by the gateway on its own port (port audit row 22).
// This test parses the package's non-test sources (no sockets are opened) and
// fails if any file imports net/http or calls ListenAndServe.
func TestTurnPackageHasNoHTTPListener(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		checked++
		for _, imp := range f.Imports {
			if imp.Path.Value == `"net/http"` {
				t.Errorf("%s imports net/http: the TURN package must not serve HTTP", name)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "ListenAndServe" {
				t.Errorf("%s calls ListenAndServe at %s", name, fset.Position(sel.Pos()))
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("no non-test sources found in package directory")
	}
}
