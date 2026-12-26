package registry

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	"mcp_engine/internal/paths"
)

// C5.3: GET /registry/status reports counts, last refresh and index state.
func TestRegistryStatusContract(t *testing.T) {
	paths.SetDataDirOverride(t.TempDir())
	s := NewMCPRegistryService()
	router := mux.NewRouter()
	s.RegisterHandlers(router)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/registry/status", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	for _, k := range []string{"server_count", "last_refresh", "index"} {
		if _, ok := body[k]; !ok {
			t.Errorf("missing key %q in %s", k, rec.Body.String())
		}
	}
	idx, _ := body["index"].(map[string]interface{})
	if idx["state"] != "absent" && idx["state"] != "building" && idx["state"] != "ready" {
		t.Errorf("unexpected index state %v", idx["state"])
	}
}

// C5.3 path alias: /servers/search/semantic must route to the semantic handler.
// Without q the handler answers 400, so a 404 would mean the alias is missing.
func TestSemanticSearchAliasRoutes(t *testing.T) {
	paths.SetDataDirOverride(t.TempDir())
	s := NewMCPRegistryService()
	router := mux.NewRouter()
	s.RegisterHandlers(router)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/servers/search/semantic", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("alias status = %d, want 400 (route matched, q required)", rec.Code)
	}
}
