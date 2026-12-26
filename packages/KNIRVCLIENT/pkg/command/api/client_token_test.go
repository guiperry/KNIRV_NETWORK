package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientTokenMiddleware(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := clientTokenMiddleware("secret-token")(ok)

	cases := []struct {
		name, path, auth string
		want             int
	}{
		{"no header", "/api/v1/agents", "", http.StatusUnauthorized},
		{"wrong token", "/api/v1/agents", "Bearer nope", http.StatusUnauthorized},
		{"non-bearer scheme", "/api/v1/agents", "Basic c2VjcmV0LXRva2Vu", http.StatusUnauthorized},
		{"prefix of token", "/api/v1/agents", "Bearer secret", http.StatusUnauthorized},
		{"right token", "/api/v1/agents", "Bearer secret-token", http.StatusOK},
		{"health exempt", "/api/v1/health", "", http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, c.path, nil)
			if c.auth != "" {
				req.Header.Set("Authorization", c.auth)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("status %d, want %d", rec.Code, c.want)
			}
		})
	}
}

func TestClientTokenMiddlewareEmptyIsNoop(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := clientTokenMiddleware("")(ok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("empty token must not gate, got %d", rec.Code)
	}
}
