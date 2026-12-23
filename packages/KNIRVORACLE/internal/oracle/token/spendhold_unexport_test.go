package token

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// exportedCaptureMethods lists the exported methods of NRN whose name starts with
// "Capture" in one Go source file.
func exportedCaptureMethods(t *testing.T, name string, src any) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var out []string
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv == nil || len(fd.Recv.List) != 1 || !fd.Name.IsExported() || !strings.HasPrefix(fd.Name.Name, "Capture") {
			continue
		}
		recv := fd.Recv.List[0].Type
		if star, ok := recv.(*ast.StarExpr); ok {
			recv = star.X
		}
		if id, ok := recv.(*ast.Ident); ok && id.Name == "NRN" {
			out = append(out, fd.Name.Name)
		}
	}
	return out
}

// Q509 (OQ-543 owner option A): the production package exports exactly two captures,
// CaptureWithReceipt (legacy bare receipt id) and CaptureWithSignedReceipt (verified
// provider-signed path). No receipt-less exported Capture; tests reach the shared body
// through a test-only helper (spendhold_capture_helper_test.go).
func TestOnlyCaptureWithReceiptIsExportedInProduction(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	scanned := 0
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		scanned++
		got = append(got, exportedCaptureMethods(t, n, nil)...)
	}
	if scanned == 0 {
		t.Fatal("no production files scanned: the check did not run")
	}
	sort.Strings(got)
	if want := []string{"CaptureWithReceipt", "CaptureWithSignedReceipt"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("exported NRN capture methods in production = %v, want %v", got, want)
	}
}

// Negative control: the scanner does flag a receipt-less exported capture, so the
// test above cannot pass by scanning nothing.
func TestCaptureScannerFlagsAnExportedReceiptlessCapture(t *testing.T) {
	src := "package token\n" +
		"func (n *NRN) Capture(holdID, callID string) error { return nil }\n" +
		"func (n NRN) CaptureLegacy() {}\n" +
		"func (n *NRN) capture() {}\n" +
		"func (n *Other) CaptureOther() {}\n" +
		"func Capture() {}\n"
	got := exportedCaptureMethods(t, "synthetic.go", src)
	sort.Strings(got)
	if want := []string{"Capture", "CaptureLegacy"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("scanner found %v, want %v (exported NRN methods only)", got, want)
	}
}
