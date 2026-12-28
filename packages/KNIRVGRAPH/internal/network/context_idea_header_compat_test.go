package network

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// T-837: the DVE headers are written under their new names; the pre-rename
// spellings are still read so older clients keep working.
func TestCallerDVEAcceptsLegacyHeader(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("X-KNIRV-Stem-ID", "stem-legacy")
	got, ok := callerDVE(httptest.NewRecorder(), r)
	if !ok || got != "stem-legacy" {
		t.Fatalf("legacy header: got %q ok=%v, want stem-legacy true", got, ok)
	}
}

func TestCallerDVEPrefersNewHeader(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("X-KNIRV-DVE-ID", "dve-new")
	r.Header.Set("X-KNIRV-Stem-ID", "stem-legacy")
	got, ok := callerDVE(httptest.NewRecorder(), r)
	if !ok || got != "dve-new" {
		t.Fatalf("new header: got %q ok=%v, want dve-new true", got, ok)
	}
}

func TestCallerCrossDVEAcceptsLegacyFlag(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("X-KNIRV-Cross-Stem", "1")
	if !callerCrossDVE(r) {
		t.Fatal("legacy X-KNIRV-Cross-Stem: 1 must enable cross-DVE read")
	}
	r2 := httptest.NewRequest(http.MethodGet, "/x", nil)
	r2.Header.Set("X-KNIRV-Cross-DVE", "1")
	if !callerCrossDVE(r2) {
		t.Fatal("X-KNIRV-Cross-DVE: 1 must enable cross-DVE read")
	}
	r3 := httptest.NewRequest(http.MethodGet, "/x", nil)
	r3.Header.Set("X-KNIRV-Cross-DVE", "true")
	if callerCrossDVE(r3) {
		t.Fatal("only exact value 1 enables cross-DVE read")
	}
}
