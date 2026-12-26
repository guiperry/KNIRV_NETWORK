package registry

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	"mcp_engine/internal/paths"
)

// C5.3: GET /servers takes q, offset and limit, and answers items and total.
func TestServersListPagingAndQ(t *testing.T) {
	paths.SetDataDirOverride(t.TempDir())
	s := NewMCPRegistryService()
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("srv-%02d", i)
		name := "plain"
		if i%2 == 1 {
			name = "widget"
		}
		s.servers[id] = &MCPServer{ID: id, Name: name}
	}
	router := mux.NewRouter()
	s.RegisterHandlers(router)

	get := func(url string) (int, map[string]interface{}) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
		var body map[string]interface{}
		json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body
	}

	code, body := get("/api/v1/mcp/servers?offset=1&limit=2")
	if code != http.StatusOK {
		t.Fatalf("paged status = %d", code)
	}
	items, _ := body["items"].([]interface{})
	if len(items) != 2 || body["total"] != float64(5) {
		t.Fatalf("paged body = %v", body)
	}
	first := items[0].(map[string]interface{})["id"]
	if first != "srv-02" {
		t.Fatalf("offset 1 first id = %v, want srv-02 (stable ID order)", first)
	}

	code, body = get("/api/v1/mcp/servers?q=widget")
	if code != http.StatusOK || body["total"] != float64(3) {
		t.Fatalf("q=widget: status %d total %v", code, body["total"])
	}

	code, _ = get("/api/v1/mcp/servers?limit=0")
	if code != http.StatusBadRequest {
		t.Fatalf("limit=0 status = %d, want 400", code)
	}
	code, _ = get("/api/v1/mcp/servers?offset=-1")
	if code != http.StatusBadRequest {
		t.Fatalf("offset=-1 status = %d, want 400", code)
	}
}
