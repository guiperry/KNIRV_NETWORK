package network

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"go.uber.org/zap"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

const failClosedChainID = "knirv-test"

// testKey returns a fixed secp256k1 scalar for tests only.
func testKey(fill byte) []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = fill
	}
	return k
}

// signCommitPayload signs payload with key the way the CLI does: an SDK
// message under knirv.dve / error-commit, base64-encoded as the wire format.
// It returns the signature and the signer's canonical address.
func signCommitPayload(t *testing.T, key []byte, payload []byte) (string, string) {
	t.Helper()
	return signCommitPayloadNonce(t, key, payload, randomTestNonce(t))
}

// randomTestNonce returns a fresh 16-byte hex nonce, so every signature is unique.
func randomTestNonce(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:])
}

// signCommitPayloadNonce is signCommitPayload with a chosen nonce.
func signCommitPayloadNonce(t *testing.T, key []byte, payload []byte, nonce string) (string, string) {
	t.Helper()
	now := time.Now().Unix()
	msg, err := knirvsigning.SignMessage(key, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        errorCommitSigningDomain,
		Purpose:       errorCommitSigningPurpose,
		ChainID:       failClosedChainID,
		Nonce:         nonce,
		IssuedAtUnix:  now,
		ExpiresAtUnix: now + 300,
		Payload:       payload,
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal signed message: %v", err)
	}
	return base64.StdEncoding.EncodeToString(raw), msg.Address
}

// signFailClosedCommit builds a commit body whose signature is signed by key for
// signerID. The signature covers the canonical signing payload, as the server
// recomputes it.
func signFailClosedCommit(t *testing.T, key []byte, signerID string) (map[string]interface{}, string) {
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
	sig, addr := signCommitPayload(t, key, payload)
	body := map[string]interface{}{
		"schema_version": ErrorNodeCommitSchema, "error_type": "crash", "description": "segfault",
		"context": errCtx, "severity": 1, "error_root": root,
		"signer_id": signerID, "signing_key_id": signerID, "signature": sig,
	}
	return body, addr
}

// trustStoreJSON is a valid trust-store file binding signerID to address.
func trustStoreJSON(signerID, address string) string {
	return fmt.Sprintf(`{"schema_version":%q,"chain_id":%q,"signers":[{"signer_id":%q,"address":%q}]}`,
		ErrorCommitSignersSchema, failClosedChainID, signerID, address)
}

// failClosedRouter serves the production commit route. An empty trustStore
// leaves the server without a trust store, so every error commit is refused.
func failClosedRouter(t *testing.T, trustStore string) (http.Handler, *locator.LocatorSystem) {
	t.Helper()
	sys := locator.NewLocatorSystem("test-peer", nil)
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: sys}
	if trustStore != "" {
		path := filepath.Join(t.TempDir(), "signers.json")
		if err := os.WriteFile(path, []byte(trustStore), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := rpc.LoadErrorCommitTrustStore(path); err != nil {
			t.Fatalf("load trust store: %v", err)
		}
	}
	r := mux.NewRouter()
	handleLocatorRoute(r, zap.NewNop(), "/errors/commit", rpc.createErrorCommit, "POST")
	return r, sys
}

// Without a configured trust store every error commit is refused, including a
// correctly signed one. Before this change the placeholder and the unsigned
// fallback were both stored.
func TestErrorCommitRefusedWithoutTrustStore(t *testing.T) {
	h, sys := failClosedRouter(t, "")
	signed, _ := signFailClosedCommit(t, testKey(0x11), "knirv-cli")
	if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", signed); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("signed commit with no trust store: %d %s, want 503", rec.Code, rec.Body.String())
	}
	placeholder, _ := signFailClosedCommit(t, testKey(0x11), "knirv-cli")
	placeholder["signature"] = placeholder["error_root"]
	if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", placeholder); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("placeholder commit with no trust store: %d %s, want 503", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("refused commits stored %d nodes", n)
	}
}

// With a trust store, the root placeholder and unsigned commits are refused
// and store nothing.
func TestErrorCommitRefusesPlaceholderAndUnsigned(t *testing.T) {
	key := testKey(0x11)
	_, addr := signFailClosedCommit(t, key, "knirv-cli")
	h, sys := failClosedRouter(t, trustStoreJSON("knirv-cli", addr))

	placeholder, _ := signFailClosedCommit(t, key, "knirv-cli")
	placeholder["signature"] = placeholder["error_root"]
	if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", placeholder); rec.Code != http.StatusUnauthorized {
		t.Fatalf("placeholder signature: %d %s, want 401", rec.Code, rec.Body.String())
	}
	unsigned, _ := signFailClosedCommit(t, key, "knirv-cli")
	unsigned["signature"] = ""
	if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", unsigned); rec.Code < 400 || rec.Code >= 500 {
		t.Fatalf("unsigned commit: %d %s, want a 4xx refusal", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("refused commits stored %d nodes", n)
	}
}

// A signer_id the trust store does not register is refused, even when the
// signature is valid for some other key.
func TestErrorCommitRefusesUnknownSigner(t *testing.T) {
	key := testKey(0x11)
	_, addr := signFailClosedCommit(t, key, "knirv-cli")
	h, sys := failClosedRouter(t, trustStoreJSON("knirv-cli", addr))
	body, _ := signFailClosedCommit(t, key, "knirv-other")
	if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown signer: %d %s, want 401", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("unknown signer stored %d nodes", n)
	}
}

// A registered signer_id signed by a different key is refused.
func TestErrorCommitRefusesForeignKey(t *testing.T) {
	_, addr := signFailClosedCommit(t, testKey(0x11), "knirv-cli")
	h, sys := failClosedRouter(t, trustStoreJSON("knirv-cli", addr))
	body, _ := signFailClosedCommit(t, testKey(0x22), "knirv-cli")
	if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("foreign key: %d %s, want 401", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("foreign key stored %d nodes", n)
	}
}

// A commit signed by the address the trust store maps to its signer_id is
// accepted and stored.
func TestErrorCommitAcceptsConfigMappedSigner(t *testing.T) {
	key := testKey(0x11)
	body, addr := signFailClosedCommit(t, key, "knirv-cli")
	h, sys := failClosedRouter(t, trustStoreJSON("knirv-cli", addr))
	if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", body); rec.Code != http.StatusOK {
		t.Fatalf("config-mapped signer: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 1 {
		t.Fatalf("accepted commit stored %d nodes, want 1", n)
	}
}

// Every malformed trust-store file is refused, and nothing is installed: the
// server keeps refusing every error commit.
func TestErrorCommitTrustStoreMalformedRefused(t *testing.T) {
	a := testKey(0x11)
	b := testKey(0x22)
	_, addrA := signFailClosedCommit(t, a, "knirv-cli")
	_, addrB := signFailClosedCommit(t, b, "knirv-cli")
	good := trustStoreJSON("knirv-cli", addrA)
	if !strings.Contains(good, addrA) {
		t.Fatal("test fixture is wrong")
	}
	two := fmt.Sprintf(`{"schema_version":%q,"chain_id":%q,"signers":[{"signer_id":"knirv-cli","address":%q},{"signer_id":"knirv-cli","address":%q}]}`,
		ErrorCommitSignersSchema, failClosedChainID, addrA, addrB)
	sameAddr := fmt.Sprintf(`{"schema_version":%q,"chain_id":%q,"signers":[{"signer_id":"knirv-cli","address":%q},{"signer_id":"knirv-other","address":%q}]}`,
		ErrorCommitSignersSchema, failClosedChainID, addrA, addrA)
	cases := map[string]string{
		"not json":            `{`,
		"trailing data":       good + ` {}`,
		"unknown field":       fmt.Sprintf(`{"schema_version":%q,"chain_id":%q,"signers":[{"signer_id":"knirv-cli","address":%q}],"extra":1}`, ErrorCommitSignersSchema, failClosedChainID, addrA),
		"unknown entry field": fmt.Sprintf(`{"schema_version":%q,"chain_id":%q,"signers":[{"signer_id":"knirv-cli","address":%q,"role":"x"}]}`, ErrorCommitSignersSchema, failClosedChainID, addrA),
		"wrong schema":        strings.Replace(good, ErrorCommitSignersSchema, "knirv.other.v1", 1),
		"missing chain_id":    fmt.Sprintf(`{"schema_version":%q,"signers":[{"signer_id":"knirv-cli","address":%q}]}`, ErrorCommitSignersSchema, addrA),
		"padded chain_id":     strings.Replace(good, `"chain_id":"knirv-test"`, `"chain_id":" knirv-test"`, 1),
		"no signers":          fmt.Sprintf(`{"schema_version":%q,"chain_id":%q,"signers":[]}`, ErrorCommitSignersSchema, failClosedChainID),
		"empty signer_id":     strings.Replace(good, `"signer_id":"knirv-cli"`, `"signer_id":""`, 1),
		"padded signer_id":    strings.Replace(good, `"signer_id":"knirv-cli"`, `"signer_id":" knirv-cli"`, 1),
		"duplicate signer_id": two,
		"empty address":       strings.Replace(good, addrA, "", 1),
		"not a knirv address": strings.Replace(good, addrA, "knirv1notvalid", 1),
		"uppercase address":   strings.Replace(good, addrA, strings.ToUpper(addrA), 1),
		"address bound twice": sameAddr,
	}
	for name, body := range cases {
		path := filepath.Join(t.TempDir(), "signers.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		rpc := &RPCServer{logger: zap.NewNop()}
		if err := rpc.LoadErrorCommitTrustStore(path); err == nil {
			t.Errorf("%s: malformed trust store was accepted", name)
		}
		if rpc.commitVerify != nil {
			t.Errorf("%s: a refused trust store left a verifier installed", name)
		}
	}
}

// An empty path installs nothing and is not an error: every commit stays refused.
func TestErrorCommitTrustStoreEmptyPathFailsClosed(t *testing.T) {
	rpc := &RPCServer{logger: zap.NewNop()}
	if err := rpc.LoadErrorCommitTrustStore(""); err != nil {
		t.Fatalf("empty path: %v", err)
	}
	if rpc.commitVerify != nil {
		t.Fatal("empty path installed a verifier")
	}
}

// A configured signer file that is missing must not stop the node. The startup
// loader is the one app.go calls. The node comes up, a correctly signed commit is
// refused with 503 and stores nothing, and health reports the verifier degraded.
func TestMissingSignerFileStillStartsAndRefusesCommit(t *testing.T) {
	sys := locator.NewLocatorSystem("test-peer", nil)
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: sys}
	missing := filepath.Join(t.TempDir(), "absent-signers.json")
	rpc.LoadErrorCommitTrustStoreOrDegrade(missing, zap.NewNop())

	r := mux.NewRouter()
	handleLocatorRoute(r, zap.NewNop(), "/errors/commit", rpc.createErrorCommit, "POST")
	signed, _ := signFailClosedCommit(t, testKey(0x11), "knirv-cli")
	if rec := doJSON(t, r, "POST", "/graph/errors/commit", "", signed); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("commit with missing signer file: %d %s, want 503", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("refused commit stored %d error nodes, want 0", n)
	}

	rec := httptest.NewRecorder()
	rpc.healthCheck(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health with degraded verifier: %d, want 200 (node is up)", rec.Code)
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("health body: %v", err)
	}
	if body["status"] != "degraded" {
		t.Fatalf("health status = %v, want degraded", body["status"])
	}
	services, _ := body["services"].(map[string]interface{})
	verifier, _ := services["error_commit_verifier"].(map[string]interface{})
	if verifier["status"] != "degraded" {
		t.Fatalf("error_commit_verifier = %v, want degraded", services["error_commit_verifier"])
	}
}
