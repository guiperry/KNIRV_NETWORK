package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gorilla/mux"
)

// The gateway forwards /api/knirvmodels/* to the KNIRVMODELS socket. HANDS routes
// must never be reachable through it: the test router below mirrors that wiring
// with a sentinel for the socket proxy, so any request that reaches it is a leak.
func TestKnirvModelsHandsRoutesNeverProxied(t *testing.T) {
	reached := 0
	r := mux.NewRouter()
	registerKnirvModelsHandsNotFound(r)
	r.PathPrefix("/api/knirvmodels/").HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached++
		w.WriteHeader(http.StatusOK)
	})

	for _, path := range []string{
		"/api/knirvmodels/models/hands",
		"/api/knirvmodels/models/hands/generate",
		"/api/knirvmodels/models/hands/train",
		"/api/knirvmodels/models/hands/status",
		"/api/knirvmodels/models/hands/health",
		"/api/knirvmodels/models/hands/models",
		"/api/knirvmodels/models/hands/weights",
		"/api/knirvmodels/models/hands/plan",
		"/api/knirvmodels/models/hands/act",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s = %d, want 404 (HANDS is not public)", method, path, rec.Code)
			}
		}
	}
	if reached != 0 {
		t.Fatalf("HANDS request reached the models socket proxy %d times", reached)
	}

	// Other models routes still go through the socket proxy.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/knirvmodels/models/heart/health", nil))
	if rec.Code != http.StatusOK || reached != 1 {
		t.Fatalf("non-HANDS models route not proxied: code=%d reached=%d", rec.Code, reached)
	}
}

// The guard must be registered before the models socket proxy, or gorilla/mux
// matches the proxy first and the 404 never runs.
func TestSetupRoutesGuardsKnirvModelsHandsBeforeProxy(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "server.go", nil, 0)
	if err != nil {
		t.Fatalf("parse server.go: %v", err)
	}
	guardPos, proxyPos := token.NoPos, token.NoPos
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "registerKnirvModelsHandsNotFound" && guardPos == token.NoPos {
				guardPos = x.Pos()
			}
		case *ast.BasicLit:
			if x.Kind == token.STRING && proxyPos == token.NoPos {
				if s, err := strconv.Unquote(x.Value); err == nil && s == "/api/knirvmodels/" {
					proxyPos = x.Pos()
				}
			}
		}
		return true
	})
	if guardPos == token.NoPos {
		t.Fatal("server.go never calls registerKnirvModelsHandsNotFound")
	}
	if proxyPos == token.NoPos {
		t.Fatal(`server.go no longer registers the "/api/knirvmodels/" proxy`)
	}
	if guardPos > proxyPos {
		t.Fatal("registerKnirvModelsHandsNotFound must be registered before the /api/knirvmodels/ proxy")
	}
}

// No gateway source file other than the guard may name a HANDS route.
func TestGatewayHasNoHandsRoute(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if name != "knirv_proxy.go" && strings.Contains(string(data), "models/hands") {
			t.Fatalf("%s names a /models/hands route; HANDS must not be public", name)
		}
	}
}
