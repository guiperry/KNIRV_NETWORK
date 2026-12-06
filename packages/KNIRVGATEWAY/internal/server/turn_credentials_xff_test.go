package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

// Failure budget must key on the TCP peer only: rotating X-Forwarded-For must not
// reset it.
func TestValidatorFailureKeyIgnoresXForwardedFor(t *testing.T) {
	fake := newFakeTurnIdentifier()
	r := mux.NewRouter()
	deps := turnCredentialDeps{secret: turnTestSecret, udpPort: 3478, tcpPort: 3479, identify: fake.identify, now: time.Now}
	r.HandleFunc("/api/turn/credentials", withTurnCredentials(deps, newTurnLimiters(time.Now), deps.handler())).Methods("POST")
	for i := 0; i < turnCredentialsFailureLimitPerMinute; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/turn/credentials", strings.NewReader(`{}`))
		req.RemoteAddr = "198.51.100.9:4000"
		req.Header.Set("Authorization", "Bearer forged")
		req.Header.Set("X-Forwarded-For", fmt.Sprintf("10.0.0.%d", i))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/turn/credentials", strings.NewReader(`{}`))
	req.RemoteAddr = "198.51.100.9:4000"
	req.Header.Set("Authorization", "Bearer forged")
	req.Header.Set("X-Forwarded-For", "10.9.9.9")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("rotating X-Forwarded-For bypassed the failure budget: got %d", rec.Code)
	}
}
