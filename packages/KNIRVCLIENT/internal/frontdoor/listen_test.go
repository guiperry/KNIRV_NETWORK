package frontdoor

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestServeRefusesNonLoopbackBind(t *testing.T) {
	fd, err := New(Config{App: "arena", Upstream: mustURL(t, "http://127.0.0.1:1")})
	if err != nil {
		t.Fatal(err)
	}
	for _, bind := range []string{"0.0.0.0:0", ":0", "10.0.0.1:0", "example.com:0", "localhost:0", "127.0.0.1"} {
		if err := Serve(context.Background(), bind, fd); err == nil {
			t.Errorf("Serve(%q) accepted a non-loopback or malformed bind", bind)
		}
	}
}

func TestServeRefusesRebindingHostOnRealSocket(t *testing.T) {
	fd, err := New(Config{App: "arena", Upstream: mustURL(t, "http://127.0.0.1:1")})
	if err != nil {
		t.Fatal(err)
	}
	bind := freeLoopbackAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, bind, fd) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve returned %v after shutdown", err)
		}
	}()

	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	// Rebinding Host header: refused by the allow-list before anything else.
	bad, err := http.NewRequest(http.MethodGet, "http://"+bind+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	bad.Host = "evil.example"
	resp := doWhenUp(t, client, bad)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("rebinding Host: status %d, want 403", resp.StatusCode)
	}

	// Loopback Host with no session cookie: passes the allow-list, refused by the session check.
	good, err := http.NewRequest(http.MethodGet, "http://"+bind+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = client.Do(good)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("loopback Host without cookie: status %d, want 401", resp.StatusCode)
	}
}

// freeLoopbackAddr returns a 127.0.0.1:port that was free when checked.
func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// doWhenUp retries until the listener accepts, then returns the response.
func doWhenUp(t *testing.T, c *http.Client, req *http.Request) *http.Response {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := c.Do(req)
		if err == nil {
			return resp
		}
		if time.Now().After(deadline) {
			t.Fatalf("listener never came up: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
