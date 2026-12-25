package network

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
	"github.com/gorilla/mux"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"go.uber.org/zap"
)

// randSignerKey returns a synthetic secp256k1 scalar from crypto/rand (tests only; never logged).
func randSignerKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return k
}

// pubAndAddr returns the compressed public key and SDK address of key.
func pubAndAddr(t *testing.T, key []byte) ([]byte, string) {
	t.Helper()
	msg, err := knirvsigning.SignMessage(key, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion, Domain: errorCommitSigningDomain, Purpose: errorCommitSigningPurpose,
		ChainID: failClosedChainID, Nonce: "t303-pub", IssuedAtUnix: 1, ExpiresAtUnix: 2, Payload: []byte("{}"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return msg.PublicKey, msg.Address
}

// fakeBackend is a scripted Cortex signer fetch with a call counter.
type fakeBackend struct {
	mu      sync.Mutex
	active  map[string]string // id -> address
	down    bool
	fetched []string
}

func (b *fakeBackend) fetch(_ context.Context, id string) (CortexSignerRecord, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fetched = append(b.fetched, id)
	if b.down {
		return CortexSignerRecord{}, false, errors.New("connection refused")
	}
	a, ok := b.active[id]
	return CortexSignerRecord{Address: a}, ok, nil
}

func (b *fakeBackend) set(id, addr string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if addr == "" {
		delete(b.active, id)
	} else {
		b.active[id] = addr
	}
}

func (b *fakeBackend) calls() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.fetched)
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }
func newFakeClock() *fakeClock           { return &fakeClock{t: time.Unix(1_800_000_000, 0)} }
func (c *fakeClock) source(b *fakeBackend, cfg CortexSignerSourceConfig) *CortexSignerSource {
	s := NewCortexSignerSource(b.fetch, cfg)
	s.now = c.now
	return s
}

// cortexRouter serves the production commit route with static signers plus src.
func cortexRouter(t *testing.T, static signerAddressMap, src *CortexSignerSource) (http.Handler, *locator.LocatorSystem) {
	t.Helper()
	sys := locator.NewLocatorSystem("test-peer", nil)
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: sys}
	if static == nil {
		static = signerAddressMap{}
	}
	v := NewErrorCommitVerifier(signerAddressMap{}, failClosedChainID)
	if err := rpc.installCortexSignerSource(v, static, src, zap.NewNop()); err != nil {
		t.Fatalf("install: %v", err)
	}
	r := mux.NewRouter()
	handleLocatorRoute(r, zap.NewNop(), "/errors/commit", rpc.createErrorCommit, "POST")
	return r, sys
}

// cortexCommit signs a commit for signerID with key, with distinct content per n.
func cortexCommit(t *testing.T, key []byte, signerID string, n int) map[string]interface{} {
	t.Helper()
	errCtx := map[string]interface{}{"exit_code": float64(n)}
	desc := fmt.Sprintf("segfault %d", n)
	root, err := errorNodeCommitRoot(errorNodeCommitClaim{ErrorType: "crash", Description: desc, Context: errCtx, Severity: 1})
	if err != nil {
		t.Fatal(err)
	}
	commit := ErrorNodeCommit{SchemaVersion: ErrorNodeCommitSchema, ErrorType: "crash", Description: desc,
		Context: errCtx, Severity: 1, ErrorRoot: root, SignerID: signerID, SigningKeyID: signerID}
	payload, err := ErrorNodeCommitSigningPayload(commit)
	if err != nil {
		t.Fatal(err)
	}
	sig, _ := signCommitPayload(t, key, payload)
	return map[string]interface{}{"schema_version": ErrorNodeCommitSchema, "error_type": "crash", "description": desc,
		"context": errCtx, "severity": 1, "error_root": root, "signer_id": signerID, "signing_key_id": signerID, "signature": sig}
}

func postCortexCommit(t *testing.T, h http.Handler, body map[string]interface{}) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, h, "POST", "/graph/errors/commit", "", body)
}

// r2.2.7: 100 commits from one unknown signer cause 1 backend fetch in 60 s.
func TestUnknownSignerDoesNotFetchEachTime(t *testing.T) {
	clock, be := newFakeClock(), &fakeBackend{active: map[string]string{}}
	h, sys := cortexRouter(t, nil, clock.source(be, CortexSignerSourceConfig{}))
	key := randSignerKey(t)
	for i := 0; i < 100; i++ {
		if rec := postCortexCommit(t, h, cortexCommit(t, key, "cx-unknown", i)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("commit %d: %d %s, want 401", i, rec.Code, rec.Body.String())
		}
		clock.add(500 * time.Millisecond) // 100 commits over 50 s
	}
	if n := be.calls(); n != 1 {
		t.Fatalf("100 commits from one unknown signer made %d fetches, want 1", n)
	}
	clock.add(11 * time.Second) // past the 60 s negative TTL
	postCortexCommit(t, h, cortexCommit(t, key, "cx-unknown", 100))
	if n := be.calls(); n != 2 {
		t.Fatalf("after the negative TTL: %d fetches, want 2", n)
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("unknown signer stored %d nodes", n)
	}
}

// r2.2.7: an empty bucket means the commit is refused and nothing is written,
// even for a validly signed commit from an active Cortex.
func TestSignerLookupThrottledFailsClosed(t *testing.T) {
	clock, be := newFakeClock(), &fakeBackend{active: map[string]string{}}
	src := clock.source(be, CortexSignerSourceConfig{Burst: 2, Rate: 1})
	h, sys := cortexRouter(t, nil, src)
	key := randSignerKey(t)
	_, addr := pubAndAddr(t, key)
	be.set("cx-good", addr)
	postCortexCommit(t, h, cortexCommit(t, randSignerKey(t), "cx-a", 0))
	postCortexCommit(t, h, cortexCommit(t, randSignerKey(t), "cx-b", 0))
	rec := postCortexCommit(t, h, cortexCommit(t, key, "cx-good", 0))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "signer lookup throttled") {
		t.Fatalf("throttled lookup: %d %s, want 503 signer lookup throttled", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("throttled commit stored %d nodes", n)
	}
	if n := be.calls(); n != 2 {
		t.Fatalf("a throttled lookup fetched: %d fetches, want 2", n)
	}
	clock.add(time.Second) // one token refilled
	if rec := postCortexCommit(t, h, cortexCommit(t, key, "cx-good", 1)); rec.Code != http.StatusOK {
		t.Fatalf("after refill: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 1 {
		t.Fatalf("accepted commit stored %d nodes, want 1", n)
	}
}

// An active Cortex is accepted; after revocation it is refused at the next
// refresh (at most CortexSignerRefresh later), and a foreign key never passes.
func TestCortexSignerRevokedAtRefresh(t *testing.T) {
	clock, be := newFakeClock(), &fakeBackend{active: map[string]string{}}
	h, sys := cortexRouter(t, nil, clock.source(be, CortexSignerSourceConfig{}))
	key := randSignerKey(t)
	_, addr := pubAndAddr(t, key)
	be.set("cx-a", addr)
	if rec := postCortexCommit(t, h, cortexCommit(t, key, "cx-a", 0)); rec.Code != http.StatusOK {
		t.Fatalf("active cortex: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postCortexCommit(t, h, cortexCommit(t, randSignerKey(t), "cx-a", 1)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("foreign key for an active cortex: %d, want 401", rec.Code)
	}
	be.set("cx-a", "")
	clock.add(CortexSignerRefresh + time.Second)
	if rec := postCortexCommit(t, h, cortexCommit(t, key, "cx-a", 2)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked cortex after refresh: %d %s, want 401", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 1 {
		t.Fatalf("stored %d nodes, want only the pre-revoke commit", n)
	}
}

// The source unreachable with no valid entry (never fetched, or expired) is a
// refusal with a reason; nothing is written and the failure is not cached.
func TestCortexSignerUnreachableFailsClosed(t *testing.T) {
	clock, be := newFakeClock(), &fakeBackend{active: map[string]string{}}
	h, sys := cortexRouter(t, nil, clock.source(be, CortexSignerSourceConfig{}))
	key := randSignerKey(t)
	_, addr := pubAndAddr(t, key)
	be.set("cx-a", addr)
	be.down = true
	rec := postCortexCommit(t, h, cortexCommit(t, key, "cx-a", 0))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "unavailable") {
		t.Fatalf("unreachable, no entry: %d %s, want 503", rec.Code, rec.Body.String())
	}
	be.down = false
	if rec := postCortexCommit(t, h, cortexCommit(t, key, "cx-a", 1)); rec.Code != http.StatusOK {
		t.Fatalf("source back: %d %s, want 200 (a failure is not cached)", rec.Code, rec.Body.String())
	}
	be.down = true
	clock.add(CortexSignerRefresh + time.Second)
	if rec := postCortexCommit(t, h, cortexCommit(t, key, "cx-a", 2)); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unreachable, expired entry: %d %s, want 503 (no stale use)", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 1 {
		t.Fatalf("stored %d nodes, want 1", n)
	}
}

// A malformed or unverifiable commit never causes a fetch (r2.2.5 order).
func TestMalformedCommitCausesNoFetch(t *testing.T) {
	clock, be := newFakeClock(), &fakeBackend{active: map[string]string{}}
	h, _ := cortexRouter(t, nil, clock.source(be, CortexSignerSourceConfig{}))
	key := randSignerKey(t)
	placeholder := cortexCommit(t, key, "cx-x", 0)
	placeholder["signature"] = placeholder["error_root"]
	postCortexCommit(t, h, placeholder)
	tampered := cortexCommit(t, key, "cx-y", 0)
	tampered["description"] = "changed after signing"
	postCortexCommit(t, h, tampered)
	wrongRoot := cortexCommit(t, key, "cx-z", 0)
	wrongRoot["error_root"] = strings.Repeat("0", 64)
	postCortexCommit(t, h, wrongRoot)
	other := cortexCommit(t, key, "cx-w", 0)
	sig := cortexCommit(t, key, "cx-v", 7)["signature"] // valid signature over another payload
	other["signature"] = sig
	postCortexCommit(t, h, other)
	if n := be.calls(); n != 0 {
		t.Fatalf("malformed commits made %d fetches, want 0", n)
	}
}

// Static signers resolve first and never cause a fetch; an id in both sources
// is refused at load, and the store is degraded (every commit refused).
func TestStaticSignerFirstAndShadowingRefused(t *testing.T) {
	clock, be := newFakeClock(), &fakeBackend{active: map[string]string{}}
	svcKey := randSignerKey(t)
	_, svcAddr := pubAndAddr(t, svcKey)
	src := clock.source(be, CortexSignerSourceConfig{})
	h, sys := cortexRouter(t, signerAddressMap{"svc-ops": svcAddr}, src)
	loadFetches := be.calls()
	if rec := postCortexCommit(t, h, cortexCommit(t, svcKey, "svc-ops", 0)); rec.Code != http.StatusOK {
		t.Fatalf("static signer: %d %s", rec.Code, rec.Body.String())
	}
	if be.calls() != loadFetches {
		t.Fatal("a static signer caused a Cortex fetch")
	}
	if n := len(sys.GetAllErrorNodes()); n != 1 {
		t.Fatalf("stored %d, want 1", n)
	}
	// Shadowing: the backend also knows "svc-ops" as an active Cortex.
	_, cxAddr := pubAndAddr(t, randSignerKey(t))
	be2 := &fakeBackend{active: map[string]string{"svc-ops": cxAddr}}
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: locator.NewLocatorSystem("p", nil)}
	err := rpc.installCortexSignerSource(NewErrorCommitVerifier(signerAddressMap{}, failClosedChainID),
		signerAddressMap{"svc-ops": svcAddr}, clock.source(be2, CortexSignerSourceConfig{}), zap.NewNop())
	if err == nil || rpc.commitVerify != nil {
		t.Fatalf("shadowed signer_id loaded: err=%v installed=%v", err, rpc.commitVerify != nil)
	}
}

// The startup loader: env URL + static file installs the chain; a URL with no
// static file, a bad URL, a missing token or a shadowed id degrades the store.
func TestCortexSignerLoaderFromEnv(t *testing.T) {
	svcKey := randSignerKey(t)
	_, svcAddr := pubAndAddr(t, svcKey)
	path := filepath.Join(t.TempDir(), "signers.json")
	if err := os.WriteFile(path, []byte(trustStoreJSON("svc-ops", svcAddr)), 0o600); err != nil {
		t.Fatal(err)
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"cortex signer not found"}`, http.StatusNotFound)
	}))
	defer backend.Close()
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	ok := map[string]string{cortexSignersURLEnv: backend.URL, internalAuthTokenEnv: "t303-synthetic"}
	rpc := &RPCServer{logger: zap.NewNop()}
	rpc.loadErrorCommitTrustStoreOrDegrade(path, env(ok), zap.NewNop())
	if rpc.commitVerify == nil || rpc.commitVerifyErr != nil {
		t.Fatalf("configured source not installed: %v", rpc.commitVerifyErr)
	}
	for name, c := range map[string]struct {
		path string
		env  map[string]string
	}{
		"no static file": {"", ok},
		"bad url":        {path, map[string]string{cortexSignersURLEnv: "ftp://x", internalAuthTokenEnv: "t"}},
		"no token":       {path, map[string]string{cortexSignersURLEnv: backend.URL}},
	} {
		rpc := &RPCServer{logger: zap.NewNop()}
		rpc.loadErrorCommitTrustStoreOrDegrade(c.path, env(c.env), zap.NewNop())
		if rpc.commitVerify != nil || rpc.commitVerifyErr == nil {
			t.Fatalf("%s: store not degraded", name)
		}
	}
	plain := &RPCServer{logger: zap.NewNop()}
	plain.loadErrorCommitTrustStoreOrDegrade(path, env(nil), zap.NewNop())
	if plain.commitVerify == nil {
		t.Fatal("no URL: the static file alone must still load")
	}
}

// The HTTP fetch: token header, by-id path, address derived locally, and every
// non-200/404 or mismatched answer is an error (never "found").
func TestHTTPCortexSignerFetch(t *testing.T) {
	key := randSignerKey(t)
	pub, addr := pubAndAddr(t, key)
	answer := func(id, status, alg, pubHex string) string {
		b, _ := json.Marshal(map[string]string{"cortex_id": id, "status": status, "public_key_alg": alg, "public_key": pubHex})
		return string(b)
	}
	var gotPath, gotToken string
	reply := map[string]struct {
		code int
		body string
	}{
		"cx-ok":      {200, answer("cx-ok", "active", "secp256k1", hex.EncodeToString(pub))},
		"cx-alias":   {200, answer("cx-other", "active", "secp256k1", hex.EncodeToString(pub))},
		"cx-revoked": {200, answer("cx-revoked", "revoked", "secp256k1", hex.EncodeToString(pub))},
		"cx-mldsa":   {200, answer("cx-mldsa", "active", "ml-dsa-65", hex.EncodeToString(pub))},
		"cx-badkey":  {200, answer("cx-badkey", "active", "secp256k1", hex.EncodeToString(pub[1:]))},
		"cx-500":     {500, "boom"},
		"cx-404":     {404, `{"error":"cortex signer not found"}`},
		"cx-big":     {200, answer("cx-big", "active", "secp256k1", hex.EncodeToString(pub)) + strings.Repeat(" ", cortexSignerMaxBody+10)},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotToken = r.URL.EscapedPath(), r.Header.Get(internalAuthHeaderKey)
		id := strings.TrimPrefix(r.URL.Path, "/internal/cortex-signers/")
		rep := reply[id]
		w.WriteHeader(rep.code)
		_, _ = w.Write([]byte(rep.body))
	}))
	defer srv.Close()
	fetch, err := NewHTTPCortexSignerFetch(srv.URL+"/", "t303-synthetic", nil)
	if err != nil {
		t.Fatal(err)
	}
	rec, found, err := fetch(context.Background(), "cx-ok")
	if err != nil || !found || rec.Address != addr {
		t.Fatalf("cx-ok: %+v %v %v, want %q", rec, found, err, addr)
	}
	if gotPath != "/internal/cortex-signers/cx-ok" || gotToken != "t303-synthetic" {
		t.Fatalf("request path %q token %q", gotPath, gotToken)
	}
	if _, found, err := fetch(context.Background(), "cx-404"); err != nil || found {
		t.Fatalf("cx-404: found=%v err=%v, want not found", found, err)
	}
	for _, id := range []string{"cx-alias", "cx-mldsa", "cx-badkey", "cx-500", "cx-big"} {
		if rec, found, err := fetch(context.Background(), id); err == nil || found || rec.Address != "" {
			t.Fatalf("%s: %+v found=%v err=%v, want an error", id, rec, found, err)
		}
	}
	// OQ-518 / OQ-1058 (F2): an undated revoked key stays public, marked revoked with RevokedAt 0.
	if rec, found, err := fetch(context.Background(), "cx-revoked"); err != nil || !found || !rec.Revoked || rec.RevokedAt != 0 {
		t.Fatalf("cx-revoked: %+v found=%v err=%v, want found, revoked, undated", rec, found, err)
	}
	for _, bad := range []string{"", "ftp://h", "http://"} {
		if _, err := NewHTTPCortexSignerFetch(bad, "t", nil); err == nil {
			t.Fatalf("url %q accepted", bad)
		}
	}
	if _, err := NewHTTPCortexSignerFetch(srv.URL, " ", nil); err == nil {
		t.Fatal("empty token accepted")
	}
}

// Config can only tighten: looser values are clamped to the defaults.
func TestCortexSignerConfigOnlyTightens(t *testing.T) {
	s := NewCortexSignerSource(nil, CortexSignerSourceConfig{Refresh: time.Hour, NegativeTTL: time.Second, Rate: 1000, Burst: 1000})
	if s.refresh != CortexSignerRefresh || s.negativeTTL != CortexSignerNegativeTTL || s.rate != CortexSignerLookupRate || s.burst != CortexSignerLookupBurst {
		t.Fatalf("loose config not clamped: %v %v %v %v", s.refresh, s.negativeTTL, s.rate, s.burst)
	}
	tight := NewCortexSignerSource(nil, CortexSignerSourceConfig{Refresh: 10 * time.Second, NegativeTTL: 5 * time.Minute, Rate: 2, Burst: 3})
	if tight.refresh != 10*time.Second || tight.negativeTTL != 5*time.Minute || tight.rate != 2 || tight.burst != 3 {
		t.Fatal("tighter config not kept")
	}
	if _, err := s.LookupErrorCommitSigner("cx-a"); !errors.Is(err, ErrSignerSourceUnavailable) {
		t.Fatalf("nil fetch: %v, want unavailable", err)
	}
	src := NewCortexSignerSource((&fakeBackend{active: map[string]string{}}).fetch, CortexSignerSourceConfig{})
	for _, id := range []string{"", " cx", "a/b", "a?b", strings.Repeat("x", cortexSignerMaxIDLen+1)} {
		if _, err := src.LookupErrorCommitSigner(id); !errors.Is(err, ErrSignerNotRegistered) {
			t.Fatalf("id %q: %v", id, err)
		}
	}
	if src.Fetches() != 0 {
		t.Fatal("a malformed id was fetched")
	}
}

// V T303 R1: a redirect is never followed, so the internal token never reaches
// another server; the 3xx is "unavailable", never "found". A caller's client is
// not changed.
func TestCortexSignerFetchNoRedirectNoTokenLeak(t *testing.T) {
	key := randSignerKey(t)
	pub, _ := pubAndAddr(t, key)
	var mu sync.Mutex
	leaked, hits := false, 0
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		if r.Header.Get(internalAuthHeaderKey) != "" {
			leaked = true
		}
		mu.Unlock()
		b, _ := json.Marshal(map[string]string{"cortex_id": "cx-r", "status": "active", "public_key_alg": "secp256k1", "public_key": hex.EncodeToString(pub)})
		_, _ = w.Write(b)
	}))
	defer other.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer first.Close()
	mine := &http.Client{Timeout: time.Second}
	for name, client := range map[string]*http.Client{"default": nil, "caller": mine} {
		fetch, err := NewHTTPCortexSignerFetch(first.URL, "t303-synthetic", client)
		if err != nil {
			t.Fatal(err)
		}
		src := NewCortexSignerSource(fetch, CortexSignerSourceConfig{})
		if _, err := src.LookupErrorCommitSigner("cx-r"); !errors.Is(err, ErrSignerSourceUnavailable) {
			t.Fatalf("%s client: redirected lookup = %v, want unavailable", name, err)
		}
		if src.Fetches() != 1 {
			t.Fatalf("%s client: %d fetches, want 1", name, src.Fetches())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if leaked || hits != 0 {
		t.Fatalf("redirect followed: hits=%d token_leaked=%v", hits, leaked)
	}
	if mine.CheckRedirect != nil {
		t.Fatal("the caller's client was changed")
	}
}
