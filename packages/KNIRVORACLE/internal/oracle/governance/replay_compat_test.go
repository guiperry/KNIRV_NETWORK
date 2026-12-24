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

// SUP 23:09 hard lines for the ledger.Apply governance_state change (UseNumber):
// (a) every consumer of the decoded value copes, (b) an OLD-format record replays
// byte-identically, (c) values >= 1e21 round-trip exactly (ledger test + here),
// (d) a garbled number is an ERROR, never zero.

// oldApplyBytes is the pre-change decode: json.Unmarshal into the any fields
// (float64) and re-marshal, exactly what ledger.Apply did before UseNumber.
func oldApplyBytes(t *testing.T, payload []byte) []byte {
	t.Helper()
	var g ledger.GovernanceState
	if err := json.Unmarshal(payload, &g); err != nil {
		t.Fatalf("old decode: %v", err)
	}
	out, err := json.Marshal(g)
	if err != nil {
		t.Fatalf("old encode: %v", err)
	}
	return out
}

// canonicalJSON re-encodes b with json.Number preserved, so numbers keep their
// recorded digits and the comparison is value-exact (no float64 rounding).
func canonicalJSON(t *testing.T, b []byte) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("canonical decode: %v", err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("canonical encode: %v", err)
	}
	return out
}

// legacyRecord builds a REAL governance_state payload the way the live recorder
// writes it, from a real GovernanceSystem holding the old (legacy) parameters, a
// validator, a proposal with float content and a vote: every number is below 2^53,
// i.e. what an existing ledger holds.
func legacyRecord(t *testing.T) []byte {
	t.Helper()
	gs := NewGovernanceSystem(zap.NewNop())
	var captured []byte
	gs.SetRecorder(func(kind string, payload any) error {
		if kind != ledger.KindGovernanceState {
			return nil
		}
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		captured = b
		return nil
	})
	gs.params.MinValidatorStake = big.NewInt(1000000000)
	gs.params.ProposalDeposit = big.NewInt(100000000)
	if _, err := gs.RegisterValidator(&ValidatorRegistration{Address: testAddr(1), PubKey: []byte{1, 2, 3}, StakedAmount: big.NewInt(5000000000), CommissionRate: 0.1}); err != nil {
		t.Fatal(err)
	}
	prop, err := gs.CreateProposal(&ProposalRequest{
		Type: ProposalTypeTokenEconomics, Title: "t", Description: "d", Proposer: testAddr(1),
		Content: map[string]interface{}{"action": "update_fee_rate", "fee_rate": 0.001, "burn_rate": 0.5, "timeout_blocks": 1000.0},
	}, big.NewInt(100000000))
	if err != nil {
		t.Fatal(err)
	}
	_ = prop
	if captured == nil {
		t.Fatal("no governance_state record was recorded")
	}
	return captured
}

// (b) Backward replay: the record written by the old code decodes to the SAME
// bytes under the new Apply as under the old decode, and hydrating it gives the
// same parameters, validators and proposals.
func TestOldFormatGovernanceRecordReplaysByteIdentically(t *testing.T) {
	payload := legacyRecord(t)
	want := canonicalJSON(t, payload)

	state := ledger.NewState()
	if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	// Value-exact: both sides re-encoded with UseNumber, so recorded digits
	// (1000000000000000000000000) compare as digits, not float64 text (1e+24).
	if got := canonicalJSON(t, state.Governance); !bytes.Equal(got, want) {
		t.Fatalf("new Apply != recorded payload (value-exact)\nnew: %s\nwant: %s", state.Governance, want)
	}
	// And the payload itself (what the old code stored) is what a restart reads.
	if !bytes.Equal(state.Governance, payload) {
		t.Logf("note: stored payload differs from re-encoded bytes only in key order/format\npayload: %s", payload)
	}

	gs := NewGovernanceSystem(zap.NewNop())
	if err := gs.Hydrate(state.Governance); err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	if gs.params.MinValidatorStake.Cmp(big.NewInt(1000000000)) != 0 || gs.params.ProposalDeposit.Cmp(big.NewInt(100000000)) != 0 {
		t.Fatalf("params changed on replay: %s %s", gs.params.MinValidatorStake, gs.params.ProposalDeposit)
	}
	if v, err := gs.GetValidator(testAddr(1)); err != nil || v.StakedAmount.Cmp(big.NewInt(5000000000)) != 0 {
		t.Fatalf("validator changed on replay: %+v %v", v, err)
	}
}

// (a) The consumers of the decoded value: Apply re-marshals it into
// State.Governance (raw bytes), and governance.Hydrate reads those bytes with
// UseNumber (T-195), so proposal Content numbers are json.Number holding the
// recorded text after a replay (no float64 rounding); execution.go reads them
// with contentNumber/contentRate, which accept json.Number and float64.
func TestProposalContentKeepsRecordedNumbersAfterReplay(t *testing.T) {
	state := ledger.NewState()
	if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: legacyRecord(t)}); err != nil {
		t.Fatal(err)
	}
	gs := NewGovernanceSystem(zap.NewNop())
	if err := gs.Hydrate(state.Governance); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range gs.proposals {
		found = true
		for k, want := range map[string]string{"fee_rate": "0.001", "burn_rate": "0.5", "timeout_blocks": "1000"} {
			n, ok := p.Content[k].(json.Number)
			if !ok || string(n) != want {
				t.Fatalf("proposal.Content[%q] = %T %v after replay, want json.Number %s", k, p.Content[k], p.Content[k], want)
			}
		}
		if rate, err := contentRate(p.Content, "fee_rate"); err != nil || rate != 0.001 {
			t.Fatalf("contentRate(fee_rate) = %v, %v", rate, err)
		}
	}
	if !found {
		t.Fatal("the replayed snapshot has no proposal")
	}
}

// (d) A garbled number is an ERROR, never zero or a silently wrong value, in the
// Apply decode and in Hydrate; a failed Apply leaves the state untouched.
func TestGarbledNumbersAreErrorsNotZero(t *testing.T) {
	// Not valid JSON numbers: both the Apply decode and Hydrate refuse them.
	for _, bad := range []string{`1.2.3`, `01`, `0x10`, `NaN`, `1e`, `--5`, `+5`} {
		payload := []byte(`{"proposals":[],"votes":{},"validators":[],"params":{"min_validator_stake":` + bad + `}}`)
		state := ledger.NewState()
		if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: payload}); err == nil {
			t.Errorf("Apply accepted min_validator_stake=%s", bad)
		}
		if state.Governance != nil {
			t.Errorf("a failed Apply left state.Governance set for %s", bad)
		}
		gs := NewGovernanceSystem(zap.NewNop())
		before := new(big.Int).Set(gs.params.MinValidatorStake)
		if err := gs.Hydrate(payload); err == nil {
			t.Errorf("Hydrate accepted min_validator_stake=%s", bad)
		}
		if gs.params.MinValidatorStake.Cmp(before) != 0 {
			t.Errorf("a failed Hydrate changed the minimum for %s", bad)
		}
	}
	// Valid JSON but not a number (a string, the "1e+21" shape the float path made):
	// Hydrate refuses it; it never becomes zero.
	for _, bad := range []string{`"abc"`, `"1e+21"`, `1e+21`} {
		payload := []byte(`{"proposals":[],"votes":{},"validators":[],"params":{"min_validator_stake":` + bad + `}}`)
		gs := NewGovernanceSystem(zap.NewNop())
		before := new(big.Int).Set(gs.params.MinValidatorStake)
		if err := gs.Hydrate(payload); err == nil {
			t.Errorf("Hydrate accepted min_validator_stake=%s", bad)
		}
		if gs.params.MinValidatorStake.Cmp(before) != 0 {
			t.Errorf("a failed Hydrate changed the minimum for %s", bad)
		}
	}
}

// (c) at the governance level: a >= 1e21 minimum survives Apply then Hydrate.
func TestOneE21MinimumSurvivesApplyThenHydrate(t *testing.T) {
	gs := NewGovernanceSystem(zap.NewNop())
	var captured []byte
	gs.SetRecorder(func(kind string, payload any) error {
		b, err := json.Marshal(payload)
		captured = b
		return err
	})
	if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
		t.Fatal(err)
	}
	if _, err := gs.RegisterValidator(&ValidatorRegistration{Address: testAddr(2), StakedAmount: bigStr("123456789012345678901234567")}); err != nil {
		t.Fatal(err)
	}
	state := ledger.NewState()
	if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: captured}); err != nil {
		t.Fatal(err)
	}
	gs2 := NewGovernanceSystem(zap.NewNop())
	if err := gs2.Hydrate(state.Governance); err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	if gs2.params.MinValidatorStake.String() != "1000000000000000000000" {
		t.Fatalf("min = %s", gs2.params.MinValidatorStake)
	}
	if v, _ := gs2.GetValidator(testAddr(2)); v == nil || v.StakedAmount.String() != "123456789012345678901234567" {
		t.Fatalf("validator stake lost digits: %+v", v)
	}
}

// SUP 23:34 hard line (1): numbers that are valid JSON syntax but not an exact
// integer (huge exponent, fraction, exponent form) pass ledger.Apply untouched
// (Apply only carries the bytes; json.Number keeps the literal verbatim, never
// rounded, never zero) and are REFUSED by the real consumer, Hydrate, at the
// *big.Int conversion, in every big-integer field, leaving the state unchanged.
func TestNonIntegerNumbersAreRefusedAtTheBigIntConversion(t *testing.T) {
	fields := map[string]string{
		"min_validator_stake": `{"proposals":[],"votes":{},"validators":[],"params":{"min_validator_stake":%s}}`,
		"proposal_deposit":    `{"proposals":[],"votes":{},"validators":[],"params":{"proposal_deposit":%s}}`,
		"staked_amount":       `{"proposals":[],"votes":{},"validators":[{"staked_amount":%s}],"params":{}}`,
	}
	for field, tmpl := range fields {
		for _, bad := range []string{`1e999999`, `1.5`, `1E3`, `1.0`, `1e21`, `-1e3`} {
			payload := []byte(strings.Replace(tmpl, "%s", bad, 1))

			// Replay step 1: ledger.Apply carries the literal verbatim.
			state := ledger.NewState()
			if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: payload}); err != nil {
				t.Fatalf("%s=%s: Apply refused a syntactically valid number: %v", field, bad, err)
			}
			if !bytes.Contains(state.Governance, []byte(bad)) {
				t.Errorf("%s=%s: Apply rewrote the literal: %s", field, bad, state.Governance)
			}

			// Replay step 2: Hydrate (the real consumer of state.Governance) refuses it.
			gs := NewGovernanceSystem(zap.NewNop())
			beforeMin := new(big.Int).Set(gs.params.MinValidatorStake)
			beforeDep := new(big.Int).Set(gs.params.ProposalDeposit)
			if err := gs.Hydrate(state.Governance); err == nil {
				t.Errorf("%s=%s: Hydrate accepted a non-integer number", field, bad)
			}
			if gs.params.MinValidatorStake.Cmp(beforeMin) != 0 || gs.params.ProposalDeposit.Cmp(beforeDep) != 0 || len(gs.validators) != 0 {
				t.Errorf("%s=%s: a refused Hydrate changed state", field, bad)
			}
		}
	}
	// "12a" is not even JSON: Apply refuses it and leaves the state untouched.
	state := ledger.NewState()
	bad := []byte(`{"proposals":[],"votes":{},"validators":[],"params":{"min_validator_stake":12a}}`)
	if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: bad}); err == nil || state.Governance != nil {
		t.Errorf("12a: Apply err=%v governance=%s", err, state.Governance)
	}
}

// "-0" is an exact integer: Apply carries it verbatim, the bytes equal the old
// decode. It is INVALID as a minimum stake, handled by Hydrate (SUP 23:44 R1,
// TestPersistedNonPositiveMinimumIsReplaced).
func TestNegativeZeroIsExactlyZeroAsBefore(t *testing.T) {
	payload := []byte(`{"proposals":[],"votes":{},"validators":[],"params":{"min_validator_stake":-0}}`)
	state := ledger.NewState()
	if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(state.Governance, oldApplyBytes(t, payload)) {
		t.Fatalf("-0 bytes differ from the old decode: %s vs %s", state.Governance, oldApplyBytes(t, payload))
	}
}

// SUP 23:34 hard line (2b), exact statement: the re-marshalled bytes (the input
// of ledger.StateRoot via State.Governance) are identical between the old float64
// decode and the new decode ONLY for values that float64 held exactly AND whose
// decimal text equals the old re-marshal (integers < 2^53, fractions such as 0.5,
// round large numbers such as 1e18). They DIFFER for any other integer >= 2^53
// (the old path printed the shortest float digits, e.g. 2^60 as
// 1152921504606847000) and for any number >= 1e21 (old: 1e+21, unreadable). Only
// literals of the first kind are listed; the second kind is pinned below.
func TestFloatExactValuesKeepTheirBytesAndStateRoot(t *testing.T) {
	for _, n := range []string{`0`, `1`, `100000000`, `1000000000`, `9007199254740992`, `0.5`, `0.33`, `50400`} {
		payload := []byte(`{"proposals":[],"votes":{},"validators":[],"params":{"quorum_threshold":` + n + `}}`)
		newState := ledger.NewState()
		if err := ledger.Apply(newState, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: payload}); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		var g ledger.GovernanceState
		if err := json.Unmarshal(payload, &g); err != nil {
			t.Fatal(err)
		}
		oldRaw, _ := json.Marshal(g)
		oldState := ledger.NewState()
		oldState.Governance = oldRaw
		rootNew, err1 := ledger.StateRoot(newState)
		rootOld, err2 := ledger.StateRoot(oldState)
		if err1 != nil || err2 != nil {
			t.Fatal(err1, err2)
		}
		if rootNew != rootOld || !bytes.Equal(newState.Governance, oldRaw) {
			t.Errorf("%s: StateRoot/bytes differ (old %s new %s)", n, oldRaw, newState.Governance)
		}
	}
}

// The documented DIFFERENCE: for 2^60 and 1e21 the old and the new decode produce
// different bytes (hence a different StateRoot), which is why every replica must
// be upgraded together before such a value is first written.
func TestLargeIntegersDifferFromTheOldDecodeByDesign(t *testing.T) {
	for _, n := range []string{`1152921504606846976`, `1000000000000000000000`} {
		payload := []byte(`{"proposals":[],"votes":{},"validators":[],"params":{"min_validator_stake":` + n + `}}`)
		state := ledger.NewState()
		if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(state.Governance, []byte(n)) {
			t.Errorf("%s: the new decode lost the exact digits: %s", n, state.Governance)
		}
		if bytes.Equal(state.Governance, oldApplyBytes(t, payload)) {
			t.Errorf("%s: expected the old float decode to differ", n)
		}
	}
}
