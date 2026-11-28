package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// signAdminToken signs claims with the given method and key. Keys are generated
// at runtime; nothing here reuses a repo literal.
func signAdminToken(t *testing.T, method jwt.SigningMethod, key string, claims jwt.MapClaims) string {
	t.Helper()
	s, err := jwt.NewWithClaims(method, claims).SignedString([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// serveAdmin runs requireAdminJWT around a recording next handler.
func serveAdmin(t *testing.T, method, auth string) (int, bool) {
	t.Helper()
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(method, "/api/v1/monitor/status", nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	requireAdminJWT(next).ServeHTTP(rec, req)
	return rec.Code, called
}

func TestRequireAdminJWTHardening(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)

	validClaims := func() jwt.MapClaims {
		return jwt.MapClaims{"role": "admin", "sub": "test-admin", "exp": time.Now().Add(time.Hour).Unix()}
	}
	valid := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, validClaims())

	cases := []struct {
		name     string
		method   string
		auth     string
		wantCode int
		wantNext bool
	}{
		{"valid admin GET", http.MethodGet, valid, http.StatusOK, true},
		{"valid admin POST", http.MethodPost, valid, http.StatusOK, true},
		{"valid admin HEAD", http.MethodHead, valid, http.StatusOK, true},
		{"no exp claim", http.MethodGet,
			"Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{"role": "admin", "sub": "test-admin"}),
			http.StatusUnauthorized, false},
		{"HS384 signed token", http.MethodGet,
			"Bearer " + signAdminToken(t, jwt.SigningMethodHS384, secret, validClaims()),
			http.StatusUnauthorized, false},
		{"role Admin (mixed case)", http.MethodGet,
			"Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{"role": "Admin", "sub": "test-admin", "exp": time.Now().Add(time.Hour).Unix()}),
			http.StatusForbidden, false},
		{"role ADMIN (upper case)", http.MethodGet,
			"Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{"role": "ADMIN", "sub": "test-admin", "exp": time.Now().Add(time.Hour).Unix()}),
			http.StatusForbidden, false},
		{"role viewer", http.MethodGet,
			"Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{"role": "viewer", "sub": "test-admin", "exp": time.Now().Add(time.Hour).Unix()}),
			http.StatusForbidden, false},
		{"expired token", http.MethodGet,
			"Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, jwt.MapClaims{"role": "admin", "sub": "test-admin", "exp": time.Now().Add(-time.Hour).Unix()}),
			http.StatusUnauthorized, false},
		{"wrong signing key", http.MethodGet,
			"Bearer " + signAdminToken(t, jwt.SigningMethodHS256, randomHex(t), validClaims()),
			http.StatusUnauthorized, false},
		{"no authorization header", http.MethodGet, "", http.StatusUnauthorized, false},
		{"wrong scheme", http.MethodGet, "Token " + valid[7:], http.StatusUnauthorized, false},
		{"PUT with valid token", http.MethodPut, valid, http.StatusMethodNotAllowed, false},
		{"DELETE with valid token", http.MethodDelete, valid, http.StatusMethodNotAllowed, false},
		{"PATCH with valid token", http.MethodPatch, valid, http.StatusMethodNotAllowed, false},
		// OPTIONS passes the method gate but still needs a token. rs/cors answers
		// real preflights before this handler runs.
		{"OPTIONS without token passes gate", http.MethodOptions, "", http.StatusUnauthorized, false},
		{"OPTIONS with valid token", http.MethodOptions, valid, http.StatusOK, true},
	}

	for _, c := range cases {
		code, called := serveAdmin(t, c.method, c.auth)
		if code != c.wantCode {
			t.Errorf("%s: status = %d, want %d", c.name, code, c.wantCode)
		}
		if called != c.wantNext {
			t.Errorf("%s: next called = %v, want %v", c.name, called, c.wantNext)
		}
	}
}

func TestRequireAdminJWTEmptySecretFailsClosed(t *testing.T) {
	t.Setenv("KNIRV_JWT_SECRET", "")
	valid := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, randomHex(t),
		jwt.MapClaims{"role": "admin", "sub": "test-admin", "exp": time.Now().Add(time.Hour).Unix()})
	code, called := serveAdmin(t, http.MethodGet, valid)
	if code != http.StatusServiceUnavailable {
		t.Errorf("empty secret: status = %d, want 503", code)
	}
	if called {
		t.Errorf("empty secret: next handler ran")
	}
}
