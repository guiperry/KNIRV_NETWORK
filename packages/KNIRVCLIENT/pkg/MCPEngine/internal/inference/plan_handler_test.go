package inference

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
)

func TestPlanHandlerStatusMapping(t *testing.T) {
	cases := []struct {
		name   string
		lookup RepoLookup
		want   int
	}{
		{"unknown server", func(string) (string, bool) { return "", false }, http.StatusNotFound},
		{"no repository", func(string) (string, bool) { return "", true }, http.StatusUnprocessableEntity},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Nil fetcher, agent and cache: these paths must not reach them.
			h := NewAnalyzeHandler(nil, nil, nil)
			router := mux.NewRouter()
			h.RegisterPlanHandler(router, tc.lookup)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp/servers/abc/plan", nil)
			router.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}
