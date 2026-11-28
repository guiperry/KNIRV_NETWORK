package blockchain

// Guards added by DIRECT_ChainGuardTest3 (see chain_socket_guard_test.go):
//   - The route table in BlockchainServer.Prepare has a pinned registration count
//     and no duplicate path pattern.
//   - No production file of this module registers on http.DefaultServeMux, and
//     no server or serve call uses a nil Handler (which is DefaultServeMux),
//     outside an explicit allowlist. The scan is static and names file:line.
//   - Request and header types reached through a net/http import alias or a type
//     alias are tracked by the credential scan (aliasScanFixtures).
//
// No test here opens a listener, touches a key file, or reads the network. Every
// mutant lives in memory; no test writes into the repository.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// wantChainSocketRoutes is the number of HandleFunc/Handle registrations in
// BlockchainServer.Prepare, the chain.sock route table. It is pinned so a route
// removed or added without updating this constant fails
// TestChainSocketRouteTablePinned. A deliberate route change updates this number
// in the same change, after the new route's gate has been reviewed.
const wantChainSocketRoutes = 67

// routeReg is one HandleFunc/Handle registration in Prepare.
type routeReg struct {
	pattern string // the resolved path pattern
	pos     string // file:line
}

// parseAll parses every source in srcs. A parse failure fails the test.
func parseAll(t *testing.T, srcs map[string][]byte) (*token.FileSet, map[string]*ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for name, src := range srcs {
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files[name] = f
	}
	return fset, files
}

// replaceOnce replaces the one occurrence of old in file with repl. The occurrence
// count is checked so a mutation cannot silently miss its target.
func replaceOnce(t *testing.T, srcs map[string][]byte, file, old, repl string) {
	t.Helper()
	src := string(srcs[file])
	if n := strings.Count(src, old); n != 1 {
		t.Fatalf("anchor %q occurs %d times in %s, want 1", old, n, file)
	}
	srcs[file] = []byte(strings.Replace(src, old, repl, 1))
}

// addRawFixture adds an in-memory file with the full source given.
func addRawFixture(srcs map[string][]byte, name, src string) {
	srcs[name] = []byte(src)
}

// prepareRouteRegs returns every HandleFunc/Handle call in Prepare with its
// resolved path pattern. A pattern that does not resolve to one string is a
// finding, because a duplicate could hide behind it.
func prepareRouteRegs(t *testing.T, srcs map[string][]byte) (regs []routeReg, findings []string) {
	t.Helper()
	fset, files := parseAll(t, srcs)
	defs := indexStringDefs(files)
	var prepare *ast.FuncDecl
	for _, f := range files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil && fn.Name.Name == "Prepare" && fn.Recv != nil {
				prepare = fn
			}
		}
	}
	if prepare == nil {
		t.Fatal("BlockchainServer.Prepare not found in package sources")
	}
	ast.Inspect(prepare.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") {
			return true
		}
		pos := posString(fset, call.Pos())
		if len(call.Args) < 1 {
			findings = append(findings, pos+" Prepare: route registration with no pattern")
			return true
		}
		vals, ok := evalKey(call.Args[0], defs, 0)
		if !ok || len(vals) != 1 {
			findings = append(findings, pos+" Prepare: route pattern "+exprText(call.Args[0])+" does not resolve to one string")
			return true
		}
		regs = append(regs, routeReg{pattern: vals[0], pos: pos})
		return true
	})
	return regs, findings
}

// checkRouteCount compares the registration count with the pinned constant.
func checkRouteCount(regs []routeReg, want int) []string {
	if len(regs) == want {
		return nil
	}
	return []string{fmt.Sprintf("Prepare has %d route registrations but wantChainSocketRoutes is %d; a deliberate route add or remove must update wantChainSocketRoutes", len(regs), want)}
}

// checkRouteDuplicates reports every registration of a path pattern that an
// earlier registration already holds.
func checkRouteDuplicates(regs []routeReg) []string {
	first := map[string]string{}
	var out []string
	for _, r := range regs {
		if prev, ok := first[r.pattern]; ok {
			out = append(out, fmt.Sprintf("%s: duplicate registration of %q (first at %s)", r.pos, r.pattern, prev))
			continue
		}
		first[r.pattern] = r.pos
	}
	return out
}

func TestChainSocketRouteTablePinned(t *testing.T) {
	regs, findings := prepareRouteRegs(t, parsePackageSources(t))
	findings = append(findings, checkRouteCount(regs, wantChainSocketRoutes)...)
	findings = append(findings, checkRouteDuplicates(regs)...)
	if len(findings) > 0 {
		t.Fatalf("chain.sock route table:\n%s", strings.Join(findings, "\n"))
	}
}

// TestChainSocketRouteCountConstantIsExact checks the pin itself: the live count
// is accepted, and a constant one lower or one higher is rejected.
func TestChainSocketRouteCountConstantIsExact(t *testing.T) {
	regs, findings := prepareRouteRegs(t, parsePackageSources(t))
	if len(findings) > 0 {
		t.Fatalf("route table not resolvable:\n%s", strings.Join(findings, "\n"))
	}
	if got := checkRouteCount(regs, wantChainSocketRoutes); len(got) != 0 {
		t.Fatalf("live route table fails its own pin: %v", got)
	}
	for _, off := range []int{wantChainSocketRoutes - 1, wantChainSocketRoutes + 1} {
		if len(checkRouteCount(regs, off)) == 0 {
			t.Fatalf("a pinned count of %d was accepted for %d live registrations", off, len(regs))
		}
	}
}

func TestChainSocketRouteTableMutantsAreCaught(t *testing.T) {
	cases := []struct {
		name      string
		edit      func(t *testing.T, srcs map[string][]byte)
		wantCount bool
		wantDup   bool
		wantSub   string // the duplicate finding must mention this
	}{
		{
			name: "route-added",
			edit: func(t *testing.T, srcs map[string][]byte) {
				insertAfterOnce(t, srcs, "blockchain_server.go", pingAnchor, "\n\tmux.HandleFunc(\"/zz-added\", bcs.handlePing)")
			},
			wantCount: true,
		},
		{
			name: "route-removed",
			edit: func(t *testing.T, srcs map[string][]byte) {
				replaceOnce(t, srcs, "blockchain_server.go", pingAnchor, "")
			},
			wantCount: true,
		},
		{
			name: "duplicate-of-existing-path",
			edit: func(t *testing.T, srcs map[string][]byte) {
				insertAfterOnce(t, srcs, "blockchain_server.go", pingAnchor, "\n\tmux.HandleFunc(\"/ping\", bcs.handlePing)")
			},
			wantCount: true,
			wantDup:   true,
			wantSub:   `duplicate registration of "/ping"`,
		},
		{
			name: "duplicate-of-new-path",
			edit: func(t *testing.T, srcs map[string][]byte) {
				insertAfterOnce(t, srcs, "blockchain_server.go", pingAnchor,
					"\n\tmux.HandleFunc(\"/ping2\", bcs.handlePing)\n\tmux.HandleFunc(\"/ping2\", bcs.handlePing)")
			},
			wantCount: true,
			wantDup:   true,
			wantSub:   `duplicate registration of "/ping2"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srcs := parsePackageSources(t)
			tc.edit(t, srcs)
			regs, findings := prepareRouteRegs(t, srcs)
			if len(findings) > 0 {
				t.Fatalf("mutant route table not resolvable:\n%s", strings.Join(findings, "\n"))
			}
			count := checkRouteCount(regs, wantChainSocketRoutes)
			dup := checkRouteDuplicates(regs)
			if (len(count) > 0) != tc.wantCount {
				t.Fatalf("count check: findings %v, want failure %v", count, tc.wantCount)
			}
			if (len(dup) > 0) != tc.wantDup {
				t.Fatalf("duplicate check: findings %v, want failure %v", dup, tc.wantDup)
			}
			if tc.wantSub != "" && !strings.Contains(strings.Join(dup, "\n"), tc.wantSub) {
				t.Fatalf("duplicate finding does not mention %q: %v", tc.wantSub, dup)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// DefaultServeMux and nil Handler, module-wide.
// ---------------------------------------------------------------------------

// moduleRootRel is the KNIRVCHAIN module root, relative to the package directory
// (go test runs in internal/blockchain).
const moduleRootRel = "../.."

// moduleSources reads every non-test .go file of the module, keyed by its
// module-relative slash path. vendor, testdata, node_modules and dot directories
// are skipped.
func moduleSources(t *testing.T) map[string][]byte {
	t.Helper()
	if _, err := os.Stat(filepath.Join(moduleRootRel, "go.mod")); err != nil {
		t.Fatalf("module root %s has no go.mod: %v", moduleRootRel, err)
	}
	out := map[string][]byte{}
	err := filepath.WalkDir(moduleRootRel, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != moduleRootRel && (strings.HasPrefix(d.Name(), ".") || d.Name() == "vendor" ||
				d.Name() == "testdata" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(moduleRootRel, path)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = raw
		return nil
	})
	if err != nil {
		t.Fatalf("walk module %s: %v", moduleRootRel, err)
	}
	return out
}

// defaultMuxAllow maps "<file>:<enclosing function>" to the number of
// DefaultServeMux registrations or references allowed there.
var defaultMuxAllow = map[string]int{
	// RegisterTransactionSearchHandlers (transaction_search.go) has no caller and is
	// served by no listener (DIRECT_TxSearchListener). Deleting or moving it is an
	// owner decision; until then its one registration is the only one allowed.
	"internal/blockchain/transaction_search.go:RegisterTransactionSearchHandlers": 1,
}

// nilHandlerAllow maps "<file>:<enclosing function>" to the number of http.Server
// literals with a nil Handler, or serve calls with a nil handler, allowed there.
// It is empty: the placeholder servers in NewBlockchainServer and SetListenAddr
// install notFoundHandler (DIRECT_ChainServerNilHandler), and
// StartListenAndServe refuses to listen before Prepare has run.
var nilHandlerAllow = map[string]int{}

// serveMuxHit is a registration on, or reference to, http.DefaultServeMux, or a
// server or serve call with a nil handler (which serves DefaultServeMux).
type serveMuxHit struct {
	key, pos, what string
	nilHandler     bool
}

// handlerArgIndex is the position of the handler argument in the package-level
// net/http serve functions.
var handlerArgIndex = map[string]int{"ListenAndServe": 1, "ListenAndServeTLS": 3, "Serve": 1, "ServeTLS": 1}

// TestHandlerArgIndexMatchesNetHTTPSignatures checks every handlerArgIndex entry
// against the real net/http function signatures (via reflect). The handler is the
// one parameter of type http.Handler, and its position must match the table.
func TestHandlerArgIndexMatchesNetHTTPSignatures(t *testing.T) {
	handlerType := reflect.TypeOf((*http.Handler)(nil)).Elem()
	real := map[string]any{
		"ListenAndServe":    http.ListenAndServe,
		"ListenAndServeTLS": http.ListenAndServeTLS,
		"Serve":             http.Serve,
		"ServeTLS":          http.ServeTLS,
	}
	if len(real) != len(handlerArgIndex) {
		t.Fatalf("handlerArgIndex has %d entries, the signature table has %d", len(handlerArgIndex), len(real))
	}
	for name, fn := range real {
		idx, ok := handlerArgIndex[name]
		if !ok {
			t.Fatalf("handlerArgIndex has no entry for http.%s", name)
		}
		ft := reflect.TypeOf(fn)
		found, count := -1, 0
		for i := 0; i < ft.NumIn(); i++ {
			if ft.In(i) == handlerType {
				found = i
				count++
			}
		}
		if count != 1 || found != idx {
			t.Fatalf("http.%s: handler parameter at index %d (count %d), handlerArgIndex says %d",
				name, found, count, idx)
		}
	}
}

func isNilIdent(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "nil"
}

// hasHandlerField reports whether an http.Server literal sets a non-nil Handler.
func hasHandlerField(lit *ast.CompositeLit) bool {
	for _, el := range lit.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Handler" {
			return !isNilIdent(kv.Value)
		}
	}
	return false
}

// serveMuxHits finds every DefaultServeMux use, and every nil-handler server or
// serve call, in the given files. Each hit is keyed by the function that holds it.
func serveMuxHits(fset *token.FileSet, files map[string]*ast.File) []serveMuxHit {
	var hits []serveMuxHit
	for name, f := range files {
		local := httpImportNames(f)
		if len(local) == 0 {
			continue
		}
		for _, d := range f.Decls {
			enclosing := "<package>"
			if fn, ok := d.(*ast.FuncDecl); ok {
				enclosing = fn.Name.Name
			}
			key := name + ":" + enclosing
			add := func(p token.Pos, what string, nilHandler bool) {
				hits = append(hits, serveMuxHit{key: key, pos: posString(fset, p), what: what, nilHandler: nilHandler})
			}
			ast.Inspect(d, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.SelectorExpr:
					if id, ok := x.X.(*ast.Ident); ok && local[id.Name] && x.Sel.Name == "DefaultServeMux" {
						add(x.Pos(), "references http.DefaultServeMux", false)
					}
				case *ast.CallExpr:
					sel, ok := x.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					id, ok := sel.X.(*ast.Ident)
					if !ok || !local[id.Name] {
						return true
					}
					if sel.Sel.Name == "Handle" || sel.Sel.Name == "HandleFunc" {
						add(x.Pos(), "registers "+id.Name+"."+sel.Sel.Name+" on http.DefaultServeMux", false)
					}
					if idx, ok := handlerArgIndex[sel.Sel.Name]; ok && len(x.Args) > idx && isNilIdent(x.Args[idx]) {
						add(x.Pos(), "calls "+id.Name+"."+sel.Sel.Name+" with a nil handler (serves http.DefaultServeMux)", true)
					}
				case *ast.CompositeLit:
					sel, ok := x.Type.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "Server" {
						return true
					}
					id, ok := sel.X.(*ast.Ident)
					if !ok || !local[id.Name] {
						return true
					}
					if !hasHandlerField(x) {
						add(x.Pos(), "http.Server literal with a nil Handler (serves http.DefaultServeMux)", true)
					}
				}
				return true
			})
		}
	}
	return hits
}

// serveMuxFindings applies the allowlists. A key may hold up to its allowed
// number of hits of each kind. A key with more reports every one of its hits.
func serveMuxFindings(hits []serveMuxHit, defaultAllow, nilAllow map[string]int) []string {
	type group struct {
		key        string
		nilHandler bool
	}
	groups := map[group][]serveMuxHit{}
	for _, h := range hits {
		g := group{h.key, h.nilHandler}
		groups[g] = append(groups[g], h)
	}
	var out []string
	for g, hs := range groups {
		allow := defaultAllow[g.key]
		if g.nilHandler {
			allow = nilAllow[g.key]
		}
		if len(hs) <= allow {
			continue
		}
		for _, h := range hs {
			out = append(out, fmt.Sprintf("%s: %s (%s); the allowlist permits %d here", h.pos, h.what, h.key, allow))
		}
	}
	sort.Strings(out)
	return out
}

// serveMuxHitsFor runs the scan over module sources in memory.
func serveMuxHitsFor(t *testing.T, srcs map[string][]byte) []serveMuxHit {
	t.Helper()
	fset, files := parseAll(t, srcs)
	return serveMuxHits(fset, files)
}

func TestChainSocketNoDefaultServeMuxOrNilHandler(t *testing.T) {
	srcs := moduleSources(t)
	if len(srcs) < 50 {
		t.Fatalf("module scan found only %d production files; the scan would be vacuous", len(srcs))
	}
	hits := serveMuxHitsFor(t, srcs)

	// Vacuity guard: the one allowlisted registration must be seen, or the scan is
	// blind to the registrations it exists to catch.
	const allowedKey = "internal/blockchain/transaction_search.go:RegisterTransactionSearchHandlers"
	seen := false
	for _, h := range hits {
		if h.key == allowedKey && strings.HasPrefix(h.what, "registers http.HandleFunc") {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("scan did not see the allowlisted registration in %s; the scan is blind", allowedKey)
	}
	if findings := serveMuxFindings(hits, defaultMuxAllow, nilHandlerAllow); len(findings) > 0 {
		t.Fatalf("production code uses http.DefaultServeMux or a nil Handler outside the allowlist:\n%s",
			strings.Join(findings, "\n"))
	}
}

func TestChainSocketDefaultMuxGuardMutantsAreCaught(t *testing.T) {
	const srvAnchor = "bcs.server.Addr = addr"
	const txAnchor = `http.HandleFunc("/api/transactions/search", HandleSearchTransactions(cm))`
	cases := []struct {
		name    string
		edit    func(t *testing.T, srcs map[string][]byte)
		wantSub string
	}{
		{
			name: "handlefunc-in-new-file",
			edit: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "internal/blockchain/zz_fx_mux.go",
					"package blockchain\n\nimport \"net/http\"\n\nfunc fxRegister() {\n\thttp.HandleFunc(\"/zz-fx\", func(w http.ResponseWriter, r *http.Request) {})\n}\n")
			},
			wantSub: "zz_fx_mux.go:",
		},
		{
			name: "second-registration-in-allowlisted-function",
			edit: func(t *testing.T, srcs map[string][]byte) {
				replaceOnce(t, srcs, "internal/blockchain/transaction_search.go", txAnchor,
					txAnchor+"\n\thttp.HandleFunc(\"/zz-second\", HandleSearchTransactions(cm))")
			},
			wantSub: "transaction_search.go:",
		},
		{
			name: "default-mux-reference-in-new-file",
			edit: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "internal/blockchain/zz_fx_muxref.go",
					"package blockchain\n\nimport \"net/http\"\n\nvar fxMux = http.DefaultServeMux\n")
			},
			wantSub: "references http.DefaultServeMux",
		},
		{
			name: "nil-handler-server-literal-in-new-file",
			edit: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "internal/blockchain/zz_fx_srv.go",
					"package blockchain\n\nimport \"net/http\"\n\nvar fxSrv = &http.Server{Addr: \":0\", Handler: nil}\n")
			},
			wantSub: "zz_fx_srv.go:",
		},
		{
			name: "nil-handler-serve-call-in-new-file",
			edit: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "internal/blockchain/zz_fx_run.go",
					"package blockchain\n\nimport \"net/http\"\n\nfunc fxRun() error {\n\treturn http.ListenAndServe(\":0\", nil)\n}\n")
			},
			wantSub: "with a nil handler",
		},
		{
			name: "tls-nil-handler-in-new-file",
			edit: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "internal/blockchain/zz_fx_tls.go",
					"package blockchain\n\nimport \"net/http\"\n\nfunc fxTLS() error {\n\treturn http.ListenAndServeTLS(\":0\", \"c.pem\", \"k.pem\", nil)\n}\n")
			},
			wantSub: "with a nil handler",
		},
		{
			name: "serve-tls-nil-handler-in-new-file",
			edit: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "internal/blockchain/zz_fx_stls.go",
					"package blockchain\n\nimport (\n\t\"net\"\n\t\"net/http\"\n)\n\nfunc fxSTLS(l net.Listener) error {\n\treturn http.ServeTLS(l, nil, \"c.pem\", \"k.pem\")\n}\n")
			},
			wantSub: "with a nil handler",
		},
		{
			name: "placeholder-constructor-handler-reverted-to-nil",
			edit: func(t *testing.T, srcs map[string][]byte) {
				replaceOnce(t, srcs, "internal/blockchain/blockchain_server.go",
					"server: &http.Server{Handler: notFoundHandler},", "server: &http.Server{},")
			},
			wantSub: "blockchain_server.go:",
		},
		{
			name: "placeholder-setlistenaddr-handler-reverted-to-nil",
			edit: func(t *testing.T, srcs map[string][]byte) {
				replaceOnce(t, srcs, "internal/blockchain/blockchain_server.go",
					"bcs.server = &http.Server{Handler: notFoundHandler}", "bcs.server = &http.Server{}")
			},
			wantSub: "blockchain_server.go:",
		},
		{
			name: "extra-nil-literal-in-allowlisted-placeholder-function",
			edit: func(t *testing.T, srcs map[string][]byte) {
				replaceOnce(t, srcs, "internal/blockchain/blockchain_server.go", srvAnchor, srvAnchor+"\n\t_ = &http.Server{}")
			},
			wantSub: "blockchain_server.go:",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srcs := moduleSources(t)
			tc.edit(t, srcs)
			findings := serveMuxFindings(serveMuxHitsFor(t, srcs), defaultMuxAllow, nilHandlerAllow)
			joined := strings.Join(findings, "\n")
			if len(findings) == 0 || !strings.Contains(joined, tc.wantSub) {
				t.Fatalf("guard missed the mutant (want a finding mentioning %q), findings:\n%s", tc.wantSub, joined)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Aliased net/http imports and aliased request or header types.
// ---------------------------------------------------------------------------

// aliasScanFixtures are blind-spot shapes the credential scan must report. Each
// one names its request or header through an import alias or a type alias.
func aliasScanFixtures() []scanFixture {
	return []scanFixture{
		{
			name:    "import-alias-request-header",
			wantSub: "handleFxImportAlias",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "zz_fx_importalias.go", `package blockchain

import nh "net/http"

func (bcs *BlockchainServer) handleFxImportAlias(w nh.ResponseWriter, q *nh.Request) {
	_ = q.Header.Get("Author" + "ization")
}
`)
			},
		},
		{
			name:    "import-alias-cookie-method",
			wantSub: "handleFxImportCookie",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "zz_fx_importcookie.go", `package blockchain

import nh "net/http"

func (bcs *BlockchainServer) handleFxImportCookie(w nh.ResponseWriter, q *nh.Request) {
	c, _ := q.Cookie("session")
	_ = c
}
`)
			},
		},
		{
			name:    "type-alias-request",
			wantSub: "handleFxTypeAlias",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "zz_fx_typealias.go", `package blockchain

import "net/http"

type fxReq = http.Request

func (bcs *BlockchainServer) handleFxTypeAlias(w http.ResponseWriter, q *fxReq) {
	_ = q.Header.Get("Author" + "ization")
}
`)
			},
		},
		{
			name:    "type-alias-of-alias-request",
			wantSub: "handleFxAliasChain",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "zz_fx_aliaschain.go", `package blockchain

import "net/http"

type fxReqA = http.Request
type fxReqB = fxReqA

func (bcs *BlockchainServer) handleFxAliasChain(w http.ResponseWriter, q *fxReqB) {
	_ = q.Header.Get("Author" + "ization")
}
`)
			},
		},
		{
			name:    "type-alias-header",
			wantSub: "fxReadHdr",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "zz_fx_hdralias.go", `package blockchain

import "net/http"

type fxHdr = http.Header

func fxReadHdr(h fxHdr) string {
	return h.Get("Author" + "ization")
}
`)
			},
		},
		{
			name:    "import-alias-header-type-alias",
			wantSub: "fxReadHdrN",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "zz_fx_hdrnalias.go", `package blockchain

import nh "net/http"

type fxHdrN = nh.Header

func fxReadHdrN(h fxHdrN) string {
	return h.Get("Author" + "ization")
}
`)
			},
		},
		{
			name:    "type-alias-header-indexed",
			wantSub: "fxIdxHdr",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addRawFixture(srcs, "zz_fx_hdridx.go", `package blockchain

import "net/http"

type fxHdrI = http.Header

func fxIdxHdr(h fxHdrI) string {
	_ = h["Coo" + "kie"]
	return ""
}
`)
			},
		},
	}
}

// TestChainSocketScannerAliasControlIsClean is the negative control for the
// alias fixtures: reads of non-credential headers through aliases stay clean.
func TestChainSocketScannerAliasControlIsClean(t *testing.T) {
	srcs := parsePackageSources(t)
	addRawFixture(srcs, "zz_fx_aliascontrol.go", `package blockchain

import nh "net/http"

type fxCtlHdr = nh.Header

func (bcs *BlockchainServer) handleFxAliasControl(w nh.ResponseWriter, q *nh.Request) {
	_ = q.Header.Get("Content-Type")
}

func fxCtlRead(h fxCtlHdr) string {
	return h.Get("Accept")
}
`)
	findings, _ := credentialReadFindings(t, srcs)
	for _, f := range findings {
		if strings.Contains(f, "handleFxAliasControl") || strings.Contains(f, "fxCtlRead") {
			t.Fatalf("alias control flagged: %s", f)
		}
	}
}
