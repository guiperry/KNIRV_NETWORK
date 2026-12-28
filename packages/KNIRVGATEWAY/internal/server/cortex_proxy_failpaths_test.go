package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
)

// Failure path: the configured Cortex socket does not exist. The gateway must
// answer 502 and must never fall back to the proof socket.
func TestCortexFeedMissingSocketIs502NoFallback(t *testing.T) {
	proof := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("proof socket reached for %q", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	gateway := testServer(&config.Config{
		Port:                 8888,
		CortexSocketPath:     "/nonexistent-cortex-socket/cortex.sock",
		KnirvProofSocketPath: proof,
	})
	for _, path := range []string{cortexFeedPath, cortexExportPath} {
		response := httptest.NewRecorder()
		gateway.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusBadGateway {
			t.Errorf("%s status = %d; want 502", path, response.Code)
		}
	}
}

// Failure path: the Cortex service refuses the request (for example an invalid
// owner token). Its status and body must reach the client unchanged.
func TestCortexFeedUpstreamErrorPassesThrough(t *testing.T) {
	const body = `{"error":"forbidden"}`
	sock := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(body))
	}))
	gateway := testServer(&config.Config{Port: 8888, CortexSocketPath: sock})
	response := httptest.NewRecorder()
	gateway.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, cortexFeedPath, nil))
	if response.Code != http.StatusForbidden {
		t.Fatalf("gateway status = %d; want 403 from upstream", response.Code)
	}
	if got := response.Body.String(); got != body {
		t.Fatalf("gateway body = %q; want %q", got, body)
	}
}

// The export path forwards its exact path and query string, like the feed path.
func TestCortexExportForwardsExactPathAndQuery(t *testing.T) {
	sock := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != cortexExportPath {
			t.Errorf("upstream path = %q; want %q", r.URL.Path, cortexExportPath)
		}
		if r.URL.Query().Get("cortex_id") != "c1" || r.URL.Query().Get("after") != "9" {
			t.Errorf("upstream query = %q", r.URL.RawQuery)
		}
		w.WriteHeader(http.StatusOK)
	}))
	gateway := testServer(&config.Config{Port: 8888, CortexSocketPath: sock})
	response := httptest.NewRecorder()
	gateway.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, cortexExportPath+"?cortex_id=c1&after=9", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("gateway status = %d", response.Code)
	}
}

// Near-miss paths under the Cortex prefix answer 404 and never reach the
// Cortex socket (or the proof socket).
func TestCortexNearMissPathsAre404NeverProxied(t *testing.T) {
	cortex := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("cortex socket reached for %q", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	proof := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("proof socket reached for %q", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	gateway := testServer(&config.Config{Port: 8888, CortexSocketPath: cortex, KnirvProofSocketPath: proof})
	for _, path := range []string{
		cortexFeedPath + "/",
		cortexExportPath + "/extra",
		cortexPrefix + "release-feed-other",
	} {
		response := httptest.NewRecorder()
		gateway.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("%s status = %d; want 404", path, response.Code)
		}
	}
}
