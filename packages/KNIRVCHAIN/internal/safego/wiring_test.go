package safego

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Wiring check: every goroutine in the files this package protects is either
// wrapped (safego.Go, safeGo, or a deferred Recover as the first statement) or
// is on the explicit report-only list below. A new raw `go` statement, or an
// unwrapped site turned back into a raw one, fails this test.
//
// Tests run with the package directory as cwd, so sibling packages are ../<pkg>.

type wiringCase struct {
	file string
	// unwrapped is how many raw `go` statements are allowed to remain, each one
	// a report-only site from reports/DIRECT_SafeGoShared.md.
	unwrapped int
}

var wiringCases = []wiringCase{
	{file: "../agent/delegator.go", unwrapped: 0},
	{file: "../p2p/p2p_consensus.go", unwrapped: 0},
	// The HTTP listener and broadcast/alert/metric loops are supervised: no raw go statement remains.
	{file: "../dataengine/websocket_server.go", unwrapped: 0},
	{file: "../network/reverse_proxy.go", unwrapped: 0},
	// The HTTP shutdown and discovery close goroutines defer Recover first (see TestNamedWrapsPresent).
	{file: "../blockchain/blockchain_server.go", unwrapped: 0},
}

// isWrapped reports whether a go statement is contained: its body starts with
// `defer safego.Recover(...)`.
func isWrapped(g *ast.GoStmt) bool {
	call := g.Call
	lit, ok := call.Fun.(*ast.FuncLit)
	if !ok || len(lit.Body.List) == 0 {
		return false
	}
	def, ok := lit.Body.List[0].(*ast.DeferStmt)
	if !ok {
		return false
	}
	sel, ok := def.Call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "safego" && sel.Sel.Name == "Recover"
}

func TestGoroutineSitesAreWrappedOrReportOnly(t *testing.T) {
	for _, tc := range wiringCases {
		fset := token.NewFileSet()
		path, err := filepath.Abs(wiringPath(tc.file))
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", tc.file, err)
		}
		var unwrapped []string
		ast.Inspect(f, func(n ast.Node) bool {
			g, ok := n.(*ast.GoStmt)
			if !ok {
				return true
			}
			if !isWrapped(g) {
				unwrapped = append(unwrapped, fset.Position(g.Go).String())
			}
			return true
		})
		if len(unwrapped) != tc.unwrapped {
			t.Errorf("%s: %d unwrapped go statements, want %d: %s",
				tc.file, len(unwrapped), tc.unwrapped, strings.Join(unwrapped, ", "))
		}
	}
}

// The cleanup loops and the announce goroutines in blockchain_server.go are the
// sites this unit wraps by name. Check the named wraps are present.
func TestNamedWrapsPresent(t *testing.T) {
	src := readFile(t, "../blockchain/blockchain_server.go")
	if n := strings.Count(src, `safeGo("blockchain.cleanupExpiredRegistrations", cleanupExpiredRegistrations)`); n != 2 {
		t.Errorf("cleanupExpiredRegistrations wraps: want 2, got %d", n)
	}
	if n := strings.Count(src, `defer safego.Recover("blockchain.announceMCPCapability")`); n != 2 {
		t.Errorf("announceMCPCapability wraps: want 2, got %d", n)
	}
	if n := strings.Count(src, `defer safego.Recover("blockchain.announceMintedResource")`); n != 1 {
		t.Errorf("announceMintedResource wraps: want 1, got %d", n)
	}
	checks := map[string][]string{
		"../agent/delegator.go":              {`safego.Go("agent.delegator"`},
		"../p2p/p2p_consensus.go":            {`safego.Go("p2p.runForkResolution"`},
		"../dataengine/websocket_server.go":  {`safego.Go("dataengine.handleClient"`, `safego.SuperviseGo("dataengine.alerts"`, `safego.SuperviseGo("dataengine.metrics"`, `safego.SuperviseGo("dataengine.handleBroadcasts"`, `safego.SuperviseGo("dataengine.listener"`},
		"../network/reverse_proxy.go":        {`safego.Go("network.dataengineWS"`, `safego.Go("network.handleBroadcasts"`},
		"../blockchain/blockchain_server.go": {`defer safego.Recover("blockchain.httpShutdown")`, `defer safego.Recover("blockchain.discoveryClose")`},
	}
	for file, wants := range checks {
		body := readFile(t, file)
		for _, w := range wants {
			if !strings.Contains(body, w) {
				t.Errorf("%s: missing wrap %s", file, w)
			}
		}
	}
}

// wiringPath maps a "../<pkg>/<file>" test path onto SAFEGO_WIRING_ROOT when it
// is set. That lets a mutation run check a scratch mirror of the files, which
// the compiler overlay cannot reach. Unset, it reads the live tree.
func wiringPath(rel string) string {
	root := os.Getenv("SAFEGO_WIRING_ROOT")
	if root == "" {
		return rel
	}
	return filepath.Join(root, strings.TrimPrefix(rel, "../"))
}

func readFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(wiringPath(rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}
