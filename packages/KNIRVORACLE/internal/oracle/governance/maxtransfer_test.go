package governance

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// Q506 diff 3: the maximum transfer amount is 1,000,000 whole NRN x
// 10^Decimals() (big.Int). A persisted value migrates ONLY when it is exactly the
// old default 1000000000000 (1e12); any other persisted value is kept with a
// warning; an absent / zero / negative persisted value is replaced and logged
// once as an error; governance can never set it to <= 0.

const wantMaxTransfer = "1000000000000000000000000" // 1,000,000 x 10^18 = 1e24

func TestDefaultMaxTransferIs1MNRNAt18Decimals(t *testing.T) {
	got := DefaultNetworkParameters().MaxTransferAmount
	if want := bigStr(wantMaxTransfer); got.Cmp(want) != 0 {
		t.Fatalf("default MaxTransferAmount = %s, want %s", got, want)
	}
	if got.Cmp(big.NewInt(1000000000000)) == 0 {
		t.Fatal("default is still the legacy 1e12 literal")
	}
	if MinValidatorStakeBaseUnits(1000000, 6).String() != "1000000000000" || MinValidatorStakeBaseUnits(1000000, 18).String() != wantMaxTransfer {
		t.Fatal("helper does not scale by decimals")
	}
	// MinTransferAmount is deliberately left alone.
	if DefaultNetworkParameters().MinTransferAmount.Cmp(big.NewInt(100)) != 0 {
		t.Fatal("MinTransferAmount changed")
	}
}

func TestSetMaxTransferNRNRejectsZeroAndKeepsTheValue(t *testing.T) {
	gs := newGS(t)
	before := new(big.Int).Set(gs.params.MaxTransferAmount)
	if err := gs.SetMaxTransferNRN(0, 18); err == nil {
		t.Fatal("zero maximum accepted")
	}
	if gs.params.MaxTransferAmount.Cmp(before) != 0 {
		t.Fatal("a refused call changed the maximum")
	}
	if err := gs.SetMaxTransferNRN(5, 18); err != nil {
		t.Fatal(err)
	}
	if gs.params.MaxTransferAmount.String() != "5000000000000000000" {
		t.Fatalf("set value = %s", gs.params.MaxTransferAmount)
	}
}

func TestMaxTransferHydrationCases(t *testing.T) {
	configured := bigStr(wantMaxTransfer)
	legacy := big.NewInt(1000000000000)

	// hydrated old default: migrates, logged once with old and new.
	gs, logs := newObservedGS(t)
	if err := gs.SetMaxTransferNRN(1000000, 18); err != nil {
		t.Fatal(err)
	}
	hydrateWithParams(t, gs, func(p *NetworkParameters) { p.MaxTransferAmount = new(big.Int).Set(legacy) })
	if gs.params.MaxTransferAmount.Cmp(configured) != 0 {
		t.Fatalf("legacy maximum kept: %s", gs.params.MaxTransferAmount)
	}
	mig := logs.FilterMessageSnippet("max transfer amount migrated from the legacy").All()
	if len(mig) != 1 {
		t.Fatalf("migration log lines = %d, want 1", len(mig))
	}
	if f := mig[0].ContextMap(); f["old"] != "1000000000000" || f["new"] != configured.String() {
		t.Fatalf("migration log fields = %v", f)
	}

	// restart idempotent.
	gs2, logs2 := newObservedGS(t)
	if err := gs2.SetMaxTransferNRN(1000000, 18); err != nil {
		t.Fatal(err)
	}
	hydrateWithParams(t, gs2, func(p *NetworkParameters) { p.MaxTransferAmount = new(big.Int).Set(gs.params.MaxTransferAmount) })
	if gs2.params.MaxTransferAmount.Cmp(configured) != 0 || logs2.Len() != 0 {
		t.Fatalf("restart not idempotent: %s, %d log lines", gs2.params.MaxTransferAmount, logs2.Len())
	}

	// custom values on both sides of the old default and far away: kept, one
	// warning, never rewritten.
	for _, custom := range []string{"1000000000001", "999999999999", "5000000000000000000", "2000000000000000000000000", "1"} {
		gs, logs := newObservedGS(t)
		if err := gs.SetMaxTransferNRN(1000000, 18); err != nil {
			t.Fatal(err)
		}
		v := bigStr(custom)
		hydrateWithParams(t, gs, func(p *NetworkParameters) { p.MaxTransferAmount = new(big.Int).Set(v) })
		if gs.params.MaxTransferAmount.Cmp(v) != 0 {
			t.Fatalf("custom %s rewritten to %s", custom, gs.params.MaxTransferAmount)
		}
		if n := len(logs.FilterMessageSnippet("keeping the persisted").All()); n != 1 {
			t.Fatalf("custom %s: warning lines = %d, want 1", custom, n)
		}
		if n := len(logs.FilterMessageSnippet("migrated from the legacy").All()); n != 0 {
			t.Fatalf("custom %s logged as migrated", custom)
		}
	}

	// equal to the configured default: kept, silent.
	gs, logs = newObservedGS(t)
	if err := gs.SetMaxTransferNRN(1000000, 18); err != nil {
		t.Fatal(err)
	}
	hydrateWithParams(t, gs, func(p *NetworkParameters) { p.MaxTransferAmount = new(big.Int).Set(configured) })
	if logs.Len() != 0 {
		t.Fatalf("an equal persisted value logged: %v", logs.All())
	}

	// nothing configured (hand-built system): Hydrate never rewrites a positive value.
	gs = newGS(t)
	hydrateWithParams(t, gs, func(p *NetworkParameters) { p.MaxTransferAmount = new(big.Int).Set(legacy) })
	if gs.params.MaxTransferAmount.Cmp(legacy) != 0 {
		t.Fatalf("Hydrate changed the maximum with nothing configured: %s", gs.params.MaxTransferAmount)
	}
}

// The three limits migrate independently: each field only on its OWN old default.
func TestMaxTransferMigratesIndependentlyOfTheOtherLimits(t *testing.T) {
	gs, logs := newObservedGS(t)
	if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
		t.Fatal(err)
	}
	if err := gs.SetProposalDepositNRN(100, 18); err != nil {
		t.Fatal(err)
	}
	if err := gs.SetMaxTransferNRN(1000000, 18); err != nil {
		t.Fatal(err)
	}
	customDep := bigStr("7000000000000000000")
	hydrateWithParams(t, gs, func(p *NetworkParameters) {
		p.MinValidatorStake = big.NewInt(1000000000)
		p.ProposalDeposit = new(big.Int).Set(customDep)
		p.MaxTransferAmount = big.NewInt(1000000000000)
	})
	if gs.params.MinValidatorStake.String() != "1000000000000000000000" || gs.params.ProposalDeposit.Cmp(customDep) != 0 ||
		gs.params.MaxTransferAmount.String() != wantMaxTransfer {
		t.Fatalf("stake=%s deposit=%s max=%s", gs.params.MinValidatorStake, gs.params.ProposalDeposit, gs.params.MaxTransferAmount)
	}
	if n := len(logs.FilterMessageSnippet("migrated from the legacy").All()); n != 2 {
		t.Fatalf("migration lines = %d, want 2", n)
	}
	if gs.params.MinTransferAmount.Cmp(DefaultNetworkParameters().MinTransferAmount) != 0 {
		t.Fatal("MinTransferAmount was rewritten")
	}
}

func maxTransferParamsJSON(t *testing.T, field string) []byte {
	t.Helper()
	raw, err := json.Marshal(DefaultNetworkParameters())
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if field == "" {
		delete(m, "max_transfer_amount")
	} else {
		m["max_transfer_amount"] = json.RawMessage(field)
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A persisted maximum that is absent, 0, -0 or negative is invalid: replaced by
// the configured maximum, one error log old/new, startup not refused, restart silent.
func TestPersistedNonPositiveMaxTransferIsReplaced(t *testing.T) {
	for _, c := range []struct{ name, field, old string }{
		{"zero", `0`, "0"}, {"negative zero", `-0`, "0"}, {"minus one", `-1`, "-1"}, {"absent", ``, "<nil>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			gs, logs := newObservedGS(t)
			if err := gs.SetMaxTransferNRN(1000000, 18); err != nil {
				t.Fatal(err)
			}
			if err := gs.Hydrate([]byte(`{"proposals":[],"votes":{},"validators":[],"params":` + string(maxTransferParamsJSON(t, c.field)) + `}`)); err != nil {
				t.Fatalf("startup must not be refused: %v", err)
			}
			if gs.params.MaxTransferAmount.String() != wantMaxTransfer {
				t.Fatalf("maximum = %s, want %s", gs.params.MaxTransferAmount, wantMaxTransfer)
			}
			errs := logs.FilterMessageSnippet("max transfer amount is not positive").All()
			if len(errs) != 1 || errs[0].Level.String() != "error" {
				t.Fatalf("error log lines = %d", len(errs))
			}
			if f := errs[0].ContextMap(); f["old"] != c.old || f["new"] != wantMaxTransfer {
				t.Fatalf("log fields = %v", f)
			}
			raw, _ := json.Marshal(gs.params)
			gs2, logs2 := newObservedGS(t)
			if err := gs2.SetMaxTransferNRN(1000000, 18); err != nil {
				t.Fatal(err)
			}
			if err := gs2.Hydrate([]byte(`{"proposals":[],"votes":{},"validators":[],"params":` + string(raw) + `}`)); err != nil || logs2.Len() != 0 {
				t.Fatalf("restart: err=%v logs=%d", err, logs2.Len())
			}
		})
	}
	// With nothing configured the built-in default replaces it.
	gs, _ := newObservedGS(t)
	if err := gs.Hydrate([]byte(`{"proposals":[],"votes":{},"validators":[],"params":` + string(maxTransferParamsJSON(t, `0`)) + `}`)); err != nil {
		t.Fatal(err)
	}
	if gs.params.MaxTransferAmount.String() != wantMaxTransfer {
		t.Fatalf("built-in replacement = %s", gs.params.MaxTransferAmount)
	}
}

// Every governance write path refuses a maximum <= 0 or absent and leaves the
// parameters untouched.
func TestGovernanceCannotSetNonPositiveMaxTransfer(t *testing.T) {
	for _, field := range []string{`0`, `-0`, `-1`, ``} {
		gs := newGS(t)
		before := new(big.Int).Set(gs.params.MaxTransferAmount)
		var p NetworkParameters
		if err := json.Unmarshal(maxTransferParamsJSON(t, field), &p); err != nil {
			t.Fatal(err)
		}
		if err := gs.UpdateNetworkParameters(&p); err == nil || !strings.Contains(err.Error(), "maximum transfer amount must be positive") {
			t.Fatalf("UpdateNetworkParameters(%q): %v", field, err)
		}
		var content map[string]any
		if err := json.Unmarshal(maxTransferParamsJSON(t, field), &content); err != nil {
			t.Fatal(err)
		}
		err := gs.executeNetworkParameterProposal(&Proposal{ID: "p", Content: map[string]interface{}{"parameters": content}})
		if err == nil || !strings.Contains(err.Error(), "maximum transfer amount must be positive") {
			t.Fatalf("executeNetworkParameterProposal(%q): %v", field, err)
		}
		if gs.params.MaxTransferAmount.Cmp(before) != 0 {
			t.Fatalf("a refused update changed the maximum (%q)", field)
		}
	}
}

// The cross-chain update_transfer_limits proposal is the third write path: it
// refuses max <= 0 and applies nothing.
func TestTransferLimitsProposalRefusesNonPositiveMax(t *testing.T) {
	for _, max := range []string{"0", "-1", "-0"} {
		gs := newGS(t)
		beforeMax, beforeMin := new(big.Int).Set(gs.params.MaxTransferAmount), new(big.Int).Set(gs.params.MinTransferAmount)
		err := gs.executeCrossChainConfigProposal(&Proposal{ID: "p", Content: map[string]interface{}{
			"action": "update_transfer_limits", "min_transfer": "-5", "max_transfer": max,
		}})
		if err == nil {
			t.Fatalf("max_transfer %q accepted", max)
		}
		if gs.params.MaxTransferAmount.Cmp(beforeMax) != 0 || gs.params.MinTransferAmount.Cmp(beforeMin) != 0 {
			t.Fatalf("a refused proposal changed the limits (%q)", max)
		}
	}
	// a positive maximum above the minimum still applies.
	gs := newGS(t)
	if err := gs.executeCrossChainConfigProposal(&Proposal{ID: "p", Content: map[string]interface{}{
		"action": "update_transfer_limits", "min_transfer": "100", "max_transfer": "2000000000000000000000000",
	}}); err != nil {
		t.Fatal(err)
	}
	if gs.params.MaxTransferAmount.String() != "2000000000000000000000000" {
		t.Fatalf("max = %s", gs.params.MaxTransferAmount)
	}
}

// Maximums that the old float64 decode would have damaged survive the real
// replay path (ledger.Apply then Hydrate) digit for digit: 1e24 (the new default,
// printed 1e+24 by the old decode and unreadable by Hydrate), 1e21+1 and 2^60
// and 2^53+1 (not representable or re-printed in rounded form by float64).
func TestLargeMaxTransferSurvivesApplyThenHydrate(t *testing.T) {
	for _, v := range []string{wantMaxTransfer, `1000000000000000000001`, `1152921504606846976`, `9007199254740993`} {
		payload := []byte(`{"proposals":[],"votes":{},"validators":[],"params":` + string(maxTransferParamsJSON(t, v)) + `}`)
		state := ledger.NewState()
		if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		gs := newGS(t)
		if err := gs.Hydrate(state.Governance); err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if gs.params.MaxTransferAmount.String() != v {
			t.Fatalf("%s hydrated to %s", v, gs.params.MaxTransferAmount)
		}
	}
}

// Lowering the maximum to a positive value is NOT blocked on any write path
// (only <= 0 and absent are refused): UpdateNetworkParameters and the
// update_transfer_limits proposal both accept a smaller positive maximum.
func TestGovernanceMayLowerTheMaximumToAPositiveValue(t *testing.T) {
	lower := bigStr("5000000000000000000") // 5 NRN, far below the 1,000,000 NRN default

	gs := newGS(t)
	p := *DefaultNetworkParameters()
	p.MaxTransferAmount = new(big.Int).Set(lower)
	if err := gs.UpdateNetworkParameters(&p); err != nil {
		t.Fatalf("UpdateNetworkParameters refused a lower positive maximum: %v", err)
	}
	if gs.params.MaxTransferAmount.Cmp(lower) != 0 {
		t.Fatalf("maximum = %s, want %s", gs.params.MaxTransferAmount, lower)
	}

	gs = newGS(t)
	if err := gs.executeCrossChainConfigProposal(&Proposal{ID: "p", Content: map[string]interface{}{
		"action": "update_transfer_limits", "min_transfer": "100", "max_transfer": lower.String(),
	}}); err != nil {
		t.Fatalf("update_transfer_limits refused a lower positive maximum: %v", err)
	}
	if gs.params.MaxTransferAmount.Cmp(lower) != 0 {
		t.Fatalf("maximum = %s, want %s", gs.params.MaxTransferAmount, lower)
	}
}
