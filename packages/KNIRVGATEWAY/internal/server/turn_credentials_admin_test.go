package server

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Synthetic signing key for admin JWTs in these tests only.
const turnTestAdminSecret = "synthetic-admin-secret-for-turn-tests"

func turnTestAdminToken(t *testing.T, role, sub string) string {
	t.Helper()
	return "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, turnTestAdminSecret, jwt.MapClaims{
		"role": role,
		"sub":  sub,
		"exp":  time.Now().Add(time.Hour).Unix(),
	})
}

// A valid admin JWT must be accepted without any backend session call, and all
// admin tokens must share one "admin" bucket.
func TestTurnCredentialsAdminTokenUsesAdminBucketWithoutBackend(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", turnTestAdminSecret)
	fake := newFakeTurnIdentifier()
	rig := newTurnCredentialTestRouter(turnTestSecret, "turn.knirv.example", time.Now, fake)

	for i := 0; i < turnCredentialsRateLimitPerMinute; i++ {
		auth := turnTestAdminToken(t, "admin", "operator-"+strconv.Itoa(i))
		rec := turnPost(t, rig.router, auth, `{}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin request %d: got %d, want 200 (body %s)", i, rec.Code, rec.Body.String())
		}
	}
	if n := fake.callCount(); n != 0 {
		t.Fatalf("admin tokens reached the backend session check %d times; want 0", n)
	}

	// Distinct admin tokens share one bucket, so the next one is limited.
	rec := turnPost(t, rig.router, turnTestAdminToken(t, "admin", "one-more"), `{}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("admin bucket not shared across tokens: got %d, want 429", rec.Code)
	}
	if n := fake.callCount(); n != 0 {
		t.Fatalf("backend called %d times for admin tokens; want 0", n)
	}
}

// A validly signed JWT whose role is not admin must not take the admin branch:
// it is verified by the backend identity check like any other bearer token.
func TestTurnCredentialsNonAdminJWTFallsThroughToBackend(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", turnTestAdminSecret)
	fake := newFakeTurnIdentifier()
	rig := newTurnCredentialTestRouter(turnTestSecret, "turn.knirv.example", time.Now, fake)

	auth := turnTestAdminToken(t, "user", "someone")
	rec := turnPost(t, rig.router, auth, `{}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("non-admin JWT unknown to backend: got %d, want 401", rec.Code)
	}
	if n := fake.callCount(); n != 1 {
		t.Fatalf("backend session check calls = %d, want 1", n)
	}
}
