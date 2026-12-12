package governance

import (
	"bytes"
	"encoding/json"
	"math/big"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"go.uber.org/zap"
)

// T-195 (U2b + fix B): proposal Content numbers are json.Number after the API
// decode and after Hydrate (UseNumber), float64 only from in-process callers.
// These tests pin how the executors read them: bounds are explicit, both forms
// are accepted, amounts keep their exact digits, and a non-integer or garbled
// value for an integer field is refused with nothing written.

func TestContentRatesAcceptFloatAndJSONNumberWithinBounds(t *testing.T) {
	cases := []struct {
		action, key string
		read        func(p *NetworkParameters) float64
	}{
		{"update_fee_rate", "fee_rate", func(p *NetworkParameters) float64 { return p.BaseFeeRate }},
		{"update_burn_rate", "burn_rate", func(p *NetworkParameters) float64 { return p.BurnRate }},
		{"update_reward_rate", "reward_rate", func(p *NetworkParameters) float64 { return p.RewardRate }},
	}
	for _, c := range cases {
		for _, ok := range []struct {
			value interface{}
			want  float64
		}{{0.25, 0.25}, {json.Number("0.75"), 0.75}, {0.0, 0}, {1.0, 1}} {
			gs := NewGovernanceSystem(zap.NewNop())
			content := map[string]interface{}{"action": c.action, c.key: ok.value}
			if err := gs.executeTokenEconomicsProposal(&Proposal{ID: "p", Content: content}); err != nil {
				t.Fatalf("%s=%v refused: %v", c.key, ok.value, err)
			}
			if got := c.read(gs.params); got != ok.want {
				t.Fatalf("%s=%v set %v, want %v", c.key, ok.value, got, ok.want)
			}
		}
		for _, bad := range []interface{}{1.5, -0.1, json.Number("1e999999"), json.Number("abc"), "0.5", nil} {
			gs := NewGovernanceSystem(zap.NewNop())
			before := c.read(gs.params)
			content := map[string]interface{}{"action": c.action}
			if bad != nil {
				content[c.key] = bad
			}
			err := gs.executeTokenEconomicsProposal(&Proposal{ID: "p", Content: content})
			if err == nil || !strings.Contains(err.Error(), c.key) {
				t.Fatalf("%s=%#v: err = %v, want a refusal naming the field", c.key, bad, err)
			}
			if c.read(gs.params) != before {
				t.Fatalf("%s=%#v: a refused proposal changed the parameter", c.key, bad)
			}
		}
	}
}

func TestTimeoutBlocksIsAnExactWholeNumber(t *testing.T) {
	for _, ok := range []struct {
		value interface{}
		want  uint64
	}{
		{100.0, 100},
		{json.Number("250"), 250},
		{float64(1 << 53), 1 << 53},
		// json.Number is parsed exactly from its text (SUP 04:05 N3): 2^53+1
		// stays 2^53+1 (a float path would round it to 2^53), up to 2^64-1.
		{json.Number("9007199254740993"), 9007199254740993},
		{json.Number("18446744073709551615"), 18446744073709551615},
	} {
		gs := NewGovernanceSystem(zap.NewNop())
		content := map[string]interface{}{"action": "update_timeout", "timeout_blocks": ok.value}
		if err := gs.executeCrossChainConfigProposal(&Proposal{ID: "p", Content: content}); err != nil {
			t.Fatalf("timeout_blocks=%v refused: %v", ok.value, err)
		}
		if gs.params.IBCTimeoutBlocks != ok.want {
			t.Fatalf("timeout_blocks=%v set %d, want %d", ok.value, gs.params.IBCTimeoutBlocks, ok.want)
		}
	}
	for _, bad := range []struct {
		value interface{}
		why   string
	}{
		{0.0, "must be positive"},
		{-5.0, "must be positive"},
		{1.5, "whole number"},        // was truncated to 1
		{9007199254740994.0, "2^53"}, // 2^53+2: past the exact range
		{1e30, "2^53"},               // was an undefined uint64 conversion
		{"100", "timeout_blocks not found or invalid"},
		// json.Number: whole-number text only, never rounded.
		{json.Number("0"), "must be positive"},
		{json.Number("-5"), "whole number"},
		{json.Number("1.5"), "whole number"},
		{json.Number("1e3"), "whole number"},
		{json.Number("18446744073709551616"), "whole number"}, // 2^64: out of range
		{json.Number("1e999999"), "whole number"},
	} {
		gs := NewGovernanceSystem(zap.NewNop())
		before := gs.params.IBCTimeoutBlocks
		content := map[string]interface{}{"action": "update_timeout", "timeout_blocks": bad.value}
		err := gs.executeCrossChainConfigProposal(&Proposal{ID: "p", Content: content})
		if err == nil || !strings.Contains(err.Error(), bad.why) {
			t.Fatalf("timeout_blocks=%#v: err = %v, want %q", bad.value, err, bad.why)
		}
		if gs.params.IBCTimeoutBlocks != before {
			t.Fatalf("timeout_blocks=%#v: a refused proposal changed the parameter", bad.value)
		}
	}
}

// paramsContent returns the current default parameters with the given fields
// overridden by raw JSON literals, decoded the way the API and Hydrate decode
// Content (UseNumber), or as float64 when floats is true (in-process callers).
func paramsContent(t *testing.T, overrides map[string]string, floats bool) map[string]interface{} {
	t.Helper()
	raw, err := json.Marshal(DefaultNetworkParameters())
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for k, v := range overrides {
		m[k] = json.RawMessage(v)
	}
	raw, err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]interface{}
	if floats {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if err := unmarshalUseNumber(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func mustBig(t *testing.T, s string) *big.Int {
	t.Helper()
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		t.Fatalf("bad big %q", s)
	}
	return n
}

// SUP 03:53 (B): a parameter proposal restating min_validator_stake 10^21 and
// proposal_deposit 10^20 executes and writes exactly those values, whether its
// Content holds json.Number (API, Hydrate) or float64 (in-process caller).
func TestParameterProposalWritesExactBigAmounts(t *testing.T) {
	overrides := map[string]string{
		"min_validator_stake": "1000000000000000000000",
		"proposal_deposit":    "100000000000000000000",
	}
	for _, floats := range []bool{false, true} {
		gs := NewGovernanceSystem(zap.NewNop())
		content := map[string]interface{}{"parameters": paramsContent(t, overrides, floats)}
		if err := gs.executeNetworkParameterProposal(&Proposal{ID: "p", Content: content}); err != nil {
			t.Fatalf("floats=%v: restating 10^21 / 10^20 refused: %v", floats, err)
		}
		if gs.params.MinValidatorStake.Cmp(mustBig(t, overrides["min_validator_stake"])) != 0 {
			t.Fatalf("floats=%v: min = %s, want 10^21", floats, gs.params.MinValidatorStake)
		}
		if gs.params.ProposalDeposit.Cmp(mustBig(t, overrides["proposal_deposit"])) != 0 {
			t.Fatalf("floats=%v: deposit = %s, want 10^20", floats, gs.params.ProposalDeposit)
		}
	}
	// A json.Number amount that float64 would round keeps every digit: 2^53+1
	// and 10^21+1 (float64 holds neither).
	gs := NewGovernanceSystem(zap.NewNop())
	content := map[string]interface{}{"parameters": paramsContent(t, map[string]string{
		"min_validator_stake": "1000000000000000000001", "proposal_deposit": "9007199254740993",
	}, false)}
	if err := gs.executeNetworkParameterProposal(&Proposal{ID: "p", Content: content}); err != nil {
		t.Fatal(err)
	}
	if gs.params.MinValidatorStake.String() != "1000000000000000000001" || gs.params.ProposalDeposit.String() != "9007199254740993" {
		t.Fatalf("exact digits lost: min %s deposit %s", gs.params.MinValidatorStake, gs.params.ProposalDeposit)
	}
	// A uint64 parameter written as json.Number decodes exactly too: 2^53+1.
	gs = NewGovernanceSystem(zap.NewNop())
	content = map[string]interface{}{"parameters": paramsContent(t, map[string]string{"voting_period": "9007199254740993", "ibc_timeout_blocks": "9007199254740993"}, false)}
	if err := gs.executeNetworkParameterProposal(&Proposal{ID: "p", Content: content}); err != nil {
		t.Fatal(err)
	}
	if gs.params.VotingPeriod != 9007199254740993 || gs.params.IBCTimeoutBlocks != 9007199254740993 {
		t.Fatalf("uint64 parameters rounded: voting_period %d ibc_timeout_blocks %d", gs.params.VotingPeriod, gs.params.IBCTimeoutBlocks)
	}
}

// The end-to-end replay path: a proposal created with exact Content is
// recorded, replayed through ledger.Apply and Hydrate, and still executes to the
// exact amount; the restated big values never pass through float64.
func TestParameterProposalSurvivesReplayExactly(t *testing.T) {
	gs := NewGovernanceSystem(zap.NewNop())
	var captured []byte
	gs.SetRecorder(func(kind string, payload any) error {
		if kind == ledger.KindGovernanceState {
			b, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			captured = b
		}
		return nil
	})
	params := paramsContent(t, map[string]string{"min_validator_stake": "1000000000000000000000", "proposal_deposit": "100000000000000000000"}, false)
	prop, err := gs.CreateProposal(&ProposalRequest{
		Type: ProposalTypeNetworkParameter, Title: "t", Description: "d", Proposer: testAddr(1),
		Content: map[string]interface{}{"parameters": params},
	}, new(big.Int).Set(gs.params.ProposalDeposit))
	if err != nil {
		t.Fatal(err)
	}
	if captured == nil || !bytes.Contains(captured, []byte(`"min_validator_stake":1000000000000000000000`)) {
		t.Fatalf("recorded snapshot lost the exact amount: %s", captured)
	}

	state := ledger.NewState()
	if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: captured}); err != nil {
		t.Fatal(err)
	}
	replayed := NewGovernanceSystem(zap.NewNop())
	if err := replayed.Hydrate(state.Governance); err != nil {
		t.Fatal(err)
	}
	p := replayed.proposals[prop.ID]
	if p == nil {
		t.Fatal("proposal missing after replay")
	}
	inner, _ := p.Content["parameters"].(map[string]interface{})
	if n, ok := inner["min_validator_stake"].(json.Number); !ok || string(n) != "1000000000000000000000" {
		t.Fatalf("after replay min_validator_stake = %T %v, want json.Number 10^21", inner["min_validator_stake"], inner["min_validator_stake"])
	}
	if err := replayed.executeNetworkParameterProposal(p); err != nil {
		t.Fatalf("replayed proposal refused: %v", err)
	}
	if replayed.params.MinValidatorStake.String() != "1000000000000000000000" || replayed.params.ProposalDeposit.String() != "100000000000000000000" {
		t.Fatalf("replayed execution wrote min %s deposit %s", replayed.params.MinValidatorStake, replayed.params.ProposalDeposit)
	}
}

// An old record (small numbers, as every existing ledger holds) replays to the
// same bytes: Hydrate with UseNumber, then a fresh snapshot, equals the stored
// State.Governance byte for byte, so the StateRoot is unchanged.
func TestSmallValueProposalReplaysByteIdentical(t *testing.T) {
	gs := NewGovernanceSystem(zap.NewNop())
	var captured []byte
	gs.SetRecorder(func(kind string, payload any) error {
		if kind == ledger.KindGovernanceState {
			b, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			captured = b
		}
		return nil
	})
	if _, err := gs.CreateProposal(&ProposalRequest{
		Type: ProposalTypeTokenEconomics, Title: "t", Description: "d", Proposer: testAddr(1),
		Content: map[string]interface{}{"action": "update_fee_rate", "fee_rate": 0.001, "burn_rate": 0.5, "timeout_blocks": 1000.0, "note": "x"},
	}, new(big.Int).Set(gs.params.ProposalDeposit)); err != nil {
		t.Fatal(err)
	}
	state := ledger.NewState()
	if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: captured}); err != nil {
		t.Fatal(err)
	}
	rootBefore, err := ledger.StateRoot(state)
	if err != nil {
		t.Fatal(err)
	}

	replayed := NewGovernanceSystem(zap.NewNop())
	if err := replayed.Hydrate(state.Governance); err != nil {
		t.Fatal(err)
	}
	replayed.mu.Lock()
	snap := replayed.exportLocked()
	replayed.mu.Unlock()
	again, err := json.Marshal(ledger.GovernanceState{Proposals: snap.Proposals, Votes: snap.Votes, Validators: snap.Validators, Params: snap.Params})
	if err != nil {
		t.Fatal(err)
	}
	state2 := ledger.NewState()
	if err := ledger.Apply(state2, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: again}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(state2.Governance, state.Governance) {
		t.Fatalf("replayed snapshot bytes differ:\n%s\n%s", state.Governance, state2.Governance)
	}
	rootAfter, err := ledger.StateRoot(state2)
	if err != nil {
		t.Fatal(err)
	}
	if rootAfter != rootBefore {
		t.Fatalf("StateRoot changed on replay: %s -> %s", rootBefore, rootAfter)
	}
}

// Non-integer and garbled values for integer fields are refused with an error
// and nothing is written (same rule as T-181 (d)).
func TestParameterProposalRefusesNonIntegerAndGarbledAmounts(t *testing.T) {
	for _, bad := range []json.Number{"1.5", "1e999999", "12a", "1e21", "-"} {
		gs := NewGovernanceSystem(zap.NewNop())
		before := *gs.params
		beforeMin := new(big.Int).Set(gs.params.MinValidatorStake)
		params := paramsContent(t, nil, false)
		params["min_validator_stake"] = bad
		err := gs.executeNetworkParameterProposal(&Proposal{ID: "p", Content: map[string]interface{}{"parameters": params}})
		if err == nil {
			t.Fatalf("min_validator_stake=%s accepted", bad)
		}
		if gs.params.MinValidatorStake.Cmp(beforeMin) != 0 || gs.params.BaseFeeRate != before.BaseFeeRate || gs.params.VotingPeriod != before.VotingPeriod {
			t.Fatalf("min_validator_stake=%s: a refused proposal changed the parameters", bad)
		}
	}
	// a fraction in a uint64 field is refused too.
	gs := NewGovernanceSystem(zap.NewNop())
	params := paramsContent(t, map[string]string{"voting_period": "1.5"}, false)
	if err := gs.executeNetworkParameterProposal(&Proposal{ID: "p", Content: map[string]interface{}{"parameters": params}}); err == nil {
		t.Fatal("voting_period=1.5 accepted")
	}
	// garbled JSON never reaches Content: Hydrate refuses it, nothing installed.
	replayed := NewGovernanceSystem(zap.NewNop())
	if err := replayed.Hydrate([]byte(`{"proposals":[{"id":"p1","content":{"x":12a}}],"votes":{},"validators":[],"params":null}`)); err == nil {
		t.Fatal("Hydrate accepted 12a")
	}
	if len(replayed.proposals) != 0 {
		t.Fatal("a refused Hydrate installed a proposal")
	}
	// trailing data after the snapshot is refused (as json.Unmarshal did).
	if err := replayed.Hydrate([]byte(`{"proposals":[],"votes":{},"validators":[],"params":null} {}`)); err == nil {
		t.Fatal("Hydrate accepted trailing data")
	}
}

// 1e999999 in Content is no longer a restart failure: Hydrate keeps it as
// json.Number (the recorded text), and executing the proposal refuses it, with
// nothing written (N2 of V_T183_U1U2_t2g).
func TestHugeContentNumberLoadsAndIsRefusedAtExecution(t *testing.T) {
	payload := []byte(`{"proposals":[{"id":"p1","content":{"action":"update_fee_rate","fee_rate":1e999999}}],"votes":{},"validators":[],"params":null}`)
	state := ledger.NewState()
	if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: payload}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	gs := NewGovernanceSystem(zap.NewNop())
	if err := gs.Hydrate(state.Governance); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	p := gs.proposals["p1"]
	if p == nil {
		t.Fatal("proposal missing after Hydrate")
	}
	if n, ok := p.Content["fee_rate"].(json.Number); !ok || string(n) != "1e999999" {
		t.Fatalf("fee_rate = %T %v, want json.Number 1e999999", p.Content["fee_rate"], p.Content["fee_rate"])
	}
	before := gs.params.BaseFeeRate
	if err := gs.executeTokenEconomicsProposal(p); err == nil || !strings.Contains(err.Error(), "fee_rate") {
		t.Fatalf("executing fee_rate=1e999999: err = %v", err)
	}
	if gs.params.BaseFeeRate != before {
		t.Fatal("a refused proposal changed the fee rate")
	}
}

// A validator-set proposal carries a stake >= 1e21 (the 1000 NRN minimum) the
// same way: exact from json.Number, and from float64 via its exact integer text.
func TestValidatorProposalCarriesExactStake(t *testing.T) {
	reg, err := json.Marshal(ValidatorRegistration{Address: testAddr(2), PubKey: []byte{4, 5, 6}, StakedAmount: mustBig(t, "2000000000000000000000"), CommissionRate: 0.1})
	if err != nil {
		t.Fatal(err)
	}
	for _, floats := range []bool{false, true} {
		var data map[string]interface{}
		if floats {
			if err := json.Unmarshal(reg, &data); err != nil {
				t.Fatal(err)
			}
		} else if err := unmarshalUseNumber(reg, &data); err != nil {
			t.Fatal(err)
		}
		gs := NewGovernanceSystem(zap.NewNop())
		if err := gs.executeValidatorSetProposal(&Proposal{ID: "p", Content: map[string]interface{}{"action": "add", "validator": data}}); err != nil {
			t.Fatalf("floats=%v: validator proposal refused: %v", floats, err)
		}
		v, err := gs.GetValidator(testAddr(2))
		if err != nil || v.StakedAmount.String() != "2000000000000000000000" {
			t.Fatalf("floats=%v: stake = %v (%v), want 2*10^21", floats, v, err)
		}
	}
}

// exactNumbers rewrites only whole float64 values of 2^53 or more, and copies.
func TestExactNumbersRewritesOnlyLargeFloats(t *testing.T) {
	in := map[string]interface{}{"a": 1e21, "b": 0.5, "c": []interface{}{float64(1 << 60), 3.0}, "d": json.Number("7"), "e": "s"}
	out := exactNumbers(in).(map[string]interface{})
	if out["a"] != json.Number("1000000000000000000000") || out["b"] != 0.5 || out["d"] != json.Number("7") || out["e"] != "s" {
		t.Fatalf("exactNumbers = %#v", out)
	}
	list := out["c"].([]interface{})
	if list[0] != json.Number("1152921504606846976") || list[1] != 3.0 {
		t.Fatalf("exactNumbers list = %#v", list)
	}
	if in["a"] != 1e21 {
		t.Fatal("exactNumbers mutated its input")
	}
}
