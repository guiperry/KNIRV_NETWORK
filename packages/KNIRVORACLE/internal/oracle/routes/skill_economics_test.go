package routes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
	"go.uber.org/zap"
)

const skillBurnInternalToken = "internal-tok"

// signSkillBurnForTest signs a burn message with the canonical oracle-burn
// envelope. The reason argument is whatever the signer commits to; the server
// pins reason = "skill-invocation:<skill_id>", so a signer that commits to a
// different reason is rejected by BurnSigned's payload check.
func signSkillBurnForTest(t *testing.T, key *crypto.KeyPair, from, amount, reason string, nonce uint64) string {
	t.Helper()
	message := []byte(fmt.Sprintf("burn:%s:%s:%s:%d", from, amount, reason, nonce))
	return signEnvelopeForTest(t, key, "oracle-burn", fmt.Sprint(nonce), message)
}

// postSkillBurnWithToken posts to the skill-burn route with the given internal
// service token and asserts the HTTP status. It returns the response body.
func postSkillBurnWithToken(t *testing.T, mux *http.ServeMux, internalToken, from, skillID, amount string, nonce uint64, signature string, wantStatus int) string {
	t.Helper()

	body, _ := json.Marshal(map[string]interface{}{
		"from":      from,
		"skill_id":  skillID,
		"amount":    amount,
		"nonce":     nonce,
		"signature": signature,
	})
	req := httptest.NewRequest(http.MethodPost, "/oracle/v3/skills/burn", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if internalToken != "" {
		req.Header.Set("X-KNIRV-Internal-Token", internalToken)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d, body = %s", rec.Code, wantStatus, rec.Body.String())
	}
	return rec.Body.String()
}

func postSkillBurn(t *testing.T, mux *http.ServeMux, from, skillID, amount string, nonce uint64, signature string, wantStatus int) {
	t.Helper()
	postSkillBurnWithToken(t, mux, skillBurnInternalToken, from, skillID, amount, nonce, signature, wantStatus)
}

// TestSkillBurnRejectsMissingServiceToken proves the internal service token
// still gates the caller service (a missing/unconfigured token fails closed),
// independent of the payer signature that now gates the burn itself.
func TestSkillBurnRejectsMissingServiceToken(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "")
	oracleInstance := newTestOracle(t)
	router := NewOracleRoutes(oracleInstance, zap.NewNop())
	mux := http.NewServeMux()
	router.RegisterRoutes(mux)

	body, _ := json.Marshal(map[string]string{
		"from":      "knirv1example",
		"skill_id":  "s",
		"amount":    "1",
		"signature": "{}",
	})
	req := httptest.NewRequest(http.MethodPost, "/oracle/v3/skills/burn", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable && rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 503 (no token) or 401 (bad token)", rec.Code)
	}
}

// TestSkillBurnRejectsUnsignedBurn: an empty signature is refused before any
// token movement, even when the shared internal token is correct.
func TestSkillBurnRejectsUnsignedBurn(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", skillBurnInternalToken)
	oracleInstance := newTestOracle(t)
	router := NewOracleRoutes(oracleInstance, zap.NewNop())
	mux := http.NewServeMux()
	router.RegisterRoutes(mux)

	burner, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("generate burner key: %v", err)
	}
	if _, err := oracleInstance.FundAddress(burner.Address, big.NewInt(1000), "test funding"); err != nil {
		t.Fatalf("fund burner: %v", err)
	}

	postSkillBurn(t, mux, burner.Address.String(), "testskill", "250", 0, "", http.StatusBadRequest)

	if got := oracleInstance.GetNRNToken().GetBalance(burner.Address).String(); got != "1000" {
		t.Fatalf("balance = %s after rejected unsigned burn, want 1000", got)
	}
	if got := oracleInstance.GetNRNToken().GetNonce(burner.Address); got != 0 {
		t.Fatalf("nonce = %d after rejected unsigned burn, want 0", got)
	}
}

// TestSkillBurnRejectsSignatureFromOtherKey: an attacker signs a burn that
// names the burner's address as "from". The signer address differs from from,
// so the burn is refused and the balance is untouched.
func TestSkillBurnRejectsSignatureFromOtherKey(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", skillBurnInternalToken)
	oracleInstance := newTestOracle(t)
	router := NewOracleRoutes(oracleInstance, zap.NewNop())
	mux := http.NewServeMux()
	router.RegisterRoutes(mux)

	burner, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("generate burner key: %v", err)
	}
	attacker, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("generate attacker key: %v", err)
	}
	if _, err := oracleInstance.FundAddress(burner.Address, big.NewInt(1000), "test funding"); err != nil {
		t.Fatalf("fund burner: %v", err)
	}

	skillID := "testskill"
	reason := "skill-invocation:" + skillID
	forgedSig := signSkillBurnForTest(t, attacker, burner.Address.String(), "250", reason, 0)
	postSkillBurn(t, mux, burner.Address.String(), skillID, "250", 0, forgedSig, http.StatusBadRequest)

	if got := oracleInstance.GetNRNToken().GetBalance(burner.Address).String(); got != "1000" {
		t.Fatalf("balance = %s after forged burn, want 1000", got)
	}
	if got := oracleInstance.GetNRNToken().GetNonce(burner.Address); got != 0 {
		t.Fatalf("nonce = %d after forged burn, want 0", got)
	}
}

// TestSkillBurnAcceptsPayerSignedBurn: the payer's own signature over the
// server-pinned reason is accepted, debits the payer, and advances the nonce.
func TestSkillBurnAcceptsPayerSignedBurn(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", skillBurnInternalToken)
	oracleInstance := newTestOracle(t)
	router := NewOracleRoutes(oracleInstance, zap.NewNop())
	mux := http.NewServeMux()
	router.RegisterRoutes(mux)

	burner, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("generate burner key: %v", err)
	}
	if _, err := oracleInstance.FundAddress(burner.Address, big.NewInt(1000), "test funding"); err != nil {
		t.Fatalf("fund burner: %v", err)
	}

	skillID := "testskill"
	reason := "skill-invocation:" + skillID
	validSig := signSkillBurnForTest(t, burner, burner.Address.String(), "250", reason, 0)
	postSkillBurn(t, mux, burner.Address.String(), skillID, "250", 0, validSig, http.StatusOK)

	if got := oracleInstance.GetNRNToken().GetBalance(burner.Address).String(); got != "750" {
		t.Fatalf("burner balance = %s, want 750", got)
	}
	if got := oracleInstance.GetNRNToken().GetNonce(burner.Address); got != 1 {
		t.Fatalf("nonce = %d, want 1", got)
	}
}

// TestSkillBurnRejectsReplay: a valid signed burn succeeds once; replaying the
// identical signature and nonce is refused and does not debit again.
func TestSkillBurnRejectsReplay(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", skillBurnInternalToken)
	oracleInstance := newTestOracle(t)
	router := NewOracleRoutes(oracleInstance, zap.NewNop())
	mux := http.NewServeMux()
	router.RegisterRoutes(mux)

	burner, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("generate burner key: %v", err)
	}
	if _, err := oracleInstance.FundAddress(burner.Address, big.NewInt(1000), "test funding"); err != nil {
		t.Fatalf("fund burner: %v", err)
	}

	skillID := "testskill"
	reason := "skill-invocation:" + skillID
	validSig := signSkillBurnForTest(t, burner, burner.Address.String(), "250", reason, 0)
	postSkillBurn(t, mux, burner.Address.String(), skillID, "250", 0, validSig, http.StatusOK)
	postSkillBurn(t, mux, burner.Address.String(), skillID, "250", 0, validSig, http.StatusBadRequest)

	if got := oracleInstance.GetNRNToken().GetBalance(burner.Address).String(); got != "750" {
		t.Fatalf("balance = %s after replay, want 750 (single debit)", got)
	}
	if got := oracleInstance.GetNRNToken().GetNonce(burner.Address); got != 1 {
		t.Fatalf("nonce = %d after replay, want 1", got)
	}
}

// TestSharedInternalTokenAloneCannotBurn: the correct internal service token
// authenticates the caller service only. With no payer signature (or a
// non-signature value) the burn is refused and nothing moves.
func TestSharedInternalTokenAloneCannotBurn(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", skillBurnInternalToken)
	oracleInstance := newTestOracle(t)
	router := NewOracleRoutes(oracleInstance, zap.NewNop())
	mux := http.NewServeMux()
	router.RegisterRoutes(mux)

	burner, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("generate burner key: %v", err)
	}
	if _, err := oracleInstance.FundAddress(burner.Address, big.NewInt(1000), "test funding"); err != nil {
		t.Fatalf("fund burner: %v", err)
	}

	for _, sig := range []string{"", "{}", "not-a-signed-message"} {
		postSkillBurnWithToken(t, mux, skillBurnInternalToken, burner.Address.String(), "testskill", "250", 0, sig, http.StatusBadRequest)
	}

	if got := oracleInstance.GetNRNToken().GetBalance(burner.Address).String(); got != "1000" {
		t.Fatalf("balance = %s after token-only burns, want 1000", got)
	}
	if got := oracleInstance.GetNRNToken().GetNonce(burner.Address); got != 0 {
		t.Fatalf("nonce = %d after token-only burns, want 0", got)
	}
}

// TestSkillBurnPinsSkillInvocationReason proves the server pins the burn
// reason to "skill-invocation:<skill_id>" and the receipt carries it.
func TestSkillBurnPinsSkillInvocationReason(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", skillBurnInternalToken)
	oracleInstance := newTestOracle(t)
	router := NewOracleRoutes(oracleInstance, zap.NewNop())
	mux := http.NewServeMux()
	router.RegisterRoutes(mux)

	burner, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("generate burner key: %v", err)
	}
	if _, err := oracleInstance.FundAddress(burner.Address, big.NewInt(1000), "test funding"); err != nil {
		t.Fatalf("fund burner: %v", err)
	}

	skillID := "canon-skill"
	reason := "skill-invocation:" + skillID
	validSig := signSkillBurnForTest(t, burner, burner.Address.String(), "100", reason, 0)

	respBody := postSkillBurnWithToken(t, mux, skillBurnInternalToken, burner.Address.String(), skillID, "100", 0, validSig, http.StatusOK)

	var receipt struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(respBody), &receipt); err != nil {
		t.Fatalf("decode receipt: %v", err)
	}
	if receipt.Reason != "skill-invocation:canon-skill" {
		t.Fatalf("receipt reason = %q, want skill-invocation:canon-skill", receipt.Reason)
	}
}

// TestSkillBurnRejectsMismatchedReasonSignature proves the acceptance
// criterion "a call whose reason string does not match the pattern is refused":
// a payer who signs reason "evil" cannot authorize a skill-invocation burn,
// because BurnSigned's payload check requires the signed reason to equal the
// server-pinned "skill-invocation:<skill_id>".
func TestSkillBurnRejectsMismatchedReasonSignature(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", skillBurnInternalToken)
	oracleInstance := newTestOracle(t)
	router := NewOracleRoutes(oracleInstance, zap.NewNop())
	mux := http.NewServeMux()
	router.RegisterRoutes(mux)

	burner, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("generate burner key: %v", err)
	}
	if _, err := oracleInstance.FundAddress(burner.Address, big.NewInt(1000), "test funding"); err != nil {
		t.Fatalf("fund burner: %v", err)
	}

	// Sign reason "evil" but request skill_id "s" (server derives skill-invocation:s).
	wrongReasonSig := signSkillBurnForTest(t, burner, burner.Address.String(), "100", "evil", 0)
	postSkillBurn(t, mux, burner.Address.String(), "s", "100", 0, wrongReasonSig, http.StatusBadRequest)

	if got := oracleInstance.GetNRNToken().GetBalance(burner.Address).String(); got != "1000" {
		t.Fatalf("balance = %s after mismatched-reason burn, want 1000", got)
	}
}

// TestLegacyDirectSkillBurnIsRemoved fails on any tree that still exposes the
// retired no-signature direct burn (token.NRN.BurnForSkillInvocation). It is
// the regression that distinguishes the fixed tree from the pre-fix tree.
func TestLegacyDirectSkillBurnIsRemoved(t *testing.T) {
	if _, ok := reflect.TypeOf((*token.NRN)(nil)).MethodByName("BurnForSkillInvocation"); ok {
		t.Fatal("token.NRN.BurnForSkillInvocation (no-signature direct burn) must not exist")
	}
}
