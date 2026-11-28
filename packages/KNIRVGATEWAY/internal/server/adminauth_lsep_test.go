package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// U+2028 and U+2029 (categories Zl and Zp) are refused in an admin sub. They are not
// control or format characters, so the Cc/Cf check alone let them through.
func TestAdminSub_LineAndParagraphSeparatorsRefused(t *testing.T) {
	for _, sub := range []string{"a b", "a b", " ", " ", "user "} {
		if validAdminSubject(sub) {
			t.Errorf("validAdminSubject(%q) = true, want false", sub)
		}
	}

	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	for _, sub := range []string{"a b", "a b"} {
		tok := signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{
			"role": "admin",
			"sub":  sub,
			"exp":  time.Now().Add(time.Hour).Unix(),
		})
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		if status, body := verifyAdminBearer(r); status != http.StatusUnauthorized {
			t.Errorf("sub %q: status=%d body=%s, want 401", sub, status, body)
		}
	}
}

// A valid admin token with an ordinary sub is still accepted.
func TestAdminSub_ValidSubStillAccepted(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	for _, sub := range []string{"admin-sub-1", "user 1", "日本語-1"} {
		if !validAdminSubject(sub) {
			t.Errorf("validAdminSubject(%q) = false, want true", sub)
		}
		tok := signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{
			"role": "admin",
			"sub":  sub,
			"exp":  time.Now().Add(time.Hour).Unix(),
		})
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		if status, body := verifyAdminBearer(r); status != 0 {
			t.Errorf("sub %q: status=%d body=%s, want accepted (0)", sub, status, body)
		}
	}
}
