package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

// E1: every HTTP call without the bearer token fails.
func TestBearerTokenRequiredOnHTTP(t *testing.T) {
	h := requireToken("s3cret", okHandler())
	cases := []struct {
		name string
		auth string
		want int
	}{
		{"no header", "", http.StatusUnauthorized},
		{"wrong token", "Bearer nope", http.StatusUnauthorized},
		{"wrong scheme", "Basic s3cret", http.StatusUnauthorized},
		{"right token", "Bearer s3cret", http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9801/api/v1/agents", nil)
			if c.auth != "" {
				req.Header.Set("Authorization", c.auth)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != c.want {
				t.Fatalf("status %d, want %d", rr.Code, c.want)
			}
		})
	}
}

// E1: the WebSocket upgrade needs the token too (header, or ?token= for browsers).
func TestWebSocketRequiresToken(t *testing.T) {
	hub := NewWebSocketHub()
	go hub.Run()
	mux := http.NewServeMux()
	mux.Handle("/ws", requireToken("s3cret", http.HandlerFunc(hub.HandleWebSocket)))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"

	_, resp, err := websocket.DefaultDialer.Dial(base, nil)
	if err == nil {
		t.Fatal("WebSocket dial without a token succeeded")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no-token dial: resp=%v err=%v, want 401", resp, err)
	}

	c, _, err := websocket.DefaultDialer.Dial(base, http.Header{"Authorization": {"Bearer s3cret"}})
	if err != nil {
		t.Fatalf("header token refused: %v", err)
	}
	c.Close()

	c2, _, err := websocket.DefaultDialer.Dial(base+"?token=s3cret", nil)
	if err != nil {
		t.Fatalf("query token refused: %v", err)
	}
	c2.Close()
}

// E2: the listener binds loopback unless told otherwise.
func TestListenDefaultsToLoopback(t *testing.T) {
	if DefaultListenHost != "127.0.0.1" {
		t.Fatalf("DefaultListenHost = %q, want 127.0.0.1", DefaultListenHost)
	}
	if got := listenAddr(DefaultListenHost, "9801"); got != "127.0.0.1:9801" {
		t.Fatalf("listenAddr = %q", got)
	}
	if got := listenAddr("", "9801"); got != "127.0.0.1:9801" {
		t.Fatalf("empty host must not mean all interfaces, got %q", got)
	}
}

// E3: CORS is same-origin only; never a wildcard.
func TestCORSSameOriginOnly(t *testing.T) {
	h := sameOriginCORS(okHandler())

	foreign := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9801/api/v1/agents", nil)
	foreign.Header.Set("Origin", "https://evil.example")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, foreign)
	if v := rr.Header().Get("Access-Control-Allow-Origin"); v != "" {
		t.Fatalf("foreign origin got Access-Control-Allow-Origin %q", v)
	}

	own := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9801/api/v1/agents", nil)
	own.Header.Set("Origin", "http://127.0.0.1:9801")
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, own)
	if v := rr2.Header().Get("Access-Control-Allow-Origin"); v != "http://127.0.0.1:9801" {
		t.Fatalf("same origin got %q", v)
	}
}

// E3: a WebSocket from a foreign browser origin is refused; same origin passes.
func TestWebSocketRejectsForeignOrigin(t *testing.T) {
	hub := NewWebSocketHub()
	go hub.Run()
	mux := http.NewServeMux()
	mux.Handle("/ws", http.HandlerFunc(hub.HandleWebSocket))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"

	_, _, err := websocket.DefaultDialer.Dial(base, http.Header{"Origin": {"https://evil.example"}})
	if err == nil {
		t.Fatal("foreign WebSocket origin was accepted")
	}

	c, _, err := websocket.DefaultDialer.Dial(base, http.Header{"Origin": {srv.URL}})
	if err != nil {
		t.Fatalf("same-origin WebSocket refused: %v", err)
	}
	c.Close()
}
