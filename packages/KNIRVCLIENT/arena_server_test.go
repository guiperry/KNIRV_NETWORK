package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestArenaHandlerServesIndexAndFallsBack(t *testing.T) {
	h, err := arenaHandler()
	if err != nil {
		t.Fatalf("arenaHandler: %v", err)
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
	h, err := arenaHandler()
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
	u, err := arenaURL("https://gateway.example", "pair-123")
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
