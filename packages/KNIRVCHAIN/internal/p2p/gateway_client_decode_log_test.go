package p2p

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// decodeLogMarker is a body fragment that must never appear in errors or log lines.
const decodeLogMarker = "ZZ-BODY-MARKER-ZZ"

// decodeLogErrAfterReader yields one complete JSON prefix, then a read error.
type decodeLogErrAfterReader struct {
	data string
	done bool
}

func (r *decodeLogErrAfterReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, errors.New("network reset")
	}
	r.done = true
	return copy(p, r.data), nil
}

// TestV4ReadErrorYieldsNoPeers: an io read error must not be ignored, and no data may be returned.
func TestV4ReadErrorYieldsNoPeers(t *testing.T) {
	pcm := &P2PConsensusManager{internalToken: gwTestToken}
	pcm.gatewayClient = &http.Client{Transport: hardenRT(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
			Body: io.NopCloser(&decodeLogErrAfterReader{data: `{"peers":["x","y"]}`}), Request: r}, nil
	})}
	if n := pcm.GetPeerCount(); n != 0 {
		t.Errorf("GetPeerCount with read error = %d, want 0", n)
	}
}

// TestGatewayDecodeErrorsDoNotEchoBody: no decode or size error may carry body bytes.
func TestGatewayDecodeErrorsDoNotEchoBody(t *testing.T) {
	oversize := decodeLogMarker + strings.Repeat("a", gatewayMaxResponseBytes)
	cases := map[string]string{
		"over limit":   oversize,
		"invalid json": `{"peers": ` + decodeLogMarker,
	}
	for name, body := range cases {
		var v struct {
			Peers []string `json:"peers"`
		}
		err := decodeGatewayJSON(strings.NewReader(body), &v)
		if err == nil {
			t.Fatalf("%s: want error, got nil", name)
		}
		if strings.Contains(err.Error(), decodeLogMarker) {
			t.Errorf("%s: error text carries body bytes: %q", name, err.Error())
		}
	}

	// A read error after a valid prefix must not carry the prefix either.
	var v struct {
		Peers []string `json:"peers"`
	}
	err := decodeGatewayJSON(&decodeLogErrAfterReader{data: `{"peers":["` + decodeLogMarker + `"]}`}, &v)
	if err == nil {
		t.Fatal("read error: want error, got nil")
	}
	if strings.Contains(err.Error(), decodeLogMarker) {
		t.Errorf("read error text carries body bytes: %q", err.Error())
	}
}

// decodeLogHarness swaps the process-wide drop logger for a captured one with a fake clock.
type decodeLogHarness struct {
	now   time.Time
	lines []string
}

func (h *decodeLogHarness) install(t *testing.T) {
	t.Helper()
	saved := gatewayDecodeLog
	gatewayDecodeLog = &gatewayDecodeLogger{
		now:  func() time.Time { return h.now },
		logf: func(format string, args ...any) { h.lines = append(h.lines, fmt.Sprintf(format, args...)) },
	}
	t.Cleanup(func() { gatewayDecodeLog = saved })
}

func decodeLogClient(body io.Reader) *GatewayClient {
	return &GatewayClient{
		httpClient: &http.Client{Transport: hardenRT(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
				Body: io.NopCloser(body), Request: r}, nil
		})},
		gatewayURL:    "http://127.0.0.1:1",
		internalToken: gwTestToken,
	}
}

// oversizeBody is a body over the limit that starts with decodeLogMarker.
func oversizeBody() io.Reader {
	return strings.NewReader(decodeLogMarker + strings.Repeat("a", gatewayMaxResponseBytes))
}

// TestGatewayDropIsLoggedWithoutBody: the drop is logged once, names the reader and class, and never carries body bytes.
func TestGatewayDropIsLoggedWithoutBody(t *testing.T) {
	h := &decodeLogHarness{now: time.Unix(1000, 0)}
	h.install(t)

	gc := decodeLogClient(oversizeBody())
	if id := gc.GetPeerID(); id != "" {
		t.Fatalf("GetPeerID over limit = %q, want empty", id)
	}
	if len(h.lines) != 1 {
		t.Fatalf("log lines = %d, want 1: %q", len(h.lines), h.lines)
	}
	line := h.lines[0]
	if !strings.Contains(line, "GetPeerID") || !strings.Contains(line, "over size limit") {
		t.Errorf("log line missing reader or class: %q", line)
	}
	if strings.Contains(line, decodeLogMarker) || strings.Contains(line, gwTestToken) || strings.Contains(line, "127.0.0.1") {
		t.Errorf("log line carries body, token or URL: %q", line)
	}
}

// TestGatewayDecodeLogRateLimit: at most one line per reader per minute, measured on the injected clock.
func TestGatewayDecodeLogRateLimit(t *testing.T) {
	h := &decodeLogHarness{now: time.Unix(1000, 0)}
	h.install(t)

	// Three drops at t, t+30s, t+61s: the second is suppressed, the third is logged.
	steps := []time.Duration{0, 30 * time.Second, 61 * time.Second}
	for _, d := range steps {
		h.now = time.Unix(1000, 0).Add(d)
		gc := decodeLogClient(oversizeBody())
		gc.GetPeerID()
	}
	if len(h.lines) != 2 {
		t.Fatalf("log lines = %d, want 2 (t and t+61s): %q", len(h.lines), h.lines)
	}
}

// TestGatewayDecodeLogIsPerReader: a drop on one reader does not suppress another reader's first line.
func TestGatewayDecodeLogIsPerReader(t *testing.T) {
	h := &decodeLogHarness{now: time.Unix(1000, 0)}
	h.install(t)

	decodeLogClient(oversizeBody()).GetPeerID()
	decodeLogClient(oversizeBody()).GetSelfMultiaddrs()
	if len(h.lines) != 2 {
		t.Fatalf("log lines = %d, want 2 (one per reader): %q", len(h.lines), h.lines)
	}
	if !strings.Contains(h.lines[1], "GetSelfMultiaddrs") {
		t.Errorf("second line should name GetSelfMultiaddrs: %q", h.lines[1])
	}
}

// TestGatewayNoDropNoLog: a valid response is not logged.
func TestGatewayNoDropNoLog(t *testing.T) {
	h := &decodeLogHarness{now: time.Unix(1000, 0)}
	h.install(t)

	gc := decodeLogClient(strings.NewReader(`{"peer_id":"12D3KooWabc"}`))
	if id := gc.GetPeerID(); id != "12D3KooWabc" {
		t.Fatalf("GetPeerID = %q", id)
	}
	if len(h.lines) != 0 {
		t.Errorf("unexpected log lines for a valid response: %q", h.lines)
	}
}

// TestGatewayDecodeLoggerConcurrentNoteIsRaceFree: 100 goroutines call note() on four readers
// with a frozen clock. Each reader must log exactly once (the rate limit holds under concurrency).
// After a 61s advance, one more call per reader must log again. Data races on the reader map and
// the log sink are only visible under the race detector, so run this package with -race (CI must
// use `go test -race`); without -race this test checks the counts only.
func TestGatewayDecodeLoggerConcurrentNoteIsRaceFree(t *testing.T) {
	h := &decodeLogHarness{now: time.Unix(1000, 0)}
	h.install(t)

	readers := []string{"GetPeerID", "GetSelfMultiaddrs", "FindResource", "GetPeerCount"}
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			gatewayDecodeLog.note(readers[i%len(readers)], errGatewayResponseTooLarge)
		}(i)
	}
	wg.Wait()

	if len(h.lines) != len(readers) {
		t.Fatalf("100 concurrent drops on %d readers: log lines = %d, want %d: %q",
			len(readers), len(h.lines), len(readers), h.lines)
	}
	for _, r := range readers {
		n := 0
		for _, line := range h.lines {
			if strings.Contains(line, "KNIRVGATEWAY "+r+" ") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("reader %s: log lines = %d, want 1: %q", r, n, h.lines)
		}
	}

	h.now = time.Unix(1000, 0).Add(61 * time.Second)
	for _, r := range readers {
		gatewayDecodeLog.note(r, errGatewayResponseTooLarge)
	}
	if len(h.lines) != 2*len(readers) {
		t.Fatalf("after 61s: log lines = %d, want %d", len(h.lines), 2*len(readers))
	}
}
