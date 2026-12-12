package network

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"

	"github.com/gorilla/mux"
	"go.uber.org/zap"
)

// replayCommitBody builds a commit body for signerID, signed by key under the
// given nonce. It returns the body and the signer's address.
func replayCommitBody(t *testing.T, key []byte, signerID, nonce string) (map[string]interface{}, string) {
	t.Helper()
	errCtx := map[string]interface{}{"exit_code": float64(2)}
	root, err := errorNodeCommitRoot(errorNodeCommitClaim{ErrorType: "crash", Description: "segfault", Context: errCtx, Severity: 1})
	if err != nil {
		t.Fatal(err)
	}
	commit := ErrorNodeCommit{
		SchemaVersion: ErrorNodeCommitSchema, ErrorType: "crash", Description: "segfault",
		Context: errCtx, Severity: 1, ErrorRoot: root, SignerID: signerID, SigningKeyID: signerID,
	}
	payload, err := ErrorNodeCommitSigningPayload(commit)
	if err != nil {
		t.Fatal(err)
	}
	sig, addr := signCommitPayloadNonce(t, key, payload, nonce)
	body := map[string]interface{}{
		"schema_version": ErrorNodeCommitSchema, "error_type": "crash", "description": "segfault",
		"context": errCtx, "severity": 1, "error_root": root,
		"signer_id": signerID, "signing_key_id": signerID, "signature": sig,
	}
	return body, addr
}

// replayVerifier builds a verifier whose trust store maps each signer_id to its address.
func replayVerifier(t *testing.T, signers map[string]string) *ErrorCommitVerifier {
	t.Helper()
	var entries []string
	for id, addr := range signers {
		entries = append(entries, fmt.Sprintf(`{"signer_id":%q,"address":%q}`, id, addr))
	}
	data := fmt.Sprintf(`{"schema_version":%q,"chain_id":%q,"signers":[%s]}`,
		ErrorCommitSignersSchema, failClosedChainID, strings.Join(entries, ","))
	v, err := ParseErrorCommitSigners([]byte(data))
	if err != nil {
		t.Fatalf("trust store: %v", err)
	}
	return v
}

// replayRouter serves the production commit route with verifier v installed.
func replayRouter(v *ErrorCommitVerifier) (http.Handler, *locator.LocatorSystem) {
	sys := locator.NewLocatorSystem("test-peer", nil)
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: sys}
	rpc.SetErrorCommitVerifier(v.VerifyCommit)
	r := mux.NewRouter()
	handleLocatorRoute(r, zap.NewNop(), "/errors/commit", rpc.createErrorCommit, "POST")
	return r, sys
}

// Same signed commit twice: the first is accepted, the second is refused as a replay.
func TestErrorCommitReplayRefusedWithinWindow(t *testing.T) {
	body, addr := replayCommitBody(t, testKey(0x11), "knirv-cli", "nonce-a")
	v := replayVerifier(t, map[string]string{"knirv-cli": addr})
	h, sys := replayRouter(v)
	if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", body); rec.Code != http.StatusOK {
		t.Fatalf("first submit: %d %s, want 200", rec.Code, rec.Body.String())
	}
	rec := doJSON(t, h, "POST", "/graph/errors/commit", "", body)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "replayed") {
		t.Fatalf("second submit: %d %s, want 409 with a replay reason", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 1 {
		t.Fatalf("stored %d error nodes, want 1", n)
	}
}

// The entry lasts until the message expires, then the nonce is cleared.
func TestErrorCommitReplayNonceClearedAfterWindow(t *testing.T) {
	body, addr := replayCommitBody(t, testKey(0x11), "knirv-cli", "nonce-b")
	v := replayVerifier(t, map[string]string{"knirv-cli": addr})
	h, _ := replayRouter(v)
	if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", body); rec.Code != http.StatusOK {
		t.Fatalf("first submit: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if n := v.replays.size(); n != 1 {
		t.Fatalf("cache holds %d entries after accept, want 1", n)
	}
	now := time.Now().Unix()
	// Inside the window the same key is still refused.
	if err := v.replays.admit(addr, "nonce-b", now+300, now+1); err != ErrErrorCommitReplayed {
		t.Fatalf("inside window: %v, want ErrErrorCommitReplayed", err)
	}
	// Past the window the entry is swept, so the same key is accepted again.
	if err := v.replays.admit(addr, "nonce-b", now+20000, now+10000); err != nil {
		t.Fatalf("after window: %v, want nil", err)
	}
	if n := v.replays.size(); n != 1 {
		t.Fatalf("cache holds %d entries after sweep, want 1 (the new entry only)", n)
	}
}

// A full cache refuses new commits (fail closed) but still refuses replays.
func TestErrorCommitReplayCacheFullFailsClosed(t *testing.T) {
	c := newErrorCommitReplayCache(2)
	const now, exp = int64(1000), int64(2000)
	if err := c.admit("a", "1", exp, now); err != nil {
		t.Fatal(err)
	}
	if err := c.admit("a", "2", exp, now); err != nil {
		t.Fatal(err)
	}
	if err := c.admit("a", "3", exp, now); err != ErrErrorCommitReplayCacheFull {
		t.Fatalf("third entry at cap: %v, want ErrErrorCommitReplayCacheFull", err)
	}
	if err := c.admit("a", "1", exp, now); err != ErrErrorCommitReplayed {
		t.Fatalf("replay at cap: %v, want ErrErrorCommitReplayed", err)
	}
	if err := c.admit("a", "3", exp, exp+1); err != nil {
		t.Fatalf("after expiry the cache must have room: %v", err)
	}
}

// Through the route, a full cache answers 503 and stores nothing new.
func TestErrorCommitReplayCacheFullReturns503(t *testing.T) {
	bodyA, addrA := replayCommitBody(t, testKey(0x11), "knirv-cli", "nonce-c")
	bodyB, _ := replayCommitBody(t, testKey(0x11), "knirv-cli", "nonce-d")
	v := replayVerifier(t, map[string]string{"knirv-cli": addrA})
	v.replays = newErrorCommitReplayCache(1)
	h, sys := replayRouter(v)
	if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", bodyA); rec.Code != http.StatusOK {
		t.Fatalf("first submit: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", bodyB); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("second distinct commit at cap: %d %s, want 503", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 1 {
		t.Fatalf("stored %d error nodes, want 1", n)
	}
}

// Two different signers may reuse one nonce: the cache keys on (address, nonce).
func TestErrorCommitSameNonceTwoSignersBothAccepted(t *testing.T) {
	bodyA, addrA := replayCommitBody(t, testKey(0x11), "knirv-cli", "shared-nonce")
	bodyB, addrB := replayCommitBody(t, testKey(0x22), "knirv-ci2", "shared-nonce")
	v := replayVerifier(t, map[string]string{"knirv-cli": addrA, "knirv-ci2": addrB})
	h, sys := replayRouter(v)
	for name, body := range map[string]map[string]interface{}{"knirv-cli": bodyA, "knirv-ci2": bodyB} {
		if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", body); rec.Code != http.StatusOK {
			t.Fatalf("signer %s with shared nonce: %d %s, want 200", name, rec.Code, rec.Body.String())
		}
	}
	if n := len(sys.GetAllErrorNodes()); n != 2 {
		t.Fatalf("stored %d error nodes, want 2", n)
	}
}
