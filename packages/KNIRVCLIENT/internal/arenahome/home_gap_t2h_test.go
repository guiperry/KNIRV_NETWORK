package arenahome

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// T-849 gap tests (t2h, scratch only). They target acceptance rows that the
// rev2 patch does not yet satisfy, so they are expected to FAIL on rev2 until
// the Origin/Host guard and the sealed-judgment rule are implemented.

// doHeaders is do() plus request headers.
func doHeaders(t *testing.T, h http.Handler, method, path, body, remote string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, Prefix+path, strings.NewReader(body))
	req.Host = "127.0.0.1:8080"
	req.RemoteAddr = remote
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// AT0.4: "No cookie or wrong origin gets 401/403". The Origin half is not
// implemented in the rev2 guard (guard checks loopback and session only).
func TestForeignOriginRejected(t *testing.T) {
	f := &fake{enc: []Encounter{{ID: "open"}}}
	h := newHandler(f, true)
	rec := doHeaders(t, h, "GET", "/encounters", "", loop,
		map[string]string{"Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
		t.Fatalf("foreign Origin with valid session: want 401/403, got %d", rec.Code)
	}
}

// AT0.4 Host half: a request whose Host is not the loopback front door must be
// refused even with a valid session and an allowed-looking origin.
func TestForeignHostRejected(t *testing.T) {
	f := &fake{enc: []Encounter{{ID: "open"}}}
	h := newHandler(f, true)
	req := httptest.NewRequest("GET", Prefix+"/encounters", nil)
	req.Host = "attacker.example"
	req.RemoteAddr = loop
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusUnauthorized {
		t.Fatalf("foreign Host with valid session: want 401/403, got %d", rec.Code)
	}
}

// Sealed case before its Trial: the judgment must not be recorded (the card
// hides sealed cases from list and detail; a write must not reach the backend
// either, or the case is effectively exposed to the judge).
func TestSealedJudgmentRejectedBeforeTrial(t *testing.T) {
	f := &fake{enc: []Encounter{{ID: "sealed", Sealed: true}}}
	h := newHandler(f, true)
	body, _ := json.Marshal(Judgment{Call: "accept", Agent: "a", Phase: "p"})
	rec := do(t, h, "POST", "/encounters/sealed/judgment", string(body), loop)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("sealed judgment before trial: want 404, got %d", rec.Code)
	}
	if f.judged.Call != "" {
		t.Fatalf("backend RecordJudgment was reached for a sealed case: %+v", f.judged)
	}
}
