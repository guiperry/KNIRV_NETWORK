package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTurnPeerKeyIPv6UsesSlash64(t *testing.T) {
	req := func(remote string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/turn/credentials", nil)
		r.RemoteAddr = remote
		return r
	}
	same := turnPeerKey(req("[2001:db8:0:1::1]:4000"))
	if same != turnPeerKey(req("[2001:db8:0:1:ffff:ffff:ffff:ffff]:4001")) {
		t.Fatalf("two addresses in one /64 got different failure keys")
	}
	if same == turnPeerKey(req("[2001:db8:0:2::1]:4000")) {
		t.Fatalf("addresses in different /64 prefixes share a failure key")
	}
	if got := turnPeerKey(req("192.0.2.10:5000")); got != "192.0.2.10" {
		t.Fatalf("IPv4 peer key = %q, want 192.0.2.10", got)
	}
}

// One IPv6 host rotating addresses inside its /64 must still exhaust one failure
// budget, so it cannot fill the failure table with one key per request.
func TestTurnCredentialsFailureBudgetIPv6SharedWithinSlash64(t *testing.T) {
	fake := newFakeTurnIdentifier()
	rig := newTurnCredentialTestRouter(turnTestSecret, "turn.knirv.example", time.Now, fake)
	for i := 0; i < turnCredentialsFailureLimitPerMinute; i++ {
		remote := fmt.Sprintf("[2001:db8:0:1::%x]:4000", i+1)
		if rec := turnPostFrom(t, rig.router, remote, "Bearer forged", `{}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: got %d, want 401", i, rec.Code)
		}
	}
	rec := turnPostFrom(t, rig.router, "[2001:db8:0:1::ffff]:4000", "Bearer forged", `{}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("new address in the same /64 escaped the failure budget: got %d, want 429", rec.Code)
	}
}
