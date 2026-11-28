package blockchain

// Guard tests for the chain.sock mux (DIRECT_ChainGuardTest, DIRECT_ChainGuardTest2).
//
// The mux is built inline in BlockchainServer.Prepare (blockchain_server.go).
// Each test builds it through Prepare itself, so the routes under test are the
// routes the socket server serves, not a copy.
//
// Three checks:
//   1. TestChainSocketHandlersNeverReadCredentialHeaders: a static AST scan of
//      this package. Roots: every bcs.<name> handler Prepare registers,
//      corsMiddleware (it wraps every route), every function with a
//      *http.Request or http.Header parameter, and every closure with one. The
//      scan follows calls by name inside the package. It flags: a credential
//      name as a literal, a package or local constant, a concatenation, or an
//      http.CanonicalHeaderKey/strings case of one; Cookie(), Cookies() and
//      BasicAuth() on a request; httputil.DumpRequest; a header read whose key
//      it cannot resolve; and any other use of the whole request or header
//      map. A net/http import under any local name (h "net/http") and a type
//      alias of http.Request or http.Header (type R = http.Request, including
//      an alias of an alias) are resolved, so a request typed through them is
//      tracked. Count check: every HandleFunc/Handle call in Prepare must be a
//      bcs.<name> handler or the promhttp /metrics handler, so a closure or an
//      alias registration fails the test.
//      TestChainSocketScannerCatchesBlindSpots injects each blind-spot shape as
//      a fixture and requires the scan to report it.
//   2. TestChainSocketAdminRoutesSpellingVariants: admin-gated routes, with
//      spelling variants, must return the mux's own 404 or a redirect, or
//      gorilla's own method-mismatch 405, and never reach a handler.
//   3. TestChainSocketMintRevokeFailClosed: internal-token gated mint and
//      revoke routes fail closed (503 when the token is unset, 401 on a
//      missing or wrong token).
//
// Known limits (the scan cannot see these; accepted and documented by the
// supervisor decision of 2026-11-25, not a gap to close here):
//   - Cross-package flows. It parses only this package. A handler that passes
//     *http.Request or http.Header to a function in another package is not
//     followed (DumpRequest is named).
//   - Struct fields. It tracks a value by name: parameters typed as a request
//     or header and locals assigned from them. A request held in a struct
//     field (x.req.Header) is not tracked.
//   - Names are package-wide, not scoped. A name tracked as a request in one
//     function is tracked in every function of the package. This can only add
//     findings, never hide one.
//   - Reflection and unsafe are not modelled.
//   - Gorilla's own 405 and a handler's 405 with identical headers and an
//     empty body cannot be told apart at the HTTP layer. Test 2 accepts a 405
//     only when it matches gorilla's own sample from this mux.
//   - Routes outside Prepare. The count check covers Prepare only. Credential
//     reads in a handler registered elsewhere are still caught, if the handler
//     is reached as a request-taking function.
//   - RegisterTransactionSearchHandlers (transaction_search.go) registers on
//     http.DefaultServeMux, not on this mux. Its closure is scanned as a
//     request-taking function. chain_mux_guard_test.go pins that registration
//     to its allowlisted file and function.
//
// No test here opens a TCP listener, touches a real key file, or reads the
// network. Every test uses t.TempDir and t.Setenv.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// chainSocketMux returns the handler the chain.sock server serves. It is the
// handler Prepare installs on bcs.server, so the route table is the real one.
func chainSocketMux(t *testing.T) http.Handler {
	t.Helper()
	bcs := &BlockchainServer{
		socketPath:    filepath.Join(t.TempDir(), "chain.sock"),
		BlockchainPtr: &BlockchainStruct{ChainID: "KNIRVCHAIN-GUARD-TEST"},
	}
	if _, err := bcs.Prepare(); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if bcs.server == nil || bcs.server.Handler == nil {
		t.Fatal("Prepare did not install a handler on bcs.server")
	}
	return bcs.server.Handler
}

// ---------------------------------------------------------------------------
// 1. Static scan: no handler reachable from the chain.sock mux reads credentials.
// ---------------------------------------------------------------------------

// credentialHeaderNames are the request headers the gateway strips before the
// chain sees a request (forward_headers.go stripChainCredentialHeaders). No
// chain handler may read any of them.
var credentialHeaderNames = map[string]bool{
	"authorization":       true,
	"cookie":              true,
	"proxy-authorization": true,
}

// parsePackageSources reads every non-test .go file in the package directory
// (go test runs with cwd = the package directory). Test files are excluded so
// the scan covers production code only.
func parsePackageSources(t *testing.T) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	out := map[string][]byte{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		out[name] = raw
	}
	return out
}

// allowedForeignRoutes are the handler expressions Prepare may register that
// are not bcs.<name> methods. promhttp.Handler(...) serves /metrics. It is a
// library handler, so the scan does not look inside it.
var allowedForeignRoutes = map[string]bool{"promhttp.Handler(...)": true}

// headerReadMethods read a request header by key. headerWriteMethods change
// it and are not reads.
var headerReadMethods = map[string]bool{"Get": true, "Values": true}
var headerWriteMethods = map[string]bool{"Set": true, "Add": true, "Del": true}

// requestCredentialMethods read a credential without a literal header key.
var requestCredentialMethods = map[string]bool{"Cookie": true, "Cookies": true, "BasicAuth": true}

// requestDumpFuncs serialize a whole request, Authorization included.
var requestDumpFuncs = map[string]bool{"DumpRequest": true, "DumpRequestOut": true}

// exprText is a short description of an expression, for findings.
func exprText(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprText(x.X) + "." + x.Sel.Name
	case *ast.CallExpr:
		return exprText(x.Fun) + "(...)"
	case *ast.FuncLit:
		return "func literal"
	case *ast.BasicLit:
		return x.Value
	}
	return "expression"
}

func posString(fset *token.FileSet, p token.Pos) string {
	pos := fset.Position(p)
	return pos.Filename + ":" + strconv.Itoa(pos.Line)
}

// typeScope resolves the net/http names a file can use for a request or header
// type. local is the set of names the file imports net/http under (an aliased
// import such as h "net/http" counts as h). reqTypes and hdrTypes are the
// package-level aliases of http.Request and http.Header (type R = http.Request),
// shared by every file.
type typeScope struct {
	local    map[string]bool
	reqTypes map[string]bool
	hdrTypes map[string]bool
}

// httpImportNames returns the local names a file imports "net/http" under. A
// dot or blank import names no selector, so it is skipped.
func httpImportNames(f *ast.File) map[string]bool {
	out := map[string]bool{}
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != "net/http" {
			continue
		}
		name := "http"
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name != "_" && name != "." {
			out[name] = true
		}
	}
	return out
}

// selectsHTTP reports whether e is <local>.<sel> for one of the net/http import
// names in local.
func selectsHTTP(e ast.Expr, local map[string]bool, sel string) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok || s.Sel.Name != sel {
		return false
	}
	id, ok := s.X.(*ast.Ident)
	return ok && local[id.Name]
}

// isRequestPtr reports whether a parameter type is *http.Request under any
// net/http import name, or *R for a package-level alias R of http.Request.
func (s typeScope) isRequestPtr(e ast.Expr) bool {
	star, ok := e.(*ast.StarExpr)
	if !ok {
		return false
	}
	if selectsHTTP(star.X, s.local, "Request") {
		return true
	}
	id, ok := star.X.(*ast.Ident)
	return ok && s.reqTypes[id.Name]
}

// isHeaderType reports whether a parameter type is http.Header under any
// net/http import name, or an alias of it.
func (s typeScope) isHeaderType(e ast.Expr) bool {
	if selectsHTTP(e, s.local, "Header") {
		return true
	}
	id, ok := e.(*ast.Ident)
	return ok && s.hdrTypes[id.Name]
}

// takesRequest reports whether a function type has a *http.Request or an
// http.Header parameter. Either one carries request data into the function.
func (s typeScope) takesRequest(ft *ast.FuncType) bool {
	if ft == nil || ft.Params == nil {
		return false
	}
	for _, fld := range ft.Params.List {
		if s.isRequestPtr(fld.Type) || s.isHeaderType(fld.Type) {
			return true
		}
	}
	return false
}

// packageTypeScopes builds the type scope of every file. The request and header
// aliases are collected package-wide and resolved to a fixed point, so an alias
// of an alias is still tracked.
func packageTypeScopes(files map[string]*ast.File) map[string]typeScope {
	reqTypes, hdrTypes := map[string]bool{}, map[string]bool{}
	scopes := map[string]typeScope{}
	type alias struct {
		name, file string
		typ        ast.Expr
	}
	var aliases []alias
	for name, f := range files {
		scopes[name] = typeScope{local: httpImportNames(f), reqTypes: reqTypes, hdrTypes: hdrTypes}
		ast.Inspect(f, func(n ast.Node) bool {
			if ts, ok := n.(*ast.TypeSpec); ok && ts.Assign.IsValid() {
				aliases = append(aliases, alias{name: ts.Name.Name, file: name, typ: ts.Type})
			}
			return true
		})
	}
	for changed := true; changed; {
		changed = false
		for _, a := range aliases {
			sc := scopes[a.file]
			id, _ := a.typ.(*ast.Ident)
			isReq := selectsHTTP(a.typ, sc.local, "Request") || (id != nil && reqTypes[id.Name])
			isHdr := selectsHTTP(a.typ, sc.local, "Header") || (id != nil && hdrTypes[id.Name])
			if isReq && !reqTypes[a.name] {
				reqTypes[a.name] = true
				changed = true
			}
			if isHdr && !hdrTypes[a.name] {
				hdrTypes[a.name] = true
				changed = true
			}
		}
	}
	return scopes
}

// trackedNames returns, for requests and for headers, the names of every
// parameter of that type in the package, plus every local assigned from one
// (x := r). The scan tracks a value by name, so a read through a struct field is
// not seen (see the header comment).
func trackedNames(files map[string]*ast.File, scopes map[string]typeScope) (reqs, hdrs map[string]bool) {
	reqs, hdrs = map[string]bool{}, map[string]bool{}
	for name, f := range files {
		sc := scopes[name]
		ast.Inspect(f, func(n ast.Node) bool {
			ft, ok := n.(*ast.FuncType)
			if !ok || ft.Params == nil {
				return true
			}
			for _, fld := range ft.Params.List {
				for _, id := range fld.Names {
					if sc.isRequestPtr(fld.Type) {
						reqs[id.Name] = true
					}
					if sc.isHeaderType(fld.Type) {
						hdrs[id.Name] = true
					}
				}
			}
			return true
		})
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != len(as.Rhs) {
				return true
			}
			for i, rhs := range as.Rhs {
				id, ok := rhs.(*ast.Ident)
				if !ok || !reqs[id.Name] {
					continue
				}
				if l, ok := as.Lhs[i].(*ast.Ident); ok {
					reqs[l.Name] = true
				}
			}
			return true
		})
	}
	return reqs, hdrs
}

// stringDefs maps a name to every expression assigned to it anywhere in the
// package (const, var, :=, =). A nil entry marks a definition the scanner cannot
// follow: a function parameter, a range variable, or an assignment whose shape
// it does not model.
type stringDefs map[string][]ast.Expr

func indexStringDefs(files map[string]*ast.File) stringDefs {
	defs := stringDefs{}
	unknown := func(id *ast.Ident) {
		if id != nil && id.Name != "_" {
			defs[id.Name] = append(defs[id.Name], nil)
		}
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ValueSpec:
				for i, id := range x.Names {
					if len(x.Values) == len(x.Names) {
						defs[id.Name] = append(defs[id.Name], x.Values[i])
					} else {
						unknown(id)
					}
				}
			case *ast.AssignStmt:
				for i, l := range x.Lhs {
					id, ok := l.(*ast.Ident)
					if !ok {
						continue
					}
					if (x.Tok == token.DEFINE || x.Tok == token.ASSIGN) && len(x.Lhs) == len(x.Rhs) {
						defs[id.Name] = append(defs[id.Name], x.Rhs[i])
					} else {
						unknown(id)
					}
				}
			case *ast.RangeStmt:
				if id, ok := x.Key.(*ast.Ident); ok {
					unknown(id)
				}
				if id, ok := x.Value.(*ast.Ident); ok {
					unknown(id)
				}
			case *ast.FuncType:
				if x.Params != nil {
					for _, fld := range x.Params.List {
						for _, id := range fld.Names {
							unknown(id)
						}
					}
				}
			}
			return true
		})
	}
	return defs
}

// evalKey returns every string value a key expression can take, or false if the
// scanner cannot resolve it. Supported: string literals, + concatenation,
// names whose every definition resolves, and http.CanonicalHeaderKey,
// strings.TrimSpace, ToLower and ToUpper of a resolvable key. depth bounds the
// definitions followed.
func evalKey(e ast.Expr, defs stringDefs, depth int) ([]string, bool) {
	if depth > 8 {
		return nil, false
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return nil, false
		}
		v, err := strconv.Unquote(x.Value)
		if err != nil {
			return nil, false
		}
		return []string{v}, true
	case *ast.ParenExpr:
		return evalKey(x.X, defs, depth+1)
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return nil, false
		}
		ls, ok := evalKey(x.X, defs, depth+1)
		if !ok {
			return nil, false
		}
		rs, ok := evalKey(x.Y, defs, depth+1)
		if !ok {
			return nil, false
		}
		var out []string
		for _, l := range ls {
			for _, r := range rs {
				out = append(out, l+r)
			}
		}
		return out, true
	case *ast.Ident:
		ds := defs[x.Name]
		if len(ds) == 0 {
			return nil, false
		}
		var out []string
		for _, d := range ds {
			if d == nil {
				return nil, false
			}
			vs, ok := evalKey(d, defs, depth+1)
			if !ok {
				return nil, false
			}
			out = append(out, vs...)
		}
		return out, true
	case *ast.CallExpr:
		sel, ok := x.Fun.(*ast.SelectorExpr)
		if !ok || len(x.Args) != 1 {
			return nil, false
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok {
			return nil, false
		}
		var fn func(string) string
		switch pkg.Name + "." + sel.Sel.Name {
		case "http.CanonicalHeaderKey":
			fn = http.CanonicalHeaderKey
		case "strings.TrimSpace":
			fn = strings.TrimSpace
		case "strings.ToLower":
			fn = strings.ToLower
		case "strings.ToUpper":
			fn = strings.ToUpper
		default:
			return nil, false
		}
		vs, ok := evalKey(x.Args[0], defs, depth+1)
		if !ok {
			return nil, false
		}
		out := make([]string, 0, len(vs))
		for _, v := range vs {
			out = append(out, fn(v))
		}
		return out, true
	}
	return nil, false
}

// scanCtx is what the body scan needs from the whole package.
type scanCtx struct {
	fset     *token.FileSet
	defs     stringDefs
	reqNames map[string]bool // names tracked as an *http.Request
	hdrNames map[string]bool // names tracked as an http.Header
}

// headerOf reports whether e is a request header map: <request>.Header for a
// tracked request, or a name tracked as an http.Header. It returns the node the
// caller uses as a key for its bookkeeping.
func (c *scanCtx) headerOf(e ast.Expr) (ast.Node, bool) {
	switch x := e.(type) {
	case *ast.SelectorExpr:
		if x.Sel.Name != "Header" {
			return nil, false
		}
		id, ok := x.X.(*ast.Ident)
		if !ok || !c.reqNames[id.Name] {
			return nil, false
		}
		return x, true
	case *ast.Ident:
		if c.hdrNames[x.Name] {
			return x, true
		}
	}
	return nil, false
}

// scanBody reports the credential reads in one function body. label names the
// function, root the route or entry point that reached it. Findings go into out.
func (c *scanCtx) scanBody(body ast.Node, label, root string, out map[string]bool) {
	found := func(pos token.Pos, what string) {
		out[posString(c.fset, pos)+" "+label+" (reached from "+root+") "+what] = true
	}
	type keyUse struct {
		key ast.Expr
		pos token.Pos
		how string
	}
	var keys []keyUse
	// accounted holds the header uses the walk already handled: a read or write
	// receiver, a left-hand side, or a declaration of the name.
	accounted := map[ast.Node]bool{}
	writeIdx := map[*ast.IndexExpr]bool{} // h[k] on the left of an assignment

	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if v, err := strconv.Unquote(x.Value); err == nil && credentialHeaderNames[strings.ToLower(strings.TrimSpace(v))] {
					found(x.Pos(), "contains the credential name "+strconv.Quote(v))
				}
			}
		case *ast.Field:
			// a parameter or result name declares a value; it is not a use of it
			for _, id := range x.Names {
				accounted[id] = true
			}
		case *ast.ValueSpec:
			for _, id := range x.Names {
				accounted[id] = true
			}
		case *ast.CallExpr:
			if fn, ok := x.Fun.(*ast.SelectorExpr); ok {
				if hs, ok := c.headerOf(fn.X); ok {
					accounted[hs] = true
					switch {
					case headerReadMethods[fn.Sel.Name]:
						if len(x.Args) >= 1 {
							keys = append(keys, keyUse{x.Args[0], x.Pos(), exprText(fn.X) + "." + fn.Sel.Name})
						}
					case headerWriteMethods[fn.Sel.Name]:
						// a write does not read a credential
					default:
						found(x.Pos(), "calls "+exprText(fn.X)+"."+fn.Sel.Name+"(), which exposes the whole header map")
					}
				}
				if rs, ok := fn.X.(*ast.Ident); ok && c.reqNames[rs.Name] && requestCredentialMethods[fn.Sel.Name] {
					found(x.Pos(), "calls "+rs.Name+"."+fn.Sel.Name+"(), which reads a credential")
				}
			}
			callee := ""
			switch f := x.Fun.(type) {
			case *ast.Ident:
				callee = f.Name
			case *ast.SelectorExpr:
				callee = f.Sel.Name
			}
			if requestDumpFuncs[callee] {
				found(x.Pos(), "calls "+exprText(x.Fun)+", which serializes the request including Authorization")
			}
		case *ast.AssignStmt:
			for _, l := range x.Lhs {
				if hs, ok := c.headerOf(l); ok {
					accounted[hs] = true // a write to the header value, not a read
				}
				if ix, ok := l.(*ast.IndexExpr); ok {
					writeIdx[ix] = true
					if hs, ok := c.headerOf(ix.X); ok {
						accounted[hs] = true
					}
				}
			}
		case *ast.IndexExpr:
			if hs, ok := c.headerOf(x.X); ok {
				accounted[hs] = true
				if !writeIdx[x] {
					keys = append(keys, keyUse{x.Index, x.Pos(), exprText(x.X) + "[...]"})
				}
			}
		}
		return true
	})

	// Every request header read must have a key the scanner can resolve to a
	// name that is not a credential.
	for _, k := range keys {
		vals, ok := evalKey(k.key, c.defs, 0)
		if !ok {
			found(k.pos, "reads a request header ("+k.how+") with a key the scanner cannot resolve: "+exprText(k.key))
			continue
		}
		for _, v := range vals {
			if credentialHeaderNames[strings.ToLower(strings.TrimSpace(v))] {
				found(k.pos, "reads credential header "+strconv.Quote(v)+" via "+k.how)
			}
		}
	}

	// Any other use of the request header map (range, assignment, passing it to
	// a helper) can read a credential that the key checks above never see.
	ast.Inspect(body, func(n ast.Node) bool {
		e, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		if hs, ok := c.headerOf(e); ok && !accounted[hs] {
			found(n.Pos(), "uses the whole header map ("+exprText(e)+"), so a credential could be read through it")
		}
		return true
	})
}

// extractRoutes reads the registrations in Prepare. It returns the distinct
// bcs.<name> handlers, and a finding for each registration the scanner cannot
// follow (closure, alias, method value, or other expression), plus the count
// check: the HandleFunc/Handle calls in Prepare must equal the bcs.<name> roots
// plus the allowed foreign handlers.
func extractRoutes(fset *token.FileSet, prepare *ast.FuncDecl) (names []string, problems []string) {
	seen := map[string]bool{}
	calls, rooted, foreign := 0, 0, 0
	ast.Inspect(prepare.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") {
			return true
		}
		calls++
		if len(call.Args) < 2 {
			problems = append(problems, posString(fset, call.Pos())+" Prepare: route registration with fewer than two arguments")
			return true
		}
		h := call.Args[1]
		if s, ok := h.(*ast.SelectorExpr); ok {
			if x, ok := s.X.(*ast.Ident); ok && x.Name == "bcs" {
				rooted++
				if !seen[s.Sel.Name] {
					seen[s.Sel.Name] = true
					names = append(names, s.Sel.Name)
				}
				return true
			}
		}
		if c, ok := h.(*ast.CallExpr); ok && allowedForeignRoutes[exprText(c)] {
			foreign++
			return true
		}
		problems = append(problems, posString(fset, call.Pos())+" Prepare: route handler "+exprText(h)+" is not a bcs.<name> method, so the scanner cannot follow it")
		return true
	})
	sort.Strings(names)
	if calls != rooted+foreign {
		problems = append(problems, fmt.Sprintf("Prepare: %d HandleFunc/Handle calls but the scanner extracted %d bcs.<name> roots and %d allowed foreign handlers", calls, rooted, foreign))
	}
	return names, problems
}

// credentialReadFindings parses the given package sources and scans every
// function that can serve a request: the bcs.<name> handlers Prepare registers,
// corsMiddleware (it wraps every route), every function with a *http.Request
// parameter, and every closure with one. It follows calls by name from there.
// It returns one finding per credential read or unresolvable header read, and
// one per route the count check cannot account for. roots are the bcs.<name>
// handlers Prepare registers.
func credentialReadFindings(t *testing.T, srcs map[string][]byte) (findings []string, roots []string) {
	t.Helper()
	fset := token.NewFileSet()
	names := make([]string, 0, len(srcs))
	for name := range srcs {
		names = append(names, name)
	}
	sort.Strings(names)

	files := map[string]*ast.File{}
	decls := map[string][]*ast.FuncDecl{}
	var prepare *ast.FuncDecl
	for _, name := range names {
		f, err := parser.ParseFile(fset, name, srcs[name], 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files[name] = f
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			decls[fn.Name.Name] = append(decls[fn.Name.Name], fn)
			if fn.Name.Name == "Prepare" && fn.Recv != nil {
				prepare = fn
			}
		}
	}
	if prepare == nil {
		t.Fatal("BlockchainServer.Prepare not found in package sources")
	}

	routeNames, problems := extractRoutes(fset, prepare)
	findings = append(findings, problems...)
	scopes := packageTypeScopes(files)
	reqNames, hdrNames := trackedNames(files, scopes)
	ctx := &scanCtx{fset: fset, defs: indexStringDefs(files), reqNames: reqNames, hdrNames: hdrNames}

	type unit struct {
		label, root string
		body        ast.Node
	}
	var queue []unit
	done := map[*ast.FuncDecl]bool{}
	enqueueDecl := func(fn *ast.FuncDecl, root string) {
		if done[fn] {
			return
		}
		done[fn] = true
		queue = append(queue, unit{label: fn.Name.Name, root: root, body: fn.Body})
	}
	for _, name := range routeNames {
		for _, fn := range decls[name] {
			enqueueDecl(fn, name)
		}
	}
	for _, fn := range decls["corsMiddleware"] {
		enqueueDecl(fn, "corsMiddleware")
	}
	for _, name := range names {
		sc := scopes[name]
		for _, d := range files[name].Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil && sc.takesRequest(fn.Type) {
				enqueueDecl(fn, fn.Name.Name)
			}
		}
		ast.Inspect(files[name], func(n ast.Node) bool {
			if lit, ok := n.(*ast.FuncLit); ok && sc.takesRequest(lit.Type) {
				label := "func literal at " + posString(fset, lit.Pos())
				queue = append(queue, unit{label: label, root: label, body: lit.Body})
			}
			return true
		})
	}

	out := map[string]bool{}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		ctx.scanBody(u.body, u.label, u.root, out)
		ast.Inspect(u.body, func(n ast.Node) bool {
			var name string
			switch x := n.(type) {
			case *ast.Ident:
				name = x.Name
			case *ast.SelectorExpr:
				name = x.Sel.Name
			}
			for _, fn := range decls[name] {
				enqueueDecl(fn, u.root)
			}
			return true
		})
	}
	for f := range out {
		findings = append(findings, f)
	}
	sort.Strings(findings)
	return findings, routeNames
}

func TestChainSocketHandlersNeverReadCredentialHeaders(t *testing.T) {
	srcs := parsePackageSources(t)
	findings, roots := credentialReadFindings(t, srcs)

	// Guard the scanner itself: if the Prepare extraction broke, the scan would
	// pass vacuously. The mux registers well over 50 handlers.
	if len(roots) < 50 {
		t.Fatalf("route extraction found only %d handlers from Prepare; the scan would be vacuous", len(roots))
	}
	for _, want := range []string{"handleEventBundleMint", "handleBadgeCredentialRevoke", "EnablePoAuD"} {
		found := false
		for _, r := range roots {
			if r == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected chain.sock handler %q in the Prepare route table", want)
		}
	}
	if len(findings) > 0 {
		t.Fatalf("chain.sock handlers read credential headers (the gateway strips them, so these reads are dead or a bypass):\n%s",
			strings.Join(findings, "\n"))
	}
}

// probeMutantSrc is a handler a regression might add: it reads Authorization
// directly, and it is registered on the mux.
const probeMutantSrc = `package blockchain

import "net/http"

func (bcs *BlockchainServer) handleCredProbe(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		w.WriteHeader(http.StatusTeapot)
	}
}
`

// helperMutantSrc is a regression one level down: the registered handler only
// calls a helper, and the helper reads Cookie.
const helperMutantSrc = `package blockchain

import "net/http"

func (bcs *BlockchainServer) handleCredProbe(w http.ResponseWriter, r *http.Request) {
	_ = readSessionCookieForProbe(r)
}

func readSessionCookieForProbe(r *http.Request) []string {
	return r.Header["Cookie"]
}
`

func TestChainSocketCredentialGuardMutantsAreCaught(t *testing.T) {
	const anchor = `mux.HandleFunc("/ping", bcs.handlePing)`
	const routeLine = "\n\tmux.HandleFunc(\"/probe-mutant\", bcs.handleCredProbe)"

	cases := []struct {
		name    string
		helper  string
		wantSub string
	}{
		{name: "direct-authorization-read", helper: probeMutantSrc, wantSub: "handleCredProbe"},
		{name: "cookie-read-in-helper", helper: helperMutantSrc, wantSub: "readSessionCookieForProbe"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srcs := parsePackageSources(t)
			bsSrc, ok := srcs["blockchain_server.go"]
			if !ok {
				t.Fatal("blockchain_server.go not found in package sources")
			}
			// The mutant lives in memory only. The anchor must occur exactly once
			// or the mutation would be silently wrong.
			if n := strings.Count(string(bsSrc), anchor); n != 1 {
				t.Fatalf("anchor %q occurs %d times, want 1", anchor, n)
			}
			mutated := strings.Replace(string(bsSrc), anchor, anchor+routeLine, 1)
			srcs["blockchain_server.go"] = []byte(mutated)
			srcs["zz_mutant_probe.go"] = []byte(tc.helper)

			findings, roots := credentialReadFindings(t, srcs)
			registered := false
			for _, r := range roots {
				if r == "handleCredProbe" {
					registered = true
				}
			}
			if !registered {
				t.Fatal("mutant route was not picked up from Prepare; the mutant is not exercised")
			}
			joined := strings.Join(findings, "\n")
			if !strings.Contains(joined, tc.wantSub) {
				t.Fatalf("guard missed the mutant (want a finding mentioning %q), findings:\n%s", tc.wantSub, joined)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 1b. The scanner reports each blind-spot shape. Each fixture is injected into
// the package sources in memory and the scan must report it. The control
// fixture reads only non-credential headers and must stay clean.
// ---------------------------------------------------------------------------

const (
	pingAnchor = `mux.HandleFunc("/ping", bcs.handlePing)`
	corsAnchor = `w.Header().Set("Access-Control-Allow-Origin", "*")`
)

// addFixtureFile adds an in-memory package file with the given body.
func addFixtureFile(srcs map[string][]byte, name, body string) {
	srcs[name] = []byte("package blockchain\n\nimport \"net/http\"\n\n" + body)
}

// insertAfterOnce inserts text after the one occurrence of anchor in file.
func insertAfterOnce(t *testing.T, srcs map[string][]byte, file, anchor, insert string) {
	t.Helper()
	src := string(srcs[file])
	if n := strings.Count(src, anchor); n != 1 {
		t.Fatalf("anchor %q occurs %d times in %s, want 1", anchor, n, file)
	}
	srcs[file] = []byte(strings.Replace(src, anchor, anchor+insert, 1))
}

type scanFixture struct {
	name    string
	wantSub string
	apply   func(t *testing.T, srcs map[string][]byte)
}

// fixtureClosureRoute is a closure registration whose body calls a request
// handler that reads Authorization.
func fixtureClosureRoute(t *testing.T, srcs map[string][]byte) {
	addFixtureFile(srcs, "zz_fx_closure.go", `func (bcs *BlockchainServer) handleFxClosure(w http.ResponseWriter, r *http.Request) {
	_ = r.Header.Get("Authorization")
}
`)
	insertAfterOnce(t, srcs, "blockchain_server.go", pingAnchor,
		"\n\tmux.HandleFunc(\"/fx-closure\", func(w http.ResponseWriter, r *http.Request) {\n\t\tbcs.handleFxClosure(w, r)\n\t})")
}

func scanFixtures() []scanFixture {
	return []scanFixture{
		{
			name:    "A1-package-const-key",
			wantSub: "handleFxConstKey",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_const.go", `const fxCredKey = "Authorization"

func (bcs *BlockchainServer) handleFxConstKey(w http.ResponseWriter, r *http.Request) {
	_ = r.Header.Get(fxCredKey)
}
`)
			},
		},
		{
			name:    "A2-concatenated-key-inline",
			wantSub: "handleFxConcat",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_concat.go", `func (bcs *BlockchainServer) handleFxConcat(w http.ResponseWriter, r *http.Request) {
	_ = r.Header.Get("Author" + "ization")
}
`)
			},
		},
		{
			name:    "A2b-concatenated-key-via-local",
			wantSub: "handleFxConcatVar",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_concatvar.go", `func (bcs *BlockchainServer) handleFxConcatVar(w http.ResponseWriter, r *http.Request) {
	k := "Author" + "ization"
	_ = r.Header.Get(k)
}
`)
			},
		},
		{
			name:    "A3-canonical-key-of-concatenation",
			wantSub: "handleFxCanon",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_canon.go", `func (bcs *BlockchainServer) handleFxCanon(w http.ResponseWriter, r *http.Request) {
	k := "authoriz" + "ation"
	_ = r.Header[http.CanonicalHeaderKey(k)]
}
`)
			},
		},
		{
			name:    "A4-cookie-method",
			wantSub: "handleFxCookie",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_cookie.go", `func (bcs *BlockchainServer) handleFxCookie(w http.ResponseWriter, r *http.Request) {
	c, _ := r.Cookie("session")
	_ = c
}
`)
			},
		},
		{
			name:    "A5-basic-auth-method",
			wantSub: "handleFxBasic",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_basic.go", `func (bcs *BlockchainServer) handleFxBasic(w http.ResponseWriter, r *http.Request) {
	user, pass, _ := r.BasicAuth()
	_, _ = user, pass
}
`)
			},
		},
		{
			name:    "A6-closure-route",
			wantSub: "handleFxClosure",
			apply:   fixtureClosureRoute,
		},
		{
			name:    "A6b-closure-route-count-check",
			wantSub: "HandleFunc/Handle calls",
			apply:   fixtureClosureRoute,
		},
		{
			name:    "A7-alias-route",
			wantSub: "handleFxAlias",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_alias.go", `func (bcs *BlockchainServer) handleFxAlias(w http.ResponseWriter, r *http.Request) {
	_ = r.Header.Get("Authorization")
}
`)
				insertAfterOnce(t, srcs, "blockchain_server.go", pingAnchor,
					"\n\tsrv := bcs\n\tmux.HandleFunc(\"/fx-alias\", srv.handleFxAlias)")
			},
		},
		{
			name:    "A10-method-value-variable",
			wantSub: "handleFxValue",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_value.go", `func (bcs *BlockchainServer) handleFxValue(w http.ResponseWriter, r *http.Request) {
	_ = r.Header.Get("Authorization")
}
`)
				insertAfterOnce(t, srcs, "blockchain_server.go", pingAnchor,
					"\n\th := bcs.handleFxValue\n\tmux.HandleFunc(\"/fx-value\", h)")
			},
		},
		{
			name:    "A13-closure-in-prepare",
			wantSub: "func literal at",
			apply: func(t *testing.T, srcs map[string][]byte) {
				insertAfterOnce(t, srcs, "blockchain_server.go", pingAnchor,
					"\n\tmux.HandleFunc(\"/fx-inline\", func(w http.ResponseWriter, r *http.Request) {\n\t\t_ = r.Header.Get(\"Authorization\")\n\t})")
			},
		},
		{
			name:    "A14-cors-middleware-read",
			wantSub: "corsMiddleware",
			apply: func(t *testing.T, srcs map[string][]byte) {
				insertAfterOnce(t, srcs, "blockchain_server.go", corsAnchor,
					"\n\t\tif r.Header.Get(\"Authorization\") != \"\" {\n\t\t\t_ = r\n\t\t}")
			},
		},
		{
			name:    "header-map-passed-to-helper",
			wantSub: "handleFxPass",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_pass.go", `func fxReadAuth(h http.Header) string {
	return h.Get("Authorization")
}

func (bcs *BlockchainServer) handleFxPass(w http.ResponseWriter, r *http.Request) {
	_ = fxReadAuth(r.Header)
}
`)
			},
		},
		{
			name:    "range-over-header-map",
			wantSub: "handleFxRange",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_range.go", `func (bcs *BlockchainServer) handleFxRange(w http.ResponseWriter, r *http.Request) {
	for k := range r.Header {
		_ = k
	}
}
`)
			},
		},
		{
			name:    "dump-request",
			wantSub: "handleFxDump",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_dump.go", `func (bcs *BlockchainServer) handleFxDump(w http.ResponseWriter, r *http.Request) {
	_, _ = httputil.DumpRequest(r, true)
}
`)
			},
		},
		{
			name:    "key-from-parameter",
			wantSub: "fxHdr",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_param.go", `func fxHdr(r *http.Request, name string) string {
	return r.Header.Get(name)
}
`)
			},
		},
		{
			name:    "key-from-call",
			wantSub: "handleFxCall",
			apply: func(t *testing.T, srcs map[string][]byte) {
				addFixtureFile(srcs, "zz_fx_call.go", `func fxName() string { return "Authorization" }

func (bcs *BlockchainServer) handleFxCall(w http.ResponseWriter, r *http.Request) {
	_ = r.Header.Get(fxName())
}
`)
			},
		},
	}
}

func TestChainSocketScannerCatchesBlindSpots(t *testing.T) {
	for _, fx := range append(scanFixtures(), aliasScanFixtures()...) {
		t.Run(fx.name, func(t *testing.T) {
			srcs := parsePackageSources(t)
			fx.apply(t, srcs)
			findings, _ := credentialReadFindings(t, srcs)
			joined := strings.Join(findings, "\n")
			if !strings.Contains(joined, fx.wantSub) {
				t.Fatalf("scanner missed the %s shape: want a finding mentioning %q; findings:\n%s", fx.name, fx.wantSub, joined)
			}
		})
	}

	// Control: reads of non-credential headers, by literal and by a package
	// constant, are not findings.
	t.Run("control-non-credential-reads-are-clean", func(t *testing.T) {
		srcs := parsePackageSources(t)
		addFixtureFile(srcs, "zz_fx_control.go", `func (bcs *BlockchainServer) handleFxControl(w http.ResponseWriter, r *http.Request) {
	_ = r.Header.Get("Content-Type")
	_ = r.Header.Get(internalTokenHeader)
	_ = r.Header["Accept"]
}
`)
		findings, _ := credentialReadFindings(t, srcs)
		for _, f := range findings {
			if strings.Contains(f, "handleFxControl") {
				t.Fatalf("control fixture flagged: %s", f)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// 2. Admin-gated routes: spelling variants never reach a handler.
// ---------------------------------------------------------------------------

// gatewayAdminGated is a copy of the gateway's admin-gate tables. Drift
// comment: KNIRVGATEWAY/internal/server/server.go, chainPoAuDGatedPaths (about
// line 2429), chainAdminWriteExact (about line 2474) and chainAdminWritePrefixes
// (about line 2485). The gateway cannot be imported from this module, so when
// those tables change, change these lists too. Entries are chain-relative,
// after the gateway strips /api/chain.
var gatewayAdminGatedExact = []string{
	"/poaud/enable",
	"/poaud/disable",
	"/poaud/network-authors/add",
	"/poaud/network-authors/remove",
	"/validation-proofs/mint",
	"/ulora-bundles/mint",
	"/badge-credentials/mint",
	"/badge-credentials/revoke",
	"/p2p/connect",
	"/nft/upload",
	"/nft/attach-capability",
	"/agent/capability/invoke",
}

var gatewayAdminGatedPrefixes = []string{"/mcp/capability", "/agent/resource-capability"}

// chainServedAdminRoutes are the concrete chain.sock routes that fall under the
// gated entries above. Gateway table entries such as /validation-proofs/mint
// are not served at that path, because the chain serves /api/v1/...; so the
// /api/v1 paths are listed too, and they are the ones that matter for the
// bypass question.
var chainServedAdminRoutes = []string{
	"/poaud/enable",
	"/poaud/disable",
	"/poaud/network-authors/add",
	"/poaud/network-authors/remove",
	"/p2p/connect",
	"/nft/upload",
	"/nft/attach-capability",
	"/agent/capability/invoke",
	"/mcp/capability/prepare_registration",
	"/mcp/capability/register",
	"/mcp/capability/register/initiate",
	"/mcp/capability/register/finalize",
	"/mcp/capability/invoke",
	"/mcp/capability/update",
	"/agent/resource-capability/add",
	"/agent/resource-capability/link",
	"/agent/resource-capability/group",
	"/agent/resource-capability/invoke",
	"/api/v1/validation-proofs/mint",
	"/api/v1/ulora-bundles/mint",
	"/api/v1/event-bundles/mint",
	"/api/v1/badge-credentials/mint",
	"/api/v1/badge-credentials/revoke",
}

// gatedRouteSet is the set of every admin-gated path, both the gateway entries
// and the chain-served paths they cover (for the variant test).
func gatedRouteSet() []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range gatewayAdminGatedExact {
		add(p)
	}
	for _, p := range chainServedAdminRoutes {
		add(p)
	}
	for _, base := range gatewayAdminGatedPrefixes {
		add(base) // the bare prefix is gated too
	}
	return out
}

// spellingVariants returns the variant spellings of p that a gateway or chain
// normaliser could plausibly accept. Each one must not reach the handler.
func spellingVariants(p string) map[string]string {
	return map[string]string{
		"semicolon-suffix": p + ";x",
		"pct2F-suffix":     p + "%2F",
		"trailing-slash":   p + "/",
		"double-slash":     "/" + p, // //poaud/enable
		"upper-case":       strings.ToUpper(p),
		"mixed-case":       p[:1] + strings.ToUpper(p[1:2]) + p[2:], // first letter after the slash
		"encoded-dotdot":   "/%2e%2e" + p,
		"literal-dotdot":   "/x/.." + p,
		"dot-segment-tail": p + "/.",
		"semicolon-middle": strings.Replace(p, "/", "/;x/", 1),
	}
}

func TestChainSocketAdminRoutesSpellingVariants(t *testing.T) {
	mux := chainSocketMux(t)

	// The bare 404 body gorilla/mux writes. A handler never produces it on
	// these routes, so it is the proof that the handler was not reached.
	const notFoundBody = "404 page not found\n"

	serve := func(method, target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
		return rec
	}

	// gorilla's own 405 on this mux: POST to a GET-only route.
	gorilla405 := serve(http.MethodPost, "/api/v1/event-bundles/sample-id")
	if gorilla405.Code != http.StatusMethodNotAllowed || gorilla405.Body.Len() != 0 {
		t.Fatalf("sample request did not produce gorilla's 405: status %d body %q", gorilla405.Code, gorilla405.Body.String())
	}

	// Control: each chain-served canonical route is mounted (it does not return
	// the mux 404), so the variant result below means something.
	for _, p := range chainServedAdminRoutes {
		rec := serve(http.MethodPost, p)
		if rec.Code == http.StatusNotFound && rec.Body.String() == notFoundBody {
			t.Errorf("control: canonical %s is not mounted on the chain.sock mux", p)
		}
	}

	// Gateway table entries that the chain does not serve at that exact path must
	// be the mux 404. If one is served, it has to be listed in
	// chainServedAdminRoutes so the control above covers it.
	for _, p := range gatewayAdminGatedExact {
		if containsString(chainServedAdminRoutes, p) {
			continue
		}
		rec := serve(http.MethodPost, p)
		if rec.Code != http.StatusNotFound || rec.Body.String() != notFoundBody {
			t.Errorf("gateway entry %s is served by the chain at that exact path but is not listed in chainServedAdminRoutes (status %d)", p, rec.Code)
		}
	}

	for _, p := range gatedRouteSet() {
		for name, variant := range spellingVariants(p) {
			if variant == p {
				t.Errorf("route %s: variant %s equals the canonical path; the generator is a no-op here", p, name)
				continue
			}
			rec := serve(http.MethodPost, variant)
			if rec.Code == http.StatusNotFound && rec.Body.String() == notFoundBody {
				continue
			}
			// A redirect from gorilla's path cleaning is also "not reached": the
			// handler does not run on the variant itself.
			if rec.Code == http.StatusMovedPermanently || rec.Code == http.StatusPermanentRedirect ||
				rec.Code == http.StatusTemporaryRedirect {
				continue
			}
			// gorilla's own method-mismatch 405 (see gorilla405): the variant
			// matched a route for another method, e.g. "/api/v1/event-bundles/mint;x"
			// matches the GET-only "/api/v1/event-bundles/{event_id}". Any other 405,
			// including one a handler writes with its own headers, is a failure.
			if rec.Code == http.StatusMethodNotAllowed && sameResponse(rec, gorilla405) {
				continue
			}
			t.Errorf("route %s variant %s (%q): status %d body %q; the variant reached a handler",
				p, name, variant, rec.Code, rec.Body.String())
		}
	}
}

// sameResponse reports whether two recorded responses have the same status,
// body and headers.
func sameResponse(a, b *httptest.ResponseRecorder) bool {
	return a.Code == b.Code && a.Body.String() == b.Body.String() && reflect.DeepEqual(a.Header(), b.Header())
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// 3. Mint and revoke routes fail closed.
// ---------------------------------------------------------------------------

const internalTokenForTest = "chain-guard-test-token-0123456789abcdef0123456789abcdef"

// internalTokenRoutes are the routes that require X-KNIRV-Internal-Token. Each
// one checks the token before it touches the database, so the negative cases
// never reach the store, which is nil in this test.
var internalTokenRoutes = []string{
	"/api/v1/badge-credentials/mint",
	"/api/v1/badge-credentials/revoke",
	"/api/v1/validation-proofs/mint",
	"/api/v1/ulora-bundles/mint",
	"/api/v1/event-bundles/mint",
	"/poaud/enable",
	"/poaud/disable",
	"/poaud/network-authors/add",
	"/poaud/network-authors/remove",
}

func TestChainSocketMintRevokeFailClosed(t *testing.T) {
	mux := chainSocketMux(t)

	post := func(target string, token *string) int {
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader("{}"))
		if token != nil {
			req.Header.Set("X-KNIRV-Internal-Token", *token)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	// Token variants against the real token: no header, the empty value, a
	// wrong value of the same length, a wrong value that is shorter, and one
	// that is longer.
	same := internalTokenForTest[:len(internalTokenForTest)-1] + "X"
	shorter := internalTokenForTest[:len(internalTokenForTest)-8]
	longer := internalTokenForTest + "extra"
	empty := ""
	wrongVariants := []struct {
		name  string
		token *string
	}{
		{"no-header", nil},
		{"empty-header", &empty},
		{"same-length-wrong", &same},
		{"shorter-wrong", &shorter},
		{"longer-wrong", &longer},
	}

	for _, route := range internalTokenRoutes {
		t.Run(route, func(t *testing.T) {
			t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "")
			if code := post(route, nil); code != http.StatusServiceUnavailable {
				t.Fatalf("token unset: status %d, want 503 (fail closed)", code)
			}

			t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", internalTokenForTest)
			for _, v := range wrongVariants {
				if code := post(route, v.token); code != http.StatusUnauthorized {
					t.Errorf("token set, %s: status %d, want 401", v.name, code)
				}
			}
		})
	}
}
