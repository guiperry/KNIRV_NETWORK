package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
)

func TestCortexFeedForwardsExactPathAndQuery(t *testing.T) {
	sock := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != cortexFeedPath {
			t.Errorf("upstream path = %q", r.URL.Path)
		}
		if r.URL.Query().Get("cortex_id") != "c1" || r.URL.Query().Get("after") != "4" {
			t.Errorf("upstream query = %q", r.URL.RawQuery)
		}
		w.WriteHeader(http.StatusOK)
	}))
	gateway := testServer(&config.Config{Port: 8888, CortexSocketPath: sock, KnirvProofSocketPath: sock})
	request := httptest.NewRequest(http.MethodGet, cortexFeedPath+"?cortex_id=c1&after=4", nil)
	response := httptest.NewRecorder()
	gateway.router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("gateway status = %d", response.Code)
	}
}

// OQ-53 option B: the owner session token reaches the Cortex service unchanged
// on both feed paths (positive case).
func TestCortexFeedForwardsAuthorization(t *testing.T) {
	for _, path := range []string{cortexFeedPath, cortexExportPath} {
		sock := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Authorization"); got != "Bearer token-one" {
				t.Errorf("%s: upstream Authorization = %q; want forwarded token", r.URL.Path, got)
			}
			w.WriteHeader(http.StatusOK)
		}))
		gateway := testServer(&config.Config{Port: 8888, CortexSocketPath: sock})
		request := httptest.NewRequest(http.MethodGet, path+"?cortex_id=c1", nil)
		request.Header.Set("Authorization", "Bearer token-one")
		response := httptest.NewRecorder()
		gateway.router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: gateway status = %d", path, response.Code)
		}
	}
}

// A request without a bearer token is forwarded without one; the gateway never
// invents credentials.
func TestCortexFeedNoAuthorizationStaysAbsent(t *testing.T) {
	sock := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("upstream got Authorization = %q; want none", got)
		}
		w.WriteHeader(http.StatusOK)
	}))
	gateway := testServer(&config.Config{Port: 8888, CortexSocketPath: sock})
	response := httptest.NewRecorder()
	gateway.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, cortexFeedPath, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("gateway status = %d", response.Code)
	}
}

func TestCortexFeedUnsetIs404AndNeverReachesProofSocket(t *testing.T) {
	proof := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("proof socket reached for %q", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	gateway := testServer(&config.Config{Port: 8888, KnirvProofSocketPath: proof})
	for _, path := range []string{cortexFeedPath, cortexExportPath, cortexPrefix + "other"} {
		response := httptest.NewRecorder()
		gateway.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("%s status = %d; want 404", path, response.Code)
		}
	}
}

func TestCortexPrefixNeverFallsThroughToProofSocket(t *testing.T) {
	proof := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("proof socket reached for %q", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	cortex := startUnixUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("cortex socket reached for %q", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	gateway := testServer(&config.Config{Port: 8888, CortexSocketPath: cortex, KnirvProofSocketPath: proof})
	response := httptest.NewRecorder()
	gateway.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, cortexPrefix+"other", nil))
	if response.Code != http.StatusNotFound {
		t.Errorf("status = %d; want 404", response.Code)
	}
}
