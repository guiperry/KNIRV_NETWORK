package routes

// T-232 I1a route tests. Synthetic keys only (fixed test bytes); SDK canonical
// signing only. The doubly signed checks themselves are tested in the token
// package (relay_ticket_signed_test.go).

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	signing "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"go.uber.org/zap"
)

const (
	spendTicketSignedPath = "/oracle/v3/spend/ticket/signed"
	bootnodeAttesterPath  = "/oracle/v3/bootnode/attester"

	bootnodeAttesterRevokePath = "/oracle/v3/bootnode/attester/revoke"
)

func i1aKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

// newI1aOracle builds an active Oracle whose owner (= root signer) key is the
// synthetic key ownerByte.
func newI1aOracle(t *testing.T, ownerByte byte) *oracle.Oracle {
	t.Helper()
	cfg := oracle.DefaultOracleConfig()
	cfg.Mode = oracle.ModeActive
	cfg.OwnerPrivateKey = hex.EncodeToString(i1aKey(ownerByte))
	cfg.DataDir = t.TempDir()
	cfg.DBBackend = "memory"
	o, err := oracle.NewOracle(cfg, zap.NewNop())
	if err != nil {
		t.Fatalf("new oracle: %v", err)
	}
	return o
}

func i1aMux(o *oracle.Oracle) *http.ServeMux {
	mux := http.NewServeMux()
	NewOracleRoutes(o, zap.NewNop()).RegisterRoutes(mux)
	return mux
}

func i1aPost(mux *http.ServeMux, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// i1aEnrollment builds a boot-node enrollment for bootByte approved by approverByte.
func i1aEnrollment(t *testing.T, chain string, bootByte, approverByte byte, nonce string) signing.BootnodeEnrollment {
	t.Helper()
	now := time.Now()
	iat, exp := uint64(now.Unix()), uint64(now.Add(10*time.Minute).Unix())
	ch, err := signing.SignBootnodeEnrollChallenge(i1aKey(bootByte), chain, nonce, iat, exp, "op-1", []byte(`{"registration_id":"reg-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	ap, err := signing.SignBootnodeEnrollApproval(i1aKey(approverByte), chain, nonce, iat, exp,
		base64.StdEncoding.EncodeToString(ch.Envelope), base64.StdEncoding.EncodeToString(ch.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	return signing.BootnodeEnrollment{Challenge: ch, Approval: ap}
}

func enrollmentBody(t *testing.T, e signing.BootnodeEnrollment) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"enrollment": e})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Neither I1a route is gated by the internal service token: with the token
// configured and NOT sent, a malformed request gets 400 from the handler, not
// 401 (wrong/missing token) or 503 (token unset). The routes never fall back to
// the token.
func TestSpendTicketSignedNeedsNoInternalToken(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "i1a-test-token")
	mux := i1aMux(newI1aOracle(t, 0x51))
	for _, path := range []string{spendTicketSignedPath, bootnodeAttesterPath} {
		for name, body := range map[string]string{"empty": `{}`, "unknown field": `{"x":1}`, "not json": `nope`} {
			if rec := i1aPost(mux, path, body); rec.Code != http.StatusBadRequest {
				t.Errorf("%s %s: status %d, want 400 (%s)", path, name, rec.Code, rec.Body.String())
			}
		}
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: status %d, want 405", path, rec.Code)
		}
	}
}

// Fail closed without a root signer: both handlers answer 503 and sign or
// record nothing. The zero Oracle is active with no root signer.
func TestSpendTicketSignedFailsClosedWithoutRootSigner(t *testing.T) {
	r := NewOracleRoutes(&oracle.Oracle{}, zap.NewNop())
	body := `{"payer_message":{"envelope":"AA==","signature":"AA==","public_key":"AA=="},"attestation":{"envelope":"AA==","signature":"AA==","public_key":"AA=="}}`
	rec := httptest.NewRecorder()
	r.handleSpendTicketSigned(rec, httptest.NewRequest(http.MethodPost, spendTicketSignedPath, strings.NewReader(body)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ticket without root signer: status %d, want 503 (%s)", rec.Code, rec.Body.String())
	}
	en := enrollmentBody(t, i1aEnrollment(t, "knirvoracle-1", 0x52, 0x51, "n-zero"))
	rec = httptest.NewRecorder()
	r.handleBootnodeAttester(rec, httptest.NewRequest(http.MethodPost, bootnodeAttesterPath, strings.NewReader(en)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("enroll without root signer: status %d, want 503 (%s)", rec.Code, rec.Body.String())
	}
}

// OQ-47 B through the route: an enrollment approved by the Oracle's own root
// key enrolls the boot node once; the same enrollment again is 409; one
// approved by another key is 403 and enrolls nothing.
func TestBootnodeAttesterRouteEnrollsRootApproved(t *testing.T) {
	o := newI1aOracle(t, 0x51)
	mux := i1aMux(o)
	chain := o.ChainID()
	boot, err := signing.NewLocalSigner(i1aKey(0x52))
	if err != nil {
		t.Fatal(err)
	}
	if rec := i1aPost(mux, bootnodeAttesterPath, enrollmentBody(t, i1aEnrollment(t, chain, 0x52, 0x53, "n-foreign"))); rec.Code != http.StatusForbidden {
		t.Fatalf("foreign approver: status %d, want 403 (%s)", rec.Code, rec.Body.String())
	}
	if o.GetNRNToken().IsBootnodeAttester(boot.Address()) {
		t.Fatal("a foreign-approved enrollment enrolled the node")
	}
	good := enrollmentBody(t, i1aEnrollment(t, chain, 0x52, 0x51, "n-root"))
	if rec := i1aPost(mux, bootnodeAttesterPath, good); rec.Code != http.StatusOK {
		t.Fatalf("root-approved: status %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if !o.GetNRNToken().IsBootnodeAttester(boot.Address()) {
		t.Fatal("root-approved enrollment did not enroll the node")
	}
	if rec := i1aPost(mux, bootnodeAttesterPath, good); rec.Code != http.StatusConflict {
		t.Fatalf("same enrollment again: status %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
}

// T-354 through the route: a revocation signed by the Oracle's root key revokes
// the enrolled boot node (200, then 200 already_revoked); one signed by another
// key is 403 and changes nothing; no token is needed or read.
func TestBootnodeAttesterRevokeRoute(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "i1a-test-token")
	o := newI1aOracle(t, 0x51)
	mux := i1aMux(o)
	chain := o.ChainID()
	boot, err := signing.NewLocalSigner(i1aKey(0x52))
	if err != nil {
		t.Fatal(err)
	}
	if rec := i1aPost(mux, bootnodeAttesterPath, enrollmentBody(t, i1aEnrollment(t, chain, 0x52, 0x51, "n-rv"))); rec.Code != http.StatusOK {
		t.Fatalf("enroll: status %d (%s)", rec.Code, rec.Body.String())
	}
	revoke := func(key byte) string {
		raw, _ := json.Marshal(map[string]string{"schema": "knirv.oracle.bootnode-revoke.v1", "address": boot.Address()})
		now := time.Now()
		m, err := signing.SignMessage(i1aKey(key), signing.MessageEnvelope{
			SchemaVersion: signing.MessageSchemaVersion, Domain: signing.AuthorityDomain, Purpose: "bootnode-revoke",
			ChainID: chain, Nonce: "rv-1", IssuedAtUnix: now.Unix(), ExpiresAtUnix: now.Add(time.Hour).Unix(), Payload: raw,
		})
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{"revocation": m})
		return string(body)
	}
	for _, body := range []string{`{}`, `{"x":1}`, `nope`} {
		if rec := i1aPost(mux, bootnodeAttesterRevokePath, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("malformed %q: status %d, want 400", body, rec.Code)
		}
	}
	if rec := i1aPost(mux, bootnodeAttesterRevokePath, revoke(0x53)); rec.Code != http.StatusForbidden {
		t.Fatalf("forged revocation: status %d, want 403 (%s)", rec.Code, rec.Body.String())
	}
	if !o.GetNRNToken().IsBootnodeAttester(boot.Address()) {
		t.Fatal("a forged revocation revoked the node")
	}
	rec := i1aPost(mux, bootnodeAttesterRevokePath, revoke(0x51))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"already_revoked":false`) {
		t.Fatalf("root revocation: status %d (%s)", rec.Code, rec.Body.String())
	}
	if o.GetNRNToken().IsBootnodeAttester(boot.Address()) {
		t.Fatal("root revocation did not revoke the node")
	}
	if rec := i1aPost(mux, bootnodeAttesterRevokePath, revoke(0x51)); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"already_revoked":true`) {
		t.Fatalf("repeat revocation: status %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := i1aPost(mux, bootnodeAttesterPath, enrollmentBody(t, i1aEnrollment(t, chain, 0x52, 0x51, "n-rv2"))); rec.Code != http.StatusConflict {
		t.Fatalf("re-enroll a revoked key: status %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
}
