package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const turnMintTestInternalToken = "turn-mint-test-internal-token-0001"

// callTurnMintGated runs one request through turnMintGated and reports whether
// the wrapped handler was reached.
func callTurnMintGated(t *testing.T, internalToken string, headers map[string]string) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	reached := false
	h := turnMintGated(internalToken, func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodPost, "/api/mint/nrn", strings.NewReader(`{}`))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec, reached
}

func turnMintAdminBearer(t *testing.T, secret, role string) string {
	t.Helper()
	return signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{
		"role": role, "sub": "turn-mint-test",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
}

// Unauthenticated POST gets 401 and never reaches the handler.
func TestTurnMintNoCredentialsRejected(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", "turn-mint-jwt-secret-"+turnMintTestInternalToken)
	rec, reached := callTurnMintGated(t, turnMintTestInternalToken, nil)
	if reached {
		t.Fatal("unauthenticated mint reached the handler")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated POST = %d, want 401", rec.Code)
	}
}

// An admin JWT alone is not enough: the internal token is also required.
func TestTurnMintAdminJWTWithoutInternalTokenRejected(t *testing.T) {
	secret := "turn-mint-jwt-secret-" + turnMintTestInternalToken
	t.Setenv("KNIRV_JWT_SECRET", secret)
	tok := turnMintAdminBearer(t, secret, "admin")
	rec, reached := callTurnMintGated(t, turnMintTestInternalToken,
		map[string]string{"Authorization": "Bearer " + tok})
	if reached {
		t.Fatal("admin JWT without internal token reached the handler")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("admin JWT, no internal token = %d, want 401", rec.Code)
	}
}

// A wrong or truncated internal token is rejected even with an admin JWT.
func TestTurnMintWrongInternalTokenRejected(t *testing.T) {
	secret := "turn-mint-jwt-secret-" + turnMintTestInternalToken
	t.Setenv("KNIRV_JWT_SECRET", secret)
	tok := turnMintAdminBearer(t, secret, "admin")
	truncated := turnMintTestInternalToken[:len(turnMintTestInternalToken)-1]
	for _, supplied := range []string{"not-the-token", truncated, ""} {
		rec, reached := callTurnMintGated(t, turnMintTestInternalToken, map[string]string{
			"Authorization":             "Bearer " + tok,
			turnMintInternalTokenHeader: supplied,
		})
		if reached {
			t.Fatalf("internal token %q reached the handler", supplied)
		}
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("internal token %q = %d, want 401", supplied, rec.Code)
		}
	}
}

// A non-admin role is rejected even with the correct internal token.
func TestTurnMintNonAdminRoleRejected(t *testing.T) {
	secret := "turn-mint-jwt-secret-" + turnMintTestInternalToken
	t.Setenv("KNIRV_JWT_SECRET", secret)
	tok := turnMintAdminBearer(t, secret, "user")
	rec, reached := callTurnMintGated(t, turnMintTestInternalToken, map[string]string{
		"Authorization":             "Bearer " + tok,
		turnMintInternalTokenHeader: turnMintTestInternalToken,
	})
	if reached {
		t.Fatal("non-admin role reached the handler")
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin role = %d, want 403", rec.Code)
	}
}

// Admin JWT plus the correct internal token reaches the handler.
func TestTurnMintAdminJWTAndInternalTokenPasses(t *testing.T) {
	secret := "turn-mint-jwt-secret-" + turnMintTestInternalToken
	t.Setenv("KNIRV_JWT_SECRET", secret)
	tok := turnMintAdminBearer(t, secret, "admin")
	rec, reached := callTurnMintGated(t, turnMintTestInternalToken, map[string]string{
		"Authorization":             "Bearer " + tok,
		turnMintInternalTokenHeader: turnMintTestInternalToken,
	})
	if !reached {
		t.Fatalf("admin JWT + internal token did not reach the handler (status %d)", rec.Code)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("admin JWT + internal token = %d, want 200", rec.Code)
	}
}

// With no internal token configured the route fails closed, even for an admin.
func TestTurnMintUnconfiguredInternalTokenFailsClosed(t *testing.T) {
	secret := "turn-mint-jwt-secret-" + turnMintTestInternalToken
	t.Setenv("KNIRV_JWT_SECRET", secret)
	tok := turnMintAdminBearer(t, secret, "admin")
	rec, reached := callTurnMintGated(t, "", map[string]string{
		"Authorization":             "Bearer " + tok,
		turnMintInternalTokenHeader: "",
	})
	if reached {
		t.Fatal("route reached the handler with no internal token configured")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured internal token = %d, want 503", rec.Code)
	}
}

// The internal token alone is not enough: the admin JWT is also required.
func TestTurnMintInternalTokenWithoutAdminRejected(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", "turn-mint-jwt-secret-"+turnMintTestInternalToken)
	rec, reached := callTurnMintGated(t, turnMintTestInternalToken,
		map[string]string{turnMintInternalTokenHeader: turnMintTestInternalToken})
	if reached {
		t.Fatal("internal token without admin JWT reached the handler")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("internal token without admin JWT = %d, want 401", rec.Code)
	}
}
