package network

// T-241 U2 (design §3.5): every successful commit reply carries the stored node
// ID and its visibility; a private reply never carries the node; a salt
// failure refuses the commit fail closed.

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/storage"
)

const u2Signer = "cortex-u2test"

// signU2Commit is signFailClosedCommit with an optional visibility, which the
// signed claim covers.
func signU2Commit(t *testing.T, key []byte, visibility string) (map[string]interface{}, string) {
	t.Helper()
	errCtx := map[string]interface{}{"exit_code": float64(2)}
	root, err := errorNodeCommitRoot(errorNodeCommitClaim{ErrorType: "crash", Description: "segfault u2", Context: errCtx, Severity: 1, Visibility: visibility})
	if err != nil {
		t.Fatal(err)
	}
	commit := ErrorNodeCommit{
		SchemaVersion: ErrorNodeCommitSchema, ErrorType: "crash", Description: "segfault u2",
		Context: errCtx, Severity: 1, Visibility: visibility, ErrorRoot: root, SignerID: u2Signer, SigningKeyID: u2Signer,
	}
	payload, err := ErrorNodeCommitSigningPayload(commit)
	if err != nil {
		t.Fatal(err)
	}
	sig, addr := signCommitPayload(t, key, payload)
	body := map[string]interface{}{
		"schema_version": ErrorNodeCommitSchema, "error_type": "crash", "description": "segfault u2",
		"context": errCtx, "severity": 1, "error_root": root,
		"signer_id": u2Signer, "signing_key_id": u2Signer, "signature": sig,
	}
	if visibility != "" {
		body["visibility"] = visibility
	}
	return body, addr
}

func decodeReply(t *testing.T, body string) map[string]interface{} {
	t.Helper()
	var out map[string]interface{}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("reply is not JSON: %v: %s", err, body)
	}
	return out
}

func TestErrorCommitReplyCarriesPrivateNodeID(t *testing.T) {
	key := testKey(0x41)
	body, addr := signU2Commit(t, key, "")
	h, sys := failClosedRouter(t, trustStoreJSON(u2Signer, addr))
	rec := doJSON(t, h, "POST", "/graph/errors/commit", "", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("private commit: %d %s", rec.Code, rec.Body.String())
	}
	nodes := sys.GetAllErrorNodes()
	if len(nodes) != 1 {
		t.Fatalf("%d nodes stored, want 1", len(nodes))
	}
	reply := decodeReply(t, rec.Body.String())
	if reply["error_node_id"] != nodes[0].Id {
		t.Fatalf("reply error_node_id = %v, want the stored ID %s", reply["error_node_id"], nodes[0].Id)
	}
	if reply["visibility"] != "private" {
		t.Fatalf("reply visibility = %v, want private", reply["visibility"])
	}
	if _, ok := reply["error_node"]; ok || strings.Contains(rec.Body.String(), "segfault u2") {
		t.Fatalf("private reply echoed the node: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "salt") {
		t.Fatalf("reply mentions the salt: %s", rec.Body.String())
	}
}

func TestErrorCommitReplyCarriesPublicNodeID(t *testing.T) {
	key := testKey(0x42)
	body, addr := signU2Commit(t, key, "public")
	h, sys := failClosedRouter(t, trustStoreJSON(u2Signer, addr))
	rec := doJSON(t, h, "POST", "/graph/errors/commit", "", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("public commit: %d %s", rec.Code, rec.Body.String())
	}
	nodes := sys.GetAllErrorNodes()
	reply := decodeReply(t, rec.Body.String())
	if len(nodes) != 1 || reply["error_node_id"] != nodes[0].Id || reply["visibility"] != "public" {
		t.Fatalf("public reply = %v (stored %d nodes)", reply, len(nodes))
	}
	if _, ok := reply["error_node"]; !ok {
		t.Fatalf("public reply lost the node: %s", rec.Body.String())
	}
}

// saltFailKV refuses every owner-salt read.
type saltFailKV struct{ m map[string][]byte }

func (k *saltFailKV) Get(key []byte) ([]byte, error) {
	if strings.HasPrefix(string(key), "graph:error_owner_salt:") {
		return nil, errors.New("injected salt read failure")
	}
	if v, ok := k.m[string(key)]; ok {
		return v, nil
	}
	return nil, storage.ErrNotFound
}

func (k *saltFailKV) Put(key, value []byte) error {
	k.m[string(key)] = append([]byte(nil), value...)
	return nil
}

func (k *saltFailKV) ScanPrefix(prefix []byte) (map[string][]byte, error) {
	out := map[string][]byte{}
	for key, v := range k.m {
		if strings.HasPrefix(key, string(prefix)) {
			out[key] = v
		}
	}
	return out, nil
}

func TestErrorCommitSaltUnavailableRefused(t *testing.T) {
	key := testKey(0x43)
	body, addr := signU2Commit(t, key, "")
	h, sys := failClosedRouter(t, trustStoreJSON(u2Signer, addr))
	if err := sys.SetErrorNodeStore(&saltFailKV{m: map[string][]byte{}}); err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, h, "POST", "/graph/errors/commit", "", body)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "salt") {
		t.Fatalf("salt failure: %d %s, want 503 naming the salt", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("%d nodes stored without a salt", n)
	}
}
