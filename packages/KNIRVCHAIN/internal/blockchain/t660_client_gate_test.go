package blockchain

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestT660_ClientWriteRefused_FailsClosedWithoutToken(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	w := httptest.NewRecorder()
	if !clientWriteRefused(w, true, "block") {
		t.Fatal("client role without token must refuse")
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("code %d, want 503", w.Code)
	}
}

func TestT660_ClientWriteRefused_PeerRoleFailsOpen(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	w := httptest.NewRecorder()
	if clientWriteRefused(w, false, "block") {
		t.Fatal("peer role must keep fail-open behaviour")
	}
}

func TestT660_ClientWriteRefused_TokenSetDefersToPeerGate(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "tok")
	w := httptest.NewRecorder()
	if clientWriteRefused(w, true, "transaction") {
		t.Fatal("with token set the existing gate decides, not the client refusal")
	}
}
