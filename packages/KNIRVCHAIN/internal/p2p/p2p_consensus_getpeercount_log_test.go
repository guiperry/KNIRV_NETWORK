package p2p

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// peerCountClient builds a P2PConsensusManager whose gateway returns body with status 200.
func peerCountClient(body io.Reader) *P2PConsensusManager {
	return &P2PConsensusManager{
		internalToken: gwTestToken,
		gatewayClient: &http.Client{Transport: hardenRT(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
				Body: io.NopCloser(body), Request: r}, nil
		})},
	}
}

// TestGetPeerCountDropIsLoggedWithoutBody: an over-limit peer list returns 0, is logged once
// under GetPeerCount, and the log line carries no body bytes, token or URL.
func TestGetPeerCountDropIsLoggedWithoutBody(t *testing.T) {
	h := &decodeLogHarness{now: time.Unix(1000, 0)}
	h.install(t)

	if n := peerCountClient(oversizeBody()).GetPeerCount(); n != 0 {
		t.Fatalf("GetPeerCount over limit = %d, want 0", n)
	}
	if len(h.lines) != 1 {
		t.Fatalf("log lines = %d, want 1: %q", len(h.lines), h.lines)
	}
	line := h.lines[0]
	if !strings.Contains(line, "GetPeerCount") || !strings.Contains(line, "over size limit") {
		t.Errorf("log line missing reader or class: %q", line)
	}
	if strings.Contains(line, decodeLogMarker) || strings.Contains(line, gwTestToken) || strings.Contains(line, "localhost") {
		t.Errorf("log line carries body, token or URL: %q", line)
	}
}

// TestGetPeerCountUndecodableIsLogged: invalid JSON returns 0 and logs the undecodable class without body bytes.
func TestGetPeerCountUndecodableIsLogged(t *testing.T) {
	h := &decodeLogHarness{now: time.Unix(1000, 0)}
	h.install(t)

	body := strings.NewReader(`{"peers": ` + decodeLogMarker)
	if n := peerCountClient(body).GetPeerCount(); n != 0 {
		t.Fatalf("GetPeerCount undecodable = %d, want 0", n)
	}
	if len(h.lines) != 1 {
		t.Fatalf("log lines = %d, want 1: %q", len(h.lines), h.lines)
	}
	if !strings.Contains(h.lines[0], "GetPeerCount") || !strings.Contains(h.lines[0], "unreadable or undecodable") {
		t.Errorf("log line missing reader or class: %q", h.lines[0])
	}
	if strings.Contains(h.lines[0], decodeLogMarker) {
		t.Errorf("log line carries body bytes: %q", h.lines[0])
	}
}

// TestGetPeerCountRateLimit: at most one GetPeerCount line per minute, measured on the injected clock.
func TestGetPeerCountRateLimit(t *testing.T) {
	h := &decodeLogHarness{now: time.Unix(1000, 0)}
	h.install(t)

	// Three drops at t, t+30s, t+61s: the second is suppressed, the third is logged.
	for _, d := range []time.Duration{0, 30 * time.Second, 61 * time.Second} {
		h.now = time.Unix(1000, 0).Add(d)
		peerCountClient(oversizeBody()).GetPeerCount()
	}
	if len(h.lines) != 2 {
		t.Fatalf("log lines = %d, want 2 (t and t+61s): %q", len(h.lines), h.lines)
	}
}

// TestGetPeerCountValidNoLog: a valid peer list returns its length and is not logged.
func TestGetPeerCountValidNoLog(t *testing.T) {
	h := &decodeLogHarness{now: time.Unix(1000, 0)}
	h.install(t)

	if n := peerCountClient(strings.NewReader(`{"peers":["a","b"]}`)).GetPeerCount(); n != 2 {
		t.Fatalf("GetPeerCount = %d, want 2", n)
	}
	if len(h.lines) != 0 {
		t.Errorf("unexpected log lines for a valid response: %q", h.lines)
	}
}
