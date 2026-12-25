package network

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/storage/storageerr"
	"github.com/gorilla/mux"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"go.uber.org/zap"
)

// T-241 U1: visibility change routes and the production verifier wiring.

const visTestToken = "vis-synthetic-internal-token"

// acceptGoodVisibility accepts the literal signature "good" from cortex-a.
func acceptGoodVisibility(signer string, _ []byte, sig string) error {
	if signer != "cortex-a" || sig != "good" {
		return errors.New("test verifier: signature does not verify")
	}
	return nil
}

// visChangeRouter serves only the visibility routes over one locator.
func visChangeRouter(t *testing.T) (http.Handler, *locator.LocatorSystem) {
	t.Helper()
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", visTestToken)
	sys := locator.NewLocatorSystem("test-peer", nil)
	sys.SetVisibilityVerifier(acceptGoodVisibility)
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: sys}
	r := mux.NewRouter()
	rpc.registerErrorVisibilityRoutes(r)
	return r, sys
}

func visSubmit(t *testing.T, sys *locator.LocatorSystem, owner string, vis locator.Visibility) string {
	t.Helper()
	res, err := sys.SubmitErrorNode(locator.ErrorSubmission{ErrorType: "crash", Description: "vis rpc " + owner + string(vis), Severity: 1, Owner: owner, Visibility: vis})
	if err != nil {
		t.Fatal(err)
	}
	return res.Node.Id
}

func visDo(t *testing.T, h http.Handler, method, path string, body any, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rd *strings.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = strings.NewReader(string(raw))
	} else {
		rd = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rd)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func ownerHdr(owner string) map[string]string {
	return map[string]string{"X-KNIRV-Internal-Token": visTestToken, ownerCortexHeader: owner}
}

func visHistory(t *testing.T, h http.Handler, id, owner string) locator.VisibilityHistory {
	t.Helper()
	rec := visDo(t, h, "GET", "/graph/errors/"+id+"/visibility", nil, ownerHdr(owner))
	if rec.Code != http.StatusOK {
		t.Fatalf("owner history: %d %s", rec.Code, rec.Body.String())
	}
	var hist locator.VisibilityHistory
	if err := json.Unmarshal(rec.Body.Bytes(), &hist); err != nil {
		t.Fatal(err)
	}
	return hist
}

const notFoundBody = `{"error":"not_found","message":"error node not found"}`

// v2.4: the refusal is 409 public_permanent with the exact text; a non-owner gets 404.
func TestRPCPublicPermanent409(t *testing.T) {
	h, sys := visChangeRouter(t)
	id := visSubmit(t, sys, "cortex-a", locator.VisibilityPublic)
	body := map[string]any{"seq": 1, "from": "public", "to": "private", "signer": "cortex-a", "signature": "good"}
	rec := visDo(t, h, "POST", "/graph/errors/"+id+"/visibility", body, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("public->private: %d %s, want 409", rec.Code, rec.Body.String())
	}
	var got map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["error"] != "public_permanent" || got["message"] != publicPermanentMessage {
		t.Fatalf("refusal body = %v", got)
	}
	if publicPermanentMessage != "This error node is public. Public is permanent: it cannot be made private again, and copies already made cannot be recalled." {
		t.Fatal("refusal text differs from design v2.2")
	}
	body["signer"] = "cortex-b"
	rec = visDo(t, h, "POST", "/graph/errors/"+id+"/visibility", body, nil)
	if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != notFoundBody {
		t.Fatalf("non-owner: %d %s, want 404 not_found", rec.Code, rec.Body.String())
	}
	rec = visDo(t, h, "POST", "/graph/errors/no-such-node/visibility", body, nil)
	if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != notFoundBody {
		t.Fatalf("missing node: %d %s, want the same 404", rec.Code, rec.Body.String())
	}
}

// The owner reads the history, signs a publish naming its tip, and the node turns public.
func TestRPCVisibilityPublishFlow(t *testing.T) {
	h, sys := visChangeRouter(t)
	id := visSubmit(t, sys, "cortex-a", "")
	hist := visHistory(t, h, id, "cortex-a")
	if hist.Visibility != locator.VisibilityPrivate || hist.NextSeq != 1 || hist.TipHash == "" {
		t.Fatalf("history: %+v", hist)
	}
	body := map[string]any{"seq": hist.NextSeq, "from": "private", "to": "public", "signer": "cortex-a",
		"prev_hash": hist.TipHash, "ack": "public-is-permanent", "signature": "good"}
	noAck := map[string]any{}
	for k, v := range body {
		noAck[k] = v
	}
	delete(noAck, "ack")
	if rec := visDo(t, h, "POST", "/graph/errors/"+id+"/visibility", noAck, nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "publish_needs_ack") {
		t.Fatalf("publish without ack: %d %s, want 400 publish_needs_ack", rec.Code, rec.Body.String())
	}
	rec := visDo(t, h, "POST", "/graph/errors/"+id+"/visibility", body, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"visibility":"public"`) {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body.String())
	}
	if vis, _, _, _ := sys.ErrorNodeVisibility(id); vis != locator.VisibilityPublic {
		t.Fatalf("after publish: %s", vis)
	}
	if rec := visDo(t, h, "POST", "/graph/errors/"+id+"/visibility", body, nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"stale"`) {
		t.Fatalf("replayed publish: %d %s, want 409 stale", rec.Code, rec.Body.String())
	}
	body["extra"] = 1
	if rec := visDo(t, h, "POST", "/graph/errors/"+id+"/visibility", body, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d, want 400", rec.Code)
	}
}

// Writes carry no internal-token shortcut: the token and the owner header grant nothing.
func TestRPCVisibilityNoTokenShortcut(t *testing.T) {
	h, sys := visChangeRouter(t)
	id := visSubmit(t, sys, "cortex-a", "")
	hist := visHistory(t, h, id, "cortex-a")
	body := map[string]any{"seq": hist.NextSeq, "from": "private", "to": "public", "signer": "cortex-a",
		"prev_hash": hist.TipHash, "ack": "public-is-permanent", "signature": "internal-caller"}
	rec := visDo(t, h, "POST", "/graph/errors/"+id+"/visibility", body, ownerHdr("cortex-a"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("token + owner header + bad signature: %d %s, want 401", rec.Code, rec.Body.String())
	}
	if vis, _, _, _ := sys.ErrorNodeVisibility(id); vis != locator.VisibilityPrivate {
		t.Fatalf("visibility changed by an internal caller: %s", vis)
	}
}

// GET is owner-only; every other caller gets the same 404, the retired label included.
func TestRPCVisibilityHistoryOwnerOnly(t *testing.T) {
	h, sys := visChangeRouter(t)
	id := visSubmit(t, sys, "cortex-a", "")
	legacy := visSubmit(t, sys, legacyCLISignerLabel, "")
	cases := []struct {
		name string
		path string
		hdr  map[string]string
	}{
		{"no token", "/graph/errors/" + id + "/visibility", map[string]string{ownerCortexHeader: "cortex-a"}},
		{"wrong token", "/graph/errors/" + id + "/visibility", map[string]string{"X-KNIRV-Internal-Token": "nope", ownerCortexHeader: "cortex-a"}},
		{"other owner", "/graph/errors/" + id + "/visibility", ownerHdr("cortex-b")},
		{"no owner header", "/graph/errors/" + id + "/visibility", map[string]string{"X-KNIRV-Internal-Token": visTestToken}},
		{"retired knirv-cli label", "/graph/errors/" + legacy + "/visibility", ownerHdr(legacyCLISignerLabel)},
		{"missing node", "/graph/errors/no-such-node/visibility", ownerHdr("cortex-a")},
	}
	for _, c := range cases {
		rec := visDo(t, h, "GET", c.path, nil, c.hdr)
		if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != notFoundBody {
			t.Fatalf("%s: %d %s, want the same 404", c.name, rec.Code, rec.Body.String())
		}
	}
}

// randomTestKey is a synthetic secp256k1 scalar from crypto/rand.
func randomTestKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	k[0] &= 0x7f // stay below the curve order
	k[31] |= 1   // never zero
	return k
}

// signVisibilityForTest signs a v2 visibility payload as an SDK canonical message.
func signVisibilityForTest(t *testing.T, key []byte, purpose string, payload []byte, issued time.Time) (string, string) {
	t.Helper()
	return signErrorCommitForTest(t, key, errorCommitSigningDomain, purpose, payload, issued, issued.Add(5*time.Minute))
}

// The production verifier: SDK canonical signature, the visibility purpose, the
// registered key; history is judged at the issue time.
func TestVisibilityVerifierRealSignature(t *testing.T) {
	key := randomTestKey(t)
	payload, _ := locator.VisibilityChangePayload("n1", 1, locator.VisibilityPrivate, locator.VisibilityPublic, "cortex-a", "h0", locator.PublishAck)
	now := time.Now()
	sig, addr := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, payload, now)
	v := NewErrorCommitVerifier(fixedSignerResolver{"cortex-a": addr}, testErrorCommitChainID)
	if err := v.VerifyVisibilityChange("cortex-a", payload, sig); err != nil {
		t.Fatalf("registered signer, fresh signature: %v", err)
	}
	if err := v.VerifyVisibilityChange("cortex-b", payload, sig); err == nil {
		t.Fatal("unregistered signer accepted")
	}
	other, _ := locator.VisibilityChangePayload("n1", 1, locator.VisibilityPrivate, locator.VisibilityPublic, "cortex-a", "h0", "")
	if err := v.VerifyVisibilityChange("cortex-a", other, sig); err == nil {
		t.Fatal("signature accepted for a payload without the ack")
	}
	commitSig, _ := signVisibilityForTest(t, key, errorCommitSigningPurpose, payload, now)
	if err := v.VerifyVisibilityChange("cortex-a", payload, commitSig); err == nil {
		t.Fatal("an error-commit purpose signature accepted as a visibility change")
	}
	foreign, _ := signVisibilityForTest(t, randomTestKey(t), errorVisibilitySigningPurpose, payload, now)
	if err := v.VerifyVisibilityChange("cortex-a", payload, foreign); err == nil {
		t.Fatal("a foreign key accepted for cortex-a")
	}
	old, _ := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, payload, now.Add(-48*time.Hour))
	if err := v.VerifyVisibilityChange("cortex-a", payload, old); err == nil {
		t.Fatal("an expired signature accepted for a new change")
	}
	if _, err := v.VerifyVisibilityHistory("cortex-a", payload, old); err != nil {
		t.Fatalf("stored entry with an old signature refused on reload: %v", err)
	}
	if _, err := v.VerifyVisibilityHistory("cortex-a", other, old); err == nil {
		t.Fatal("history check accepted a payload the signature does not cover")
	}
}

// unavailableResolver is a Cortex-source-like resolver that cannot answer now.
type unavailableResolver struct{ err error }

func (r unavailableResolver) ResolveErrorCommitSigner(string) (string, bool) { return "", false }
func (r unavailableResolver) LookupErrorCommitSigner(string) (string, error) {
	return "", r.err
}

// An unreachable or throttled signer source is "unavailable now", never "unsigned".
func TestVisibilityVerifierSourceDownIsUnavailable(t *testing.T) {
	key := randomTestKey(t)
	payload, _ := locator.VisibilityChangePayload("n1", 1, locator.VisibilityPrivate, locator.VisibilityPublic, "cortex-a", "h0", locator.PublishAck)
	sig, _ := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, payload, time.Now())
	for _, e := range []error{ErrSignerSourceUnavailable, ErrSignerLookupThrottled} {
		v := NewErrorCommitVerifier(unavailableResolver{fmt.Errorf("wrapped: %w", e)}, testErrorCommitChainID)
		for name, f := range map[string]func(string, []byte, string) error{"change": v.VerifyVisibilityChange, "history": func(signerID string, payload []byte, signature string) error {
			_, err := v.VerifyVisibilityHistory(signerID, payload, signature)
			return err
		}} {
			if err := f("cortex-a", payload, sig); !errors.Is(err, locator.ErrVisibilityVerifyUnavailable) {
				t.Fatalf("%s with %v: err=%v, want ErrVisibilityVerifyUnavailable", name, e, err)
			}
		}
	}
	v := NewErrorCommitVerifier(unavailableResolver{ErrSignerNotRegistered}, testErrorCommitChainID)
	if err := v.VerifyVisibilityChange("cortex-a", payload, sig); err == nil || errors.Is(err, locator.ErrVisibilityVerifyUnavailable) {
		t.Fatalf("not registered: err=%v, want a refusal that is not 'unavailable'", err)
	}
}

// The trust-store loader installs the visibility verifiers too: before it, a
// change fails closed (no verifier); after it, a real signed publish lands.
func TestTrustStoreInstallsVisibilityVerifier(t *testing.T) {
	key := randomTestKey(t)
	_, addr := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, []byte("probe"), time.Now())
	dir := t.TempDir()
	path := dir + "/signers.json"
	file := fmt.Sprintf(`{"schema_version":%q,"chain_id":%q,"signers":[{"signer_id":"cortex-a","address":%q}]}`, ErrorCommitSignersSchema, testErrorCommitChainID, addr)
	t.Setenv("KNIRV_CORTEX_SIGNERS_URL", "")
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	sys := locator.NewLocatorSystem("test-peer", nil)
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: sys}
	id := visSubmit(t, sys, "cortex-a", "")
	hist, err := sys.ErrorNodeVisibilityHistory(id, "cortex-a")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := locator.VisibilityChangePayload(id, hist.NextSeq, locator.VisibilityPrivate, locator.VisibilityPublic, "cortex-a", hist.TipHash, locator.PublishAck)
	sig, _ := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, payload, time.Now())
	req := locator.VisibilityChangeRequest{Seq: hist.NextSeq, From: locator.VisibilityPrivate, To: locator.VisibilityPublic,
		Signer: "cortex-a", PrevHash: hist.TipHash, Ack: locator.PublishAck, Signature: sig}
	if _, err := sys.ChangeErrorNodeVisibility(id, req, time.Now()); !errors.Is(err, locator.ErrVisibilityNoVerifier) {
		t.Fatalf("before the trust store loads: err=%v, want ErrVisibilityNoVerifier", err)
	}
	rpc.LoadErrorCommitTrustStoreOrDegrade(path, zap.NewNop())
	if vis, err := sys.ChangeErrorNodeVisibility(id, req, time.Now()); err != nil || vis != locator.VisibilityPublic {
		t.Fatalf("after the trust store loads: vis=%s err=%v, want public", vis, err)
	}
}

// visMemKV is an in-memory error-node store for the reload tests.
type visMemKV struct {
	mu   sync.Mutex
	rows map[string][]byte
}

func (k *visMemKV) Put(key, value []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.rows[string(key)] = append([]byte(nil), value...)
	return nil
}

func (k *visMemKV) Get(key []byte) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.rows[string(key)]
	if !ok {
		return nil, storageerr.ErrNotFound
	}
	return append([]byte(nil), v...), nil
}

func (k *visMemKV) ScanPrefix(prefix []byte) (map[string][]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := map[string][]byte{}
	for key, v := range k.rows {
		if strings.HasPrefix(key, string(prefix)) {
			out[key] = append([]byte(nil), v...)
		}
	}
	return out, nil
}

// toggleLookupResolver is a Cortex-source-like resolver whose answer for
// cortex-a switches between "not registered" (404) and the registered address.
type toggleLookupResolver struct {
	mu         sync.Mutex
	id         string // the one registered id; "" means cortex-a
	addr       string
	registered bool
}

func (r *toggleLookupResolver) set(registered bool) {
	r.mu.Lock()
	r.registered = registered
	r.mu.Unlock()
}

func (r *toggleLookupResolver) ResolveErrorCommitSigner(string) (string, bool) { return "", false }
func (r *toggleLookupResolver) LookupErrorCommitSigner(id string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	want := r.id
	if want == "" {
		want = "cortex-a"
	}
	if id != want || !r.registered {
		return "", ErrSignerNotRegistered
	}
	return r.addr, nil
}

// T304 V R1: "signer not registered" (a revoked owner, or a backend route that
// answers 404 for every id) is not tampering. With real SDK signatures and the
// production install path, a published node whose owner key is not registered
// on reload reads private for that read, is not cached as a broken chain, the
// routes answer 503 owner_key_not_registered (not chain_broken), and the node
// reads public again once the key is registered. The static trust store's
// "absent entry" is classified the same way; a wrong key is still a bad
// signature.
func TestVisibilityOwnerNotRegisteredIsNotTampering(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", visTestToken)
	key := randomTestKey(t)
	_, addr := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, []byte("probe"), time.Now())
	res := &toggleLookupResolver{addr: addr, registered: true}
	kv := &visMemKV{rows: map[string][]byte{}}

	sys := locator.NewLocatorSystem("test-peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	(&RPCServer{logger: zap.NewNop(), nrvSystem: sys}).installErrorCommitVerifier(NewErrorCommitVerifier(res, testErrorCommitChainID))
	id := visSubmit(t, sys, "cortex-a", locator.VisibilityPrivate)
	hist, err := sys.ErrorNodeVisibilityHistory(id, "cortex-a")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := locator.VisibilityChangePayload(id, hist.NextSeq, locator.VisibilityPrivate, locator.VisibilityPublic, "cortex-a", hist.TipHash, locator.PublishAck)
	sig, _ := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, payload, time.Now())
	if _, err := sys.ChangeErrorNodeVisibility(id, locator.VisibilityChangeRequest{
		Seq: hist.NextSeq, From: locator.VisibilityPrivate, To: locator.VisibilityPublic, Signer: "cortex-a",
		PrevHash: hist.TipHash, Ack: locator.PublishAck, Signature: sig,
	}, time.Now()); err != nil {
		t.Fatalf("signed publish: %v", err)
	}

	res.set(false)
	re := locator.NewLocatorSystem("test-peer", nil)
	if err := re.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: re}
	rpc.installErrorCommitVerifier(NewErrorCommitVerifier(res, testErrorCommitChainID))
	r := mux.NewRouter()
	rpc.registerErrorVisibilityRoutes(r)

	vis, _, _, err := re.ErrorNodeVisibility(id)
	if vis == locator.VisibilityPublic || !errors.Is(err, locator.ErrVisibilitySignerNotRegistered) {
		t.Fatalf("owner not registered: vis=%s err=%v, want private with ErrVisibilitySignerNotRegistered", vis, err)
	}
	post := visDo(t, r, "POST", "/graph/errors/"+id+"/visibility", map[string]any{
		"seq": 2, "from": "public", "to": "private", "signer": "cortex-a", "prev_hash": "x", "signature": "s",
	}, nil)
	if post.Code != http.StatusServiceUnavailable || !strings.Contains(post.Body.String(), "owner_key_not_registered") {
		t.Fatalf("owner not registered: POST %d %s, want 503 owner_key_not_registered (not chain_broken)", post.Code, post.Body.String())
	}
	if get := visDo(t, r, "GET", "/graph/errors/"+id+"/visibility", nil, ownerHdr("cortex-a")); get.Code != http.StatusServiceUnavailable {
		t.Fatalf("owner not registered: GET %d %s, want 503", get.Code, get.Body.String())
	}

	res.set(true)
	if vis, _, _, err := re.ErrorNodeVisibility(id); vis != locator.VisibilityPublic || err != nil {
		t.Fatalf("owner not registered: after registration vis=%s err=%v, want public (not cached as broken)", vis, err)
	}
	if h := visHistory(t, r, id, "cortex-a"); h.Visibility != locator.VisibilityPublic {
		t.Fatalf("owner not registered: history after registration reads %s", h.Visibility)
	}

	stat := NewErrorCommitVerifier(fixedSignerResolver{"cortex-b": addr}, testErrorCommitChainID)
	if _, err := stat.VerifyVisibilityHistory("cortex-a", payload, sig); !errors.Is(err, locator.ErrVisibilitySignerNotRegistered) {
		t.Fatalf("owner not registered: static store absent entry err=%v, want ErrVisibilitySignerNotRegistered", err)
	}
	wrong := NewErrorCommitVerifier(fixedSignerResolver{"cortex-a": "0x0000000000000000000000000000000000000001"}, testErrorCommitChainID)
	if _, err := wrong.VerifyVisibilityHistory("cortex-a", payload, sig); err == nil || errors.Is(err, locator.ErrVisibilitySignerNotRegistered) || errors.Is(err, locator.ErrVisibilityVerifyUnavailable) {
		t.Fatalf("owner not registered: wrong registered key err=%v, want a bad-signature refusal", err)
	}
}

// testCortexID derives the self-certifying Cortex ID of the key that made sig
// (the CLI's cortexID: "cortex-" + hex(sha256(compressed public key)[:16])).
func testCortexID(t *testing.T, sig string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		t.Fatal(err)
	}
	var msg knirvsigning.SignedMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(msg.PublicKey)
	return "cortex-" + hex.EncodeToString(sum[:16])
}

// signedPublish publishes node id on sys as owner with key, at now.
func signedPublish(t *testing.T, sys *locator.LocatorSystem, key []byte, id, owner string, now time.Time) error {
	t.Helper()
	hist, err := sys.ErrorNodeVisibilityHistory(id, owner)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := locator.VisibilityChangePayload(id, hist.NextSeq, locator.VisibilityPrivate, locator.VisibilityPublic, owner, hist.TipHash, locator.PublishAck)
	sig, _ := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, payload, now)
	_, err = sys.ChangeErrorNodeVisibility(id, locator.VisibilityChangeRequest{
		Seq: hist.NextSeq, From: locator.VisibilityPrivate, To: locator.VisibilityPublic, Signer: owner,
		PrevHash: hist.TipHash, Ack: locator.PublishAck, Signature: sig,
	}, now)
	return err
}

// SUP 09:55 (OQ-23 = A, spec 14.1.5): a node published while its owner key was
// valid STAYS PUBLIC after that key is revoked; revocation blocks new changes by
// the key and never un-publishes. The owner is a real self-certifying Cortex ID.
// A stored entry signed by another key for that owner is not self-certified and
// stays a "not registered" refusal.
func TestVisibilityRevokedOwnerStaysPublic(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", visTestToken)
	key := randomTestKey(t)
	probe, addr := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, []byte("probe"), time.Now())
	owner := testCortexID(t, probe)
	res := &toggleLookupResolver{id: owner, addr: addr, registered: true}
	kv := &visMemKV{rows: map[string][]byte{}}
	v := NewErrorCommitVerifier(res, testErrorCommitChainID)

	sys := locator.NewLocatorSystem("test-peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	(&RPCServer{logger: zap.NewNop(), nrvSystem: sys}).installErrorCommitVerifier(v)
	pub := visSubmit(t, sys, owner, locator.VisibilityPrivate)
	if err := signedPublish(t, sys, key, pub, owner, time.Now()); err != nil {
		t.Fatalf("publish while the key is valid: %v", err)
	}
	second, err := sys.SubmitErrorNode(locator.ErrorSubmission{ErrorType: "crash", Description: "vis rpc revoked owner second node", Severity: 1, Owner: owner, Visibility: locator.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	later := second.Node.Id
	if later == pub {
		t.Fatal("second node deduplicated into the first")
	}

	res.set(false) // the owner's key is revoked: the registry now answers 404
	re := locator.NewLocatorSystem("test-peer", nil)
	if err := re.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: re}
	rpc.installErrorCommitVerifier(v)
	r := mux.NewRouter()
	rpc.registerErrorVisibilityRoutes(r)

	if vis, _, _, err := re.ErrorNodeVisibility(pub); vis != locator.VisibilityPublic || err != nil {
		t.Fatalf("revoked owner: published node vis=%s err=%v, want it to stay public", vis, err)
	}
	if h := visHistory(t, r, pub, owner); h.Visibility != locator.VisibilityPublic {
		t.Fatalf("revoked owner: history reads %s, want public", h.Visibility)
	}
	if err := signedPublish(t, re, key, later, owner, time.Now()); !errors.Is(err, locator.ErrVisibilityUnsigned) {
		t.Fatalf("revoked owner: new publish err=%v, want ErrVisibilityUnsigned (revocation blocks new changes)", err)
	}
	if vis, _, _, _ := re.ErrorNodeVisibility(later); vis != locator.VisibilityPrivate {
		t.Fatalf("revoked owner: unpublished node became %s", vis)
	}

	payload, _ := locator.VisibilityChangePayload(pub, 1, locator.VisibilityPrivate, locator.VisibilityPublic, owner, "h0", locator.PublishAck)
	foreign, _ := signVisibilityForTest(t, randomTestKey(t), errorVisibilitySigningPurpose, payload, time.Now())
	if _, err := v.VerifyVisibilityHistory(owner, payload, foreign); !errors.Is(err, locator.ErrVisibilitySignerNotRegistered) {
		t.Fatalf("revoked owner: foreign key self-certified for the owner: err=%v", err)
	}
}
