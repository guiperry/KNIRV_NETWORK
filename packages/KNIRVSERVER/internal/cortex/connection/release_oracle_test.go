package connection

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const oracleTestToken = "tok-SECRET-123"

// fakeOracle mimics routes/spend_hold.go handleSpendClose: token gate, 200 on the
// first close of a hold, 409 "already settled" on a repeat, 404 for an unknown hold.
type fakeOracle struct {
	mu       sync.Mutex
	srv      *httptest.Server
	settled  map[string]bool
	known    map[string]bool
	closes   int // successful first closes
	requests int
	failNext int    // answer the next N requests with 500 BEFORE closing
	lostNext int    // close, but answer 500 (a lost reply)
	echoTok  bool   // put the token in error bodies (to test scrubbing)
	lastTok  string // token header of the last request
	lastBody string
}

func newFakeOracle(t *testing.T, holds ...string) *fakeOracle {
	t.Helper()
	f := &fakeOracle{settled: map[string]bool{}, known: map[string]bool{}}
	for _, h := range holds {
		f.known[h] = true
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests++
		f.lastTok = r.Header.Get(internalTokenHeader)
		b, _ := io.ReadAll(r.Body)
		f.lastBody = string(b)
		if r.Method != http.MethodPost || r.URL.Path != "/oracle/v3/spend/close" {
			http.Error(w, "nope", http.StatusNotFound)
			return
		}
		if r.Header.Get(internalTokenHeader) != oracleTestToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if f.failNext > 0 {
			f.failNext--
			msg := "boom"
			if f.echoTok {
				msg = "boom token=" + oracleTestToken
			}
			http.Error(w, msg, http.StatusInternalServerError)
			return
		}
		var hold string
		if i := strings.Index(f.lastBody, `"hold_id":"`); i >= 0 {
			rest := f.lastBody[i+len(`"hold_id":"`):]
			hold = rest[:strings.Index(rest, `"`)]
		}
		switch {
		case !f.known[hold]:
			http.Error(w, "Spend close failed: spend close: spend hold unknown ("+hold+")", http.StatusNotFound)
		case f.settled[hold]:
			http.Error(w, "Spend close failed: spend close: spend hold already settled", http.StatusConflict)
		default:
			f.settled[hold] = true
			f.closes++
			if f.lostNext > 0 {
				f.lostNext--
				http.Error(w, "lost", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"settled","hold_id":"` + hold + `"}`))
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// Accessors take the fake's lock: the handler runs on the server's goroutines.
func (f *fakeOracle) set(fn func()) { f.mu.Lock(); defer f.mu.Unlock(); fn() }
func (f *fakeOracle) nCloses() int  { f.mu.Lock(); defer f.mu.Unlock(); return f.closes }
func (f *fakeOracle) nRequests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}
func (f *fakeOracle) tok() string     { f.mu.Lock(); defer f.mu.Unlock(); return f.lastTok }
func (f *fakeOracle) bodyStr() string { f.mu.Lock(); defer f.mu.Unlock(); return f.lastBody }

func newReleaser(t *testing.T, f *fakeOracle) *OracleReleaser {
	t.Helper()
	o, err := NewOracleReleaser(OracleConfig{BaseURL: f.srv.URL, Token: oracleTestToken, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("NewOracleReleaser: %v", err)
	}
	return o
}

func TestOracleReleaserClosesHoldOnce(t *testing.T) {
	f := newFakeOracle(t, "hold-1")
	o := newReleaser(t, f)
	if err := o.ReleaseHold("conn-1", "hold-1"); err != nil {
		t.Fatal(err)
	}
	if f.nCloses() != 1 || f.tok() != oracleTestToken || !strings.Contains(f.bodyStr(), `"hold_id":"hold-1"`) {
		t.Fatalf("closes=%d token=%q body=%q", f.nCloses(), f.tok(), f.bodyStr())
	}
	// Idempotent: the Oracle answers 409 already settled; that is success, not a second close.
	if err := o.ReleaseHold("conn-1", "hold-1"); err != nil {
		t.Fatalf("repeat close: %v", err)
	}
	if f.nCloses() != 1 {
		t.Fatalf("closes=%d, want 1", f.nCloses())
	}
}

func TestOracleReleaserNoHoldIsNoOp(t *testing.T) {
	f := newFakeOracle(t)
	o := newReleaser(t, f)
	if err := o.ReleaseHold("conn-1", ""); err != nil {
		t.Fatal(err)
	}
	if err := o.ReleaseAllowance("conn-1"); err != nil {
		t.Fatal(err)
	}
	if f.nRequests() != 0 {
		t.Fatalf("a no-hold disconnect sent %d requests", f.nRequests())
	}
}

func TestOracleReleaserErrorsAreReportedForRetry(t *testing.T) {
	f := newFakeOracle(t, "hold-1")
	o := newReleaser(t, f)
	for name, tc := range map[string]struct {
		hold string
		prep func()
	}{
		"unknown hold is not success": {"hold-zzz", func() {}},
		"server error":                {"hold-1", func() { f.set(func() { f.failNext = 1 }) }},
	} {
		tc.prep()
		err := o.ReleaseHold("conn-1", tc.hold)
		if !errors.Is(err, ErrOracleClose) {
			t.Fatalf("%s: got %v, want ErrOracleClose", name, err)
		}
	}
	// A wrong token (401) is an error.
	bad, _ := NewOracleReleaser(OracleConfig{BaseURL: f.srv.URL, Token: "wrong", Timeout: time.Second})
	if err := bad.ReleaseHold("conn-1", "hold-1"); !errors.Is(err, ErrOracleClose) || !strings.Contains(err.Error(), "401") {
		t.Fatalf("wrong token: %v", err)
	}
	if f.nCloses() != 0 {
		t.Fatalf("a failed call closed a hold: %d", f.nCloses())
	}
}

// Only a 409 that says "already settled" is success. A 409 for any other cause
// (exhausted, capture conflict, receipt reuse) or with no body must stay an error,
// or the adapter would report a release it cannot prove.
func TestOracleReleaserOnly409AlreadySettledIsSuccess(t *testing.T) {
	cases := map[string]string{
		"exhausted":       "Spend close failed: spend close: spend hold exhausted",
		"capture":         "Spend capture failed: spend capture conflict",
		"receipt":         "receipt id is already bound to another call",
		"empty body":      "",
		"settled in json": `{"error":"settled"}`,
	}
	for name, msg := range cases {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(msg))
		}))
		o, err := NewOracleReleaser(OracleConfig{BaseURL: srv.URL, Token: oracleTestToken, Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if err := o.ReleaseHold("conn-1", "hold-1"); !errors.Is(err, ErrOracleClose) {
			t.Fatalf("409 %s: got %v, want ErrOracleClose", name, err)
		}
		if hits.Load() != 1 {
			t.Fatalf("409 %s: %d requests", name, hits.Load())
		}
		srv.Close()
	}
	// The one accepted 409 text, for contrast, is success.
	f := newFakeOracle(t, "hold-1")
	f.set(func() { f.settled["hold-1"] = true })
	if err := newReleaser(t, f).ReleaseHold("conn-1", "hold-1"); err != nil {
		t.Fatalf("409 already settled: %v", err)
	}
}

func TestOracleReleaserRetryAfterLostReplyClosesOnce(t *testing.T) {
	f := newFakeOracle(t, "hold-1")
	f.set(func() { f.lostNext = 1 }) // the close happens, the reply is lost
	o := newReleaser(t, f)
	if err := o.ReleaseHold("conn-1", "hold-1"); err == nil {
		t.Fatal("a lost reply was reported as success")
	}
	if err := o.ReleaseHold("conn-1", "hold-1"); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if f.nCloses() != 1 {
		t.Fatalf("closes=%d, want exactly 1", f.nCloses())
	}
}

func TestOracleReleaserNeverLeaksTheToken(t *testing.T) {
	f := newFakeOracle(t, "hold-1")
	f.set(func() { f.failNext, f.echoTok = 1, true })
	o := newReleaser(t, f)
	err := o.ReleaseHold("conn-1", "hold-1")
	if err == nil || strings.Contains(err.Error(), oracleTestToken) || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("error must redact the token: %v", err)
	}
	// A transport failure (server gone) leaks nothing either.
	f.srv.Close()
	err = o.ReleaseHold("conn-1", "hold-1")
	if err == nil || strings.Contains(err.Error(), oracleTestToken) {
		t.Fatalf("transport error: %v", err)
	}
}

func TestOracleReleaserDoesNotFollowRedirects(t *testing.T) {
	var hits int
	var mu sync.Mutex
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
	}))
	defer other.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/oracle/v3/spend/close", http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	o, err := NewOracleReleaser(OracleConfig{BaseURL: redir.URL, Token: oracleTestToken})
	if err != nil {
		t.Fatal(err)
	}
	if err := o.ReleaseHold("conn-1", "hold-1"); err == nil {
		t.Fatal("a redirect answer was reported as success")
	}
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("the redirect target was contacted %d times (the token header would have gone with it)", hits)
	}
}

func TestOracleReleaserTimeout(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer slow.Close()
	o, _ := NewOracleReleaser(OracleConfig{BaseURL: slow.URL, Token: oracleTestToken, Timeout: 100 * time.Millisecond})
	start := time.Now()
	if err := o.ReleaseHold("conn-1", "hold-1"); !errors.Is(err, ErrOracleClose) {
		t.Fatalf("timeout: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the request was not bounded by the timeout")
	}
}

func TestNewOracleReleaserFailsClosedOnConfig(t *testing.T) {
	bad := []OracleConfig{
		{BaseURL: "https://oracle.example", Token: ""},
		{BaseURL: "https://oracle.example", Token: "  "},
		{BaseURL: "", Token: "t"},
		{BaseURL: "http://oracle.example", Token: "t"}, // plain http to a remote host
		{BaseURL: "http://10.0.0.5:8080", Token: "t"},  // private, not loopback
		{BaseURL: "ftp://127.0.0.1", Token: "t"},       // wrong scheme
		{BaseURL: "https://user:pw@oracle.example", Token: "t"},
		{BaseURL: "https://oracle.example?x=1", Token: "t"},
		{BaseURL: "https://oracle.example#f", Token: "t"},
		{BaseURL: "oracle.example", Token: "t"},
	}
	for _, c := range bad {
		if _, err := NewOracleReleaser(c); !errors.Is(err, ErrOracleConfig) {
			t.Fatalf("%+v: got %v, want ErrOracleConfig", c, err)
		}
	}
	for _, u := range []string{"https://oracle.example", "https://oracle.example:8443/", "http://127.0.0.1:9", "http://localhost:9", "http://[::1]:9"} {
		if _, err := NewOracleReleaser(OracleConfig{BaseURL: u, Token: "t"}); err != nil {
			t.Fatalf("%s: %v", u, err)
		}
	}
	o, _ := NewOracleReleaser(OracleConfig{BaseURL: "https://oracle.example:8443/", Token: "t"})
	if o.closeURL != "https://oracle.example:8443/oracle/v3/spend/close" {
		t.Fatalf("closeURL = %q", o.closeURL)
	}
}

// End to end with Service: Disconnect names the hold, a failed close leaves the
// connection disconnected (Authorize refuses) and reports the error, the retry
// closes it once, and a further Disconnect does nothing.
func TestServiceDisconnectClosesHoldViaOracle(t *testing.T) {
	f := newFakeOracle(t, "hold-1")
	o := newReleaser(t, f)
	v := fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1"), "G2": grant("g2", "cortex-b", "stem-1")}
	s := prefixedService(t, NewMemoryStore(), v, o, "x")
	c, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1"), HoldID: "hold-1"}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	f.set(func() { f.failNext = 1 })
	if err := s.Disconnect(c.ConnectionID, testNow); err == nil || !errors.Is(err, ErrOracleClose) {
		t.Fatalf("a failed close must be reported: %v", err)
	}
	if err := s.Authorize(c.ConnectionID, "stem-1", testNow); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("after a failed close the connection must stay disconnected: %v", err)
	}
	if got, _ := s.Get(c.ConnectionID); got.AllowanceReleased || f.nCloses() != 0 {
		t.Fatalf("released=%v closes=%d after the failure", got.AllowanceReleased, f.nCloses())
	}
	if err := s.Disconnect(c.ConnectionID, testNow); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got, _ := s.Get(c.ConnectionID); !got.AllowanceReleased || f.nCloses() != 1 {
		t.Fatalf("released=%v closes=%d after the retry", got.AllowanceReleased, f.nCloses())
	}
	before := f.nRequests()
	if err := s.Disconnect(c.ConnectionID, testNow); err != nil || f.nRequests() != before {
		t.Fatalf("a third disconnect must send nothing: err=%v requests %d -> %d", err, before, f.nRequests())
	}
	// A connection bound without a hold disconnects with no Oracle call.
	plain, err := s.Bind(BindRequest{CortexID: "cortex-b", StemID: "stem-1", Grant: []byte("G2")}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	before = f.nRequests()
	if err := s.Disconnect(plain.ConnectionID, testNow); err != nil || f.nRequests() != before {
		t.Fatalf("no-hold disconnect: err=%v requests %d -> %d", err, before, f.nRequests())
	}
}
