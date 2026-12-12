package ledger

import (
	"encoding/json"
	"strings"
	"testing"
)

// A governance snapshot carries big.Int amounts as JSON numbers. Apply must keep
// their digits verbatim: through a float64 an amount of 1e21 or more would come
// out as "1e+21" (unreadable as a big.Int, so a restart could not hydrate
// governance) and one above 2^53 would be rounded.
func TestGovernanceStateKeepsBigIntegersExactly(t *testing.T) {
	const min = "1000000000000000000000"        // 1000 NRN at 18 decimals = 1e21
	const stake = "123456789012345678901234567" // far above 2^53 and 1e21
	payload := json.RawMessage(`{"proposals":[],"votes":{},"validators":[{"staked_amount":` + stake + `}],"params":{"min_validator_stake":` + min + `,"quorum_threshold":0.33}}`)
	state := NewState()
	if err := Apply(state, Record{Seq: 1, Kind: KindGovernanceState, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	got := string(state.Governance)
	for _, want := range []string{`"min_validator_stake":` + min, `"staked_amount":` + stake, `"quorum_threshold":0.33`} {
		if !strings.Contains(got, want) {
			t.Fatalf("state.Governance lost %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "e+") {
		t.Fatalf("state.Governance has an exponent number:\n%s", got)
	}
}

// Like json.Unmarshal before the UseNumber change, a governance_state payload
// with data after the JSON value is an error, and the state is left untouched.
func TestGovernanceStateRejectsTrailingData(t *testing.T) {
	for _, tail := range []string{`{}`, ` 7`, `,`, `garbage`} {
		payload := json.RawMessage(`{"proposals":[],"votes":{},"validators":[],"params":{}}` + tail)
		state := NewState()
		if err := Apply(state, Record{Seq: 1, Kind: KindGovernanceState, Payload: payload}); err == nil {
			t.Errorf("trailing %q accepted", tail)
		}
		if state.Governance != nil {
			t.Errorf("a failed Apply left state.Governance set for trailing %q", tail)
		}
	}
	// Trailing whitespace is not data.
	ok := json.RawMessage(`{"proposals":[],"votes":{},"validators":[],"params":{}}` + "\n ")
	if err := Apply(NewState(), Record{Seq: 1, Kind: KindGovernanceState, Payload: ok}); err != nil {
		t.Errorf("trailing whitespace refused: %v", err)
	}
}
