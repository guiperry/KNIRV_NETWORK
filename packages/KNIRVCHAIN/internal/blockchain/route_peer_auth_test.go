package blockchain

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const peerTestToken = "peer-test-secret"

// testPeerHMAC is an independent reference implementation of the peer header,
// so the tests do not just call the code under test to build their inputs.
func testPeerHMAC(token string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func peerTestServer(bc *BlockchainStruct) *BlockchainServer {
	return &BlockchainServer{BlockchainPtr: bc}
}

// Test 1: /add_reflection requires the internal token when it is configured.
func TestPeerAuth_AddReflection_TokenGate(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, peerTestToken)
	bc := &BlockchainStruct{Reflections: map[string]bool{}}
	bcs := peerTestServer(bc)
	const addr = "http://peer.example:8080"

	post := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/add_reflection", strings.NewReader(`"`+addr+`"`))
		if token != "" {
			req.Header.Set(internalTokenHeader, token)
		}
		rec := httptest.NewRecorder()
		bcs.handleAddReflection(rec, req)
		return rec
	}

	if rec := post(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: got %d, want 401", rec.Code)
	}
	if rec := post("wrong-token"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: got %d, want 401", rec.Code)
	}
	if got := bc.reflectionsSnapshot(); len(got) != 0 {
		t.Fatalf("rejected add changed state: %v", got)
	}
	if rec := post(peerTestToken); rec.Code != http.StatusOK {
		t.Fatalf("valid token: got %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if !bc.reflectionsSnapshot()[addr] {
		t.Fatalf("valid add did not store %s", addr)
	}
}

// Test 3 (regression): with the token unset, behaviour is unchanged.
func TestPeerAuth_TokenUnset_BehaviourUnchanged(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc := &BlockchainStruct{Reflections: map[string]bool{}}
	bcs := peerTestServer(bc)

	req := httptest.NewRequest(http.MethodPost, "/add_reflection", strings.NewReader(`"http://open.example"`))
	rec := httptest.NewRecorder()
	bcs.handleAddReflection(rec, req)
	if rec.Code != http.StatusOK || !bc.reflectionsSnapshot()["http://open.example"] {
		t.Fatalf("unset token add: code %d, state %v", rec.Code, bc.reflectionsSnapshot())
	}

	// Block without a "block" field: same 400 as before the gate existed.
	req = httptest.NewRequest(http.MethodPost, "/block", strings.NewReader(`{"nope":1}`))
	rec = httptest.NewRecorder()
	bcs.handleReceiveBlock(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "missing 'block' field") {
		t.Fatalf("unset token block: code %d body %q", rec.Code, rec.Body.String())
	}

	// Empty transaction type: same 410 as before the gate existed.
	req = httptest.NewRequest(http.MethodPost, "/transaction", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	bcs.HandleReceiveTransaction(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("unset token transaction: got %d, want 410", rec.Code)
	}
}

// Test 2: /block and /transaction need a valid X-KNIRV-Peer-Auth HMAC over the
// raw body, verified before decoding.
func TestPeerAuth_Block_HMAC(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, peerTestToken)
	bcs := peerTestServer(&BlockchainStruct{})
	valid := []byte(`{"block":{}}`) // passes auth, then fails VerifyBlock -> 400

	cases := []struct {
		name string
		body []byte
		sig  string
		want int
	}{
		{"missing signature, garbage body is refused before decode", []byte(`not json`), "", http.StatusUnauthorized},
		{"missing signature", valid, "", http.StatusUnauthorized},
		{"malformed hex", valid, "zz-not-hex", http.StatusUnauthorized},
		{"signature over different bytes", []byte(`{"block":{ }}`), testPeerHMAC(peerTestToken, valid), http.StatusUnauthorized},
		{"wrong key", valid, testPeerHMAC("other-key", valid), http.StatusUnauthorized},
		{"correct signature proceeds to block logic", valid, testPeerHMAC(peerTestToken, valid), http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/block", bytes.NewReader(tc.body))
			if tc.sig != "" {
				req.Header.Set(peerAuthHeader, tc.sig)
			}
			rec := httptest.NewRecorder()
			bcs.handleReceiveBlock(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d (body %q)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestPeerAuth_Transaction_HMAC(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, peerTestToken)
	bcs := peerTestServer(&BlockchainStruct{})
	valid := []byte(`{}`) // passes auth, then Type=="" -> 410

	post := func(body []byte, sig string) int {
		req := httptest.NewRequest(http.MethodPost, "/transaction", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if sig != "" {
			req.Header.Set(peerAuthHeader, sig)
		}
		rec := httptest.NewRecorder()
		bcs.HandleReceiveTransaction(rec, req)
		return rec.Code
	}

	if c := post([]byte(`not json`), ""); c != http.StatusUnauthorized {
		t.Fatalf("unsigned garbage: got %d, want 401 (auth must precede decode)", c)
	}
	if c := post(valid, ""); c != http.StatusUnauthorized {
		t.Fatalf("unsigned: got %d, want 401", c)
	}
	if c := post(valid, testPeerHMAC("other-key", valid)); c != http.StatusUnauthorized {
		t.Fatalf("wrong key: got %d, want 401", c)
	}
	if c := post(valid, testPeerHMAC(peerTestToken, valid)); c != http.StatusGone {
		t.Fatalf("correct signature: got %d, want 410 (proceeds to tx logic)", c)
	}
}

// Test 7: oversize body is refused (413) before any state change.
func TestPeerAuth_OversizeTransactionBody_Refused(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bcs := peerTestServer(&BlockchainStruct{})
	big := bytes.Repeat([]byte("a"), int(maxPeerTxBodyBytes)+1)
	req := httptest.NewRequest(http.MethodPost, "/transaction", bytes.NewReader(big))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	bcs.HandleReceiveTransaction(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize body: got %d, want 413", rec.Code)
	}
}

// Oversize /block body is refused (413) before decode; uses the 64 MiB block cap.
func TestPeerAuth_OversizeBlockBody_Refused(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bcs := peerTestServer(&BlockchainStruct{})
	big := bytes.Repeat([]byte("a"), int(maxPeerBlockBodyBytes)+1)
	req := httptest.NewRequest(http.MethodPost, "/block", bytes.NewReader(big))
	rec := httptest.NewRecorder()
	bcs.handleReceiveBlock(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize block body: got %d, want 413", rec.Code)
	}
}

// Test 8 (F6): a block that VerifyBlock accepts but AddBlock rejects must not
// return 201.
func TestPeerAuth_FailedAddBlock_NotCreated(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc := createTestBlockchain(t)
	bcs := peerTestServer(bc)

	// BlockNumber 0 needs no reward tx, so VerifyBlock passes once mined; the
	// PrevHash does not match the tip, so AddBlock rejects it.
	blk := NewBlock([]byte("not-the-current-tip"), 0, 0)
	blk.ProposerAddress = "peer"
	blk.MineBlock()
	if !blk.VerifyBlock() {
		t.Fatalf("test setup: mined block does not verify")
	}
	body, err := json.Marshal(map[string]interface{}{"block": blk})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/block", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	bcs.handleReceiveBlock(rec, req)
	if rec.Code == http.StatusCreated {
		t.Fatalf("rejected block returned 201 (F6 regression)")
	}
	if rec.Code < 400 {
		t.Fatalf("rejected block returned %d, want a 4xx", rec.Code)
	}
}

// Test 5: outbound HTTP broadcasts carry X-KNIRV-Peer-Auth over the exact bytes sent.
func TestPeerAuth_OutboundBroadcast_SetsHeader(t *testing.T) {
	type seen struct {
		path string
		sig  string
		body []byte
	}
	var mu sync.Mutex
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, seen{path: r.URL.Path, sig: r.Header.Get(peerAuthHeader), body: body})
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	t.Run("token set", func(t *testing.T) {
		t.Setenv(internalAuthTokenEnv, peerTestToken)
		got = nil
		bc := &BlockchainStruct{Reflections: map[string]bool{srv.URL: true}}
		bc.BroadcastBlock(&Block{BlockNumber: 1})
		bc.BroadcastTransaction(&Transaction{TransactionHash: "h-1"})
		if len(got) != 2 {
			t.Fatalf("expected 2 outbound requests, got %d", len(got))
		}
		for _, s := range got {
			if s.sig == "" {
				t.Fatalf("%s: missing %s header", s.path, peerAuthHeader)
			}
			if want := testPeerHMAC(peerTestToken, s.body); !hmac.Equal([]byte(s.sig), []byte(want)) {
				t.Fatalf("%s: header %q does not match HMAC of sent body", s.path, s.sig)
			}
		}
	})

	t.Run("token unset", func(t *testing.T) {
		t.Setenv(internalAuthTokenEnv, "")
		got = nil
		bc := &BlockchainStruct{Reflections: map[string]bool{srv.URL: true}}
		bc.BroadcastBlock(&Block{BlockNumber: 1})
		if len(got) != 1 || got[0].sig != "" {
			t.Fatalf("token unset: expected one request without header, got %+v", got)
		}
	})
}

// Test 4 (F2): concurrent add and get on Reflections is race-clean. Run with -race.
func TestPeerAuth_Reflections_ConcurrentAddGet(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc := &BlockchainStruct{Reflections: map[string]bool{}}
	bcs := peerTestServer(bc)

	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(2)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				body := `"http://peer-` + string(rune('a'+w)) + `.example"`
				req := httptest.NewRequest(http.MethodPost, "/add_reflection", strings.NewReader(body))
				bcs.handleAddReflection(httptest.NewRecorder(), req)
			}
		}(w)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				rec := httptest.NewRecorder()
				bcs.handleGetReflections(rec, httptest.NewRequest(http.MethodGet, "/reflections", nil))
				_ = bc.reflectionsSnapshot()
			}
		}()
	}
	wg.Wait()
	if n := len(bc.reflectionsSnapshot()); n != 8 {
		t.Fatalf("expected 8 distinct reflections, got %d", n)
	}
}

// syncLogBuf is a goroutine-safe sink for capturing the log package output.
type syncLogBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncLogBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncLogBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// captureWarnLog routes the log package to a buffer and resets both warn-once
// classes, so each test sees the first WARN of its own class.
func captureWarnLog(t *testing.T) *syncLogBuf {
	t.Helper()
	buf := &syncLogBuf{}
	prev := log.Writer()
	log.SetOutput(buf)
	peerTokenUnsetWarnOnce = sync.Once{}
	mgmtTokenUnsetWarnOnce = sync.Once{}
	t.Cleanup(func() {
		log.SetOutput(prev)
		peerTokenUnsetWarnOnce = sync.Once{}
		mgmtTokenUnsetWarnOnce = sync.Once{}
	})
	return buf
}

const (
	peerUnsetWarnText = "accepts unauthenticated peer traffic"
	mgmtUnsetWarnText = "management route refused: internal auth token not configured"
)

// A peer route gets the peer text; a poaud management route gets the management
// text and never the peer text.
func TestWarnIfInternalTokenUnset_RouteAwareText(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	buf := captureWarnLog(t)

	warnIfInternalTokenUnset("block")
	if out := buf.String(); !strings.Contains(out, peerUnsetWarnText) || strings.Contains(out, mgmtUnsetWarnText) {
		t.Fatalf("peer route WARN text wrong: %q", out)
	}

	warnIfInternalTokenUnset("poaud/enable")
	out := buf.String()
	if !strings.Contains(out, mgmtUnsetWarnText) {
		t.Fatalf("management route did not get management WARN: %q", out)
	}
	if n := strings.Count(out, peerUnsetWarnText); n != 1 {
		t.Fatalf("peer WARN logged %d times after a management hit, want 1: %q", n, out)
	}
}

// Each class logs exactly once per process no matter how many routes or calls
// hit it; the management class is not silenced by the peer class or the reverse.
func TestWarnIfInternalTokenUnset_OncePerClass(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	buf := captureWarnLog(t)

	for _, r := range []string{"add_reflection", "block", "transaction", "block"} {
		warnIfInternalTokenUnset(r)
	}
	for _, r := range []string{"poaud/enable", "poaud/disable", "poaud/network-authors/add", "poaud/network-authors/remove", "poaud/enable"} {
		warnIfInternalTokenUnset(r)
	}
	out := buf.String()
	if n := strings.Count(out, peerUnsetWarnText); n != 1 {
		t.Fatalf("peer class logged %d times, want 1: %q", n, out)
	}
	if n := strings.Count(out, mgmtUnsetWarnText); n != 1 {
		t.Fatalf("management class logged %d times, want 1: %q", n, out)
	}
}

// With the token configured the warning is silent for every route kind, and the
// token value never reaches the log.
func TestWarnIfInternalTokenUnset_TokenSetIsSilent(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, peerTestToken)
	buf := captureWarnLog(t)

	warnIfInternalTokenUnset("block")
	warnIfInternalTokenUnset("poaud/enable")
	if out := buf.String(); out != "" {
		t.Fatalf("token set: expected no WARN output, got %q", out)
	}
}

// The unset management route is refused with 503 and logs the management WARN.
func TestInternalTokenRequired_UnsetRefusesAndWarnsManagement(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	buf := captureWarnLog(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/poaud/enable", nil)
	if !internalTokenRequired(rec, req, "poaud/enable") || rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unset management route: got %d, want refused with 503", rec.Code)
	}
	if !strings.Contains(buf.String(), mgmtUnsetWarnText) {
		t.Fatalf("missing management WARN: %q", buf.String())
	}
}

// The management class is exactly the "poaud/" prefix. A route that starts with
// the letters "poaud" but not the slash is a peer route and gets the peer text.
func TestWarnIfInternalTokenUnset_PrefixBoundary(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	buf := captureWarnLog(t)

	warnIfInternalTokenUnset("poaudx/enable")
	out := buf.String()
	if !strings.Contains(out, peerUnsetWarnText) || strings.Contains(out, mgmtUnsetWarnText) {
		t.Fatalf("poaudx/enable must classify as a peer route, got %q", out)
	}
}

// Deterministic warn-once: many calls per class still log one WARN per class.
// Resetting a sync.Once per call makes this fail with a count, not a crash.
func TestWarnIfInternalTokenUnset_WarnOnceAcrossManyCalls(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	buf := captureWarnLog(t)

	const n = 100
	for i := 0; i < n; i++ {
		warnIfInternalTokenUnset("block")
	}
	if out := buf.String(); strings.Count(out, peerUnsetWarnText) != 1 || strings.Contains(out, mgmtUnsetWarnText) {
		t.Fatalf("after %d peer calls: want exactly one peer WARN and no management WARN, got %q", n, out)
	}

	for i := 0; i < n; i++ {
		warnIfInternalTokenUnset("poaud/enable")
	}
	out := buf.String()
	if got := strings.Count(out, peerUnsetWarnText); got != 1 {
		t.Fatalf("peer class logged %d times across %d calls, want 1: %q", got, 2*n, out)
	}
	if got := strings.Count(out, mgmtUnsetWarnText); got != 1 {
		t.Fatalf("management class logged %d times across %d calls, want 1: %q", got, n, out)
	}
}
