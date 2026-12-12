package routes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/governance"
	"go.uber.org/zap"
)

// TestSignedProposalPostKeepsExactAmounts drives the API create entry end to
// end (T-195, SUP 04:20): a client signs a network-parameter proposal that
// restates min_validator_stake as 10^21 (plain digits, past 2^53) and POSTs it
// to /oracle/v3/governance/proposals. The handler must decode Content with
// UseNumber: the deposit signature is verified over the proposal re-marshalled
// from the decoded body, so a float64 decode would print "1e+21" and the
// signature would no longer match; the stored Content must keep the exact
// text; and executing the proposal must write exactly 10^21.
func TestSignedProposalPostKeepsExactAmounts(t *testing.T) {
	oracleInstance := newTestOracle(t)
	router := NewOracleRoutes(oracleInstance, zap.NewNop())
	mux := http.NewServeMux()
	router.RegisterRoutes(mux)
	gs := oracleInstance.GetGovernanceSystem()

	proposer, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatalf("generate proposer key: %v", err)
	}
	deposit := new(big.Int).Set(gs.GetNetworkParameters().ProposalDeposit)
	if _, err := oracleInstance.FundAddress(proposer.Address, deposit, "proposal deposit"); err != nil {
		t.Fatalf("fund proposer: %v", err)
	}
	nonce := oracleInstance.GetNRNToken().GetNonce(proposer.Address)

	// Restate the live parameters, with min_validator_stake as exact digits.
	const exactStake = "1000000000000000000000" // 10^21
	current, err := json.Marshal(gs.GetNetworkParameters())
	if err != nil {
		t.Fatalf("marshal parameters: %v", err)
	}
	var params map[string]interface{}
	dec := json.NewDecoder(bytes.NewReader(current))
	dec.UseNumber()
	if err := dec.Decode(&params); err != nil {
		t.Fatalf("decode parameters: %v", err)
	}
	params["min_validator_stake"] = json.Number(exactStake)

	request := governance.ProposalRequest{
		Type:        governance.ProposalTypeNetworkParameter,
		Title:       "restate min validator stake",
		Description: "min_validator_stake 10^21 as exact digits",
		Proposer:    proposer.Address,
		Content:     map[string]interface{}{"parameters": params},
	}
	depositText := deposit.String()
	// The client signs the same bytes the handler re-marshals from its decode.
	payload, err := json.Marshal(struct {
		Proposal governance.ProposalRequest `json:"proposal"`
		Deposit  string                     `json:"deposit"`
		Nonce    uint64                     `json:"nonce"`
	}{request, depositText, nonce})
	if err != nil {
		t.Fatalf("marshal authorization payload: %v", err)
	}
	if !bytes.Contains(payload, []byte(`"min_validator_stake":`+exactStake)) {
		t.Fatalf("payload does not carry the exact digits: %s", payload)
	}
	signature := signEnvelopeForTest(t, proposer, "oracle-governance-proposal", fmt.Sprint(nonce), payload)

	body, err := json.Marshal(map[string]interface{}{
		"proposal":  request,
		"deposit":   depositText,
		"nonce":     nonce,
		"signature": signature,
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/oracle/v3/governance/proposals", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST proposal status = %d, want %d, body = %s", rec.Code, http.StatusCreated, rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("created proposal id: %v, body = %s", err, rec.Body.String())
	}

	// The stored Content keeps the client's exact text, not a float64.
	stored, err := gs.GetProposal(created.ID)
	if err != nil {
		t.Fatalf("get proposal: %v", err)
	}
	storedParams, ok := stored.Content["parameters"].(map[string]interface{})
	if !ok {
		t.Fatalf("stored parameters = %T, want a map", stored.Content["parameters"])
	}
	if got, ok := storedParams["min_validator_stake"].(json.Number); !ok || string(got) != exactStake {
		t.Fatalf("stored min_validator_stake = %T %v, want json.Number %s", storedParams["min_validator_stake"], storedParams["min_validator_stake"], exactStake)
	}

	// Execute it (the vote itself is not under test): exactly 10^21 is written.
	stored.Status = governance.ProposalStatusPassed
	if err := gs.ExecuteProposal(created.ID, governance.NewExecutionHandler()); err != nil {
		t.Fatalf("execute proposal: %v", err)
	}
	if got := gs.GetNetworkParameters().MinValidatorStake.String(); got != exactStake {
		t.Fatalf("min_validator_stake after execution = %s, want %s", got, exactStake)
	}
	if executed, _ := gs.GetProposal(created.ID); executed.Status != governance.ProposalStatusExecuted {
		t.Fatalf("proposal status = %v, want executed", executed.Status)
	}
}
