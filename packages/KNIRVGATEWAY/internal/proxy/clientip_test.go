package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func newReq(remote, cf string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = remote
	if cf != "" {
		r.Header.Set(cfConnectingIP, cf)
	}
	return r
}

func TestClientIPLoopbackPeerUsesCFConnectingIP(t *testing.T) {
	if got := clientIP(newReq("127.0.0.1:5555", "203.0.113.7")); got != "203.0.113.7" {
		t.Fatalf("got %q", got)
	}
}

func TestClientIPNonLoopbackPeerIgnoresCFHeader(t *testing.T) {
	if got := clientIP(newReq("198.51.100.9:443", "203.0.113.7")); got != "198.51.100.9" {
		t.Fatalf("spoofed CF header accepted: %q", got)
	}
}

func TestClientIPMalformedCFHeaderFallsBackToPeer(t *testing.T) {
	if got := clientIP(newReq("127.0.0.1:5555", "not-an-ip")); got != "127.0.0.1" {
		t.Fatalf("got %q", got)
	}
}

func TestClientIPNoCFHeaderUsesPeer(t *testing.T) {
	if got := clientIP(newReq("[2001:db8::1]:443", "")); got != "2001:db8::1" {
		t.Fatalf("got %q", got)
	}
}

func TestProxyOverwritesInboundClientIPHeader(t *testing.T) {
	var seen string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get(ClientIPHeader)
	}))
	defer up.Close()
	h := NewHandler(nil)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "198.51.100.9:443"
	r.Header.Set(ClientIPHeader, "10.0.0.1") // injected by caller
	h.ProxyTo(up.URL, nil).ServeHTTP(httptest.NewRecorder(), r)
	if seen != "198.51.100.9" {
		t.Fatalf("backend saw %q, want gateway-set peer address", seen)
	}
}
