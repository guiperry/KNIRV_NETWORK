package knirvserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestArenaHandlerServesIndexAndFallsBack(t *testing.T) {
	h, err := ArenaHandler()
	if err != nil {
		t.Fatalf("arenaHandler: %v", err)
	}
	// The bundle is embedded only after `make client-arena`. Without it the handler
	// must answer 503 with the build hint and must not serve an empty page. With it,
	// the Arena index must be served at /arena/ and client routes must fall back to it.
	probe := httptest.NewRecorder()
	h.ServeHTTP(probe, httptest.NewRequest(http.MethodGet, "/arena/", nil))
	if probe.Code == http.StatusServiceUnavailable {
		if !strings.Contains(probe.Body.String(), "make client-arena") {
			t.Fatalf("503 without build hint: %q", probe.Body.String())
		}
		return
	}
	for _, path := range []string{"/arena/", "/arena/some/client/route"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "<html") && !strings.Contains(rec.Body.String(), "<!doctype") && !strings.Contains(strings.ToLower(rec.Body.String()), "<!doctype") {
			t.Fatalf("%s: body is not the Arena index", path)
		}
	}
}

func TestArenaHandlerRejectsOutsidePrefix(t *testing.T) {
	h, err := ArenaHandler()
	if err != nil {
		t.Fatalf("arenaHandler: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/etc/passwd", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
}

func TestArenaURLOmitsCredentials(t *testing.T) {
	u, err := ArenaURL("https://gateway.example", "pair-123")
	if err != nil {
		t.Fatalf("arenaURL: %v", err)
	}
	if !strings.Contains(u, "/arena/?") || !strings.Contains(u, "pair=pair-123") {
		t.Fatalf("unexpected URL %q", u)
	}
	if strings.Contains(u, "token") {
		t.Fatalf("URL must not carry a token: %q", u)
	}
}
