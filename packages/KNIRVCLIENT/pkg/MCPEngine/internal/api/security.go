package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// DefaultListenHost is the address the API binds unless --listen says otherwise (E2).
const DefaultListenHost = "127.0.0.1"

// listenAddr joins the listen host and port. An empty host means the loopback
// default, never all interfaces (E2).
func listenAddr(host, port string) string {
	if host == "" {
		host = DefaultListenHost
	}
	return net.JoinHostPort(host, port)
}

// requireToken rejects any request that does not carry the bearer token (E1).
// WebSocket upgrades may pass the token as ?token= because browsers cannot set
// headers on a WebSocket; plain HTTP never reads the query, so the token does
// not end up in URLs for ordinary calls.
func requireToken(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := bearerFrom(r)
		if token == "" || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="mcpengine"`)
			jsonError(w, http.StatusUnauthorized, "missing or invalid bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearerFrom(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return r.URL.Query().Get("token")
	}
	return ""
}

// sameOrigin reports whether a browser Origin header names the host the request
// was sent to (E3). A request with no Origin is not a cross-site browser request;
// it still needs the token.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

// sameOriginCORS allows cross-origin reads only from the API's own origin (E3).
// It never sends a wildcard.
func sameOriginCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && sameOrigin(r) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ResolveToken returns the API bearer token. An explicit token (flag or
// MCPENGINE_TOKEN) wins. Otherwise a token is read from or generated into
// dataDir/api_token with mode 0600, and the returned source is that path. The
// token value itself is never logged (E1).
func ResolveToken(configured, dataDir string) (token, source string, err error) {
	if configured != "" {
		return configured, "flag or MCPENGINE_TOKEN", nil
	}
	path := filepath.Join(dataDir, "api_token")
	if b, rerr := os.ReadFile(path); rerr == nil {
		if t := strings.TrimSpace(string(b)); len(t) >= 32 {
			return t, path, nil
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	token = hex.EncodeToString(buf)
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(path, []byte(token+"\n"), 0600); err != nil {
		return "", "", err
	}
	return token, path, nil
}
