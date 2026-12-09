package network

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Phase 2 regression tests for tla/FINDINGS.md M3 at the commit route.

func postCommit(t *testing.T, h http.Handler, commit map[string]interface{}) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(commit)
	req := httptest.NewRequest("POST", "/graph/errors/commit", bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// With a verifier installed, a commit naming a signer it cannot sign for is
// refused, and a correctly signed commit is accepted.
func TestPhase2M3CommitSignatureVerifiedWhenVerifierInstalled(t *testing.T) {
	var signed []byte
	h, sys := visRouterWith(t, func(signer string, payload []byte, sig string) error {
		signed = append([]byte(nil), payload...)
		if signer == "cortex-a" && sig == "sig-by-cortex-a" {
			return nil
		}
		return errors.New("bad signature")
	})
	spoof := visCommit(t, "spoofed failure", "")
	spoof["signature"] = "forged"
	if rec := postCommit(t, h, spoof); rec.Code != http.StatusUnauthorized {
		t.Fatalf("spoofed commit: %d %s, want 401", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("spoofed commit stored %d nodes", n)
	}
	good := visCommit(t, "real failure", "")
	good["signature"] = "sig-by-cortex-a"
	if rec := postCommit(t, h, good); rec.Code != http.StatusOK {
		t.Fatalf("signed commit: %d %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(signed, []byte(`"domain":"knirv.error-node-commit.v1"`)) || !bytes.Contains(signed, []byte(good["error_root"].(string))) {
		t.Fatalf("signed payload does not bind domain and error_root: %s", signed)
	}
}

// A squatter who presents a commit the verifier cannot check is refused with 401
// and creates nothing, so the owner's later signed commit is the only node. The
// old premise (unsigned commits are accepted when no verifier is set) is removed
// with the fallback (owner decision Q6).
func TestPhase2M3CommitSquatDoesNotPoisonOwner(t *testing.T) {
	h, sys := visRouter(t)
	squat := visCommit(t, "shared failure", "")
	squat["context"] = map[string]interface{}{"exit_code": float64(1), "note": "attacker text"}
	claim := errorNodeCommitClaim{ErrorType: "crash", Description: "shared failure", Context: squat["context"].(map[string]interface{}), Severity: 1}
	root, _ := errorNodeCommitRoot(claim)
	squat["error_root"] = root
	squat["signature"] = "squatter-unverifiable"
	if rec := postCommit(t, h, squat); rec.Code != http.StatusUnauthorized {
		t.Fatalf("squat commit: %d %s, want 401", rec.Code, rec.Body.String())
	}
	if rec := postCommit(t, h, visCommit(t, "shared failure", "")); rec.Code != http.StatusOK {
		t.Fatalf("owner commit: %d %s", rec.Code, rec.Body.String())
	}
	if n := len(sys.GetAllErrorNodes()); n != 1 {
		t.Fatalf("nodes = %d, want 1 (the refused squat must create nothing)", n)
	}
}
