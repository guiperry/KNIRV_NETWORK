package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
)

// TestTextEmbedderRouteRemoved guards the retirement of the /text-embedder/
// proxy: the in-process library replaces the sidecar, so the gateway must not
// expose a route to it.
func TestTextEmbedderRouteRemoved(t *testing.T) {
	s := testServer(&config.Config{Port: 8888})
	for _, path := range []string{"/text-embedder/x", "/text-embedder/embed"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		rec := httptest.NewRecorder()
		s.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, rec.Code)
		}
	}
}
