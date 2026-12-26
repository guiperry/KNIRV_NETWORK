package api

import (
	"crypto/subtle"
	"net/http"
	"os"
	"strings"

	"github.com/gorilla/mux"
)

// ClientTokenEnv names the environment variable the KNIRV client sets when it
// starts this backend (T-659 C3.4). When it is set, every /api/v1 route except
// the health probe requires "Authorization: Bearer <token>".
const ClientTokenEnv = "KNIRV_CLIENT_TOKEN"

// clientHealthPath is exempt so the client can probe readiness before it knows
// the token is accepted.
const clientHealthPath = "/api/v1/health"

// clientTokenMiddleware refuses API requests that lack the client bearer token.
// The comparison is constant-time. It is a no-op when token is empty.
func clientTokenMiddleware(token string) mux.MiddlewareFunc {
	want := []byte(token)
	return func(next http.Handler) http.Handler {
		if token == "" {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == clientHealthPath {
				next.ServeHTTP(w, r)
				return
			}
			got := ""
			if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
				got = strings.TrimPrefix(h, "Bearer ")
			}
			if got == "" || subtle.ConstantTimeCompare([]byte(got), want) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="knirv-command-center"`)
				http.Error(w, "client token required", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// clientTokenFromEnv returns the client token, or "" when the backend was not
// started by the KNIRV client.
func clientTokenFromEnv() string {
	return strings.TrimSpace(os.Getenv(ClientTokenEnv))
}
