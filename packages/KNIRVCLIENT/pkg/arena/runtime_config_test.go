package arena

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRuntimeConfigPointsAtSelf: T-878 acceptance. The embedded Arena resolves
// no remote (testnet or mainnet) server: its runtime config names this Client.
func TestRuntimeConfigPointsAtSelf(t *testing.T) {
	h, err := Handler()
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, RuntimeConfigPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 for %s", rec.Code, RuntimeConfigPath)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type %q, want application/json", ct)
	}
	var cfg RuntimeConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("body is not JSON: %v: %q", err, rec.Body.String())
	}
	if cfg.ServerURL != "http://"+Addr {
		t.Fatalf("serverUrl %q, want http://%s (this Client)", cfg.ServerURL, Addr)
	}
	if cfg.Network != "local" {
		t.Fatalf("network %q, want local", cfg.Network)
	}
	for _, remote := range []string{"testnet", "knirv.com"} {
		if strings.Contains(rec.Body.String(), remote) {
			t.Fatalf("runtime config names a remote server (%q): %s", remote, rec.Body.String())
		}
	}
}

// TestRuntimeConfigNotCached: the config must reflect the running Client, never a stale copy.
func TestRuntimeConfigNotCached(t *testing.T) {
	h, err := Handler()
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, RuntimeConfigPath, nil))
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q, want no-store", cc)
	}
}

// TestRuntimeConfigServedWithoutBundle: the config does not depend on a built
// bundle; the 503 path for a missing bundle must not swallow it.
func TestRuntimeConfigServedWithoutBundle(t *testing.T) {
	h, err := Handler()
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, RuntimeConfigPath, nil))
	if rec.Code == http.StatusServiceUnavailable {
		t.Fatalf("runtime config returned 503; it must be served even with no bundle")
	}
}
