package governance

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"

	"go.uber.org/zap"
)

// SUP 23:44 R1: a persisted minimum stake that is absent, zero or negative is
// invalid (it would mean "no minimum"): Hydrate replaces it with the configured
// minimum, logs ONE error with old and new, and keeps starting. No governance
// path may set a minimum <= 0. A positive custom value is still kept.

func paramsJSON(t *testing.T, minField string) []byte {
	t.Helper()
	raw, err := json.Marshal(DefaultNetworkParameters())
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if minField == "" {
		delete(m, "min_validator_stake")
	} else {
		m["min_validator_stake"] = json.RawMessage(minField)
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPersistedNonPositiveMinimumIsReplaced(t *testing.T) {
	configured := "1000000000000000000000"
	cases := []struct{ name, field, old string }{
		{"zero", `0`, "0"}, {"negative zero", `-0`, "0"}, {"minus one", `-1`, "-1"}, {"absent", ``, "<nil>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gs, logs := newObservedGS(t)
			if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
				t.Fatal(err)
			}
			payload := []byte(`{"proposals":[],"votes":{},"validators":[],"params":` + string(paramsJSON(t, c.field)) + `}`)
			if err := gs.Hydrate(payload); err != nil {
				t.Fatalf("startup must not be refused: %v", err)
			}
			if gs.params.MinValidatorStake.String() != configured {
				t.Fatalf("minimum = %s, want %s", gs.params.MinValidatorStake, configured)
			}
			errs := logs.FilterMessageSnippet("is not positive").All()
			if len(errs) != 1 || errs[0].Level.String() != "error" {
				t.Fatalf("error log lines = %d", len(errs))
			}
			if f := errs[0].ContextMap(); f["old"] != c.old || f["new"] != configured {
				t.Fatalf("log fields = %v", f)
			}
			if n := len(logs.FilterMessageSnippet("migrated from the legacy").All()) + len(logs.FilterMessageSnippet("keeping the persisted").All()); n != 0 {
				t.Fatalf("a replaced value was also logged as migrated/kept")
			}
			// restart: the replaced value hydrates silently.
			raw, _ := json.Marshal(gs.params)
			gs2, logs2 := newObservedGS(t)
			if err := gs2.SetMinValidatorStakeNRN(1000, 18); err != nil {
				t.Fatal(err)
			}
			if err := gs2.Hydrate([]byte(`{"proposals":[],"votes":{},"validators":[],"params":` + string(raw) + `}`)); err != nil || logs2.Len() != 0 {
				t.Fatalf("restart: err=%v logs=%d", err, logs2.Len())
			}
		})
	}
}

// With no configured minimum (hand-built system) the built-in default is used.
func TestPersistedNonPositiveMinimumUsesBuiltInDefaultWhenUnconfigured(t *testing.T) {
	gs, logs := newObservedGS(t)
	if err := gs.Hydrate([]byte(`{"proposals":[],"votes":{},"validators":[],"params":` + string(paramsJSON(t, `0`)) + `}`)); err != nil {
		t.Fatal(err)
	}
	if gs.params.MinValidatorStake.String() != "1000000000000000000000" || logs.Len() != 1 {
		t.Fatalf("minimum %s logs %d", gs.params.MinValidatorStake, logs.Len())
	}
}

// The rule is unchanged for positive values: only the exact old default
// migrates; any other positive value is kept with a warning.
func TestPositivePersistedMinimumIsStillKept(t *testing.T) {
	for _, v := range []string{`1`, `999999999`, `1000000001`, `7000000000000000000`} {
		gs, logs := newObservedGS(t)
		if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
			t.Fatal(err)
		}
		if err := gs.Hydrate([]byte(`{"proposals":[],"votes":{},"validators":[],"params":` + string(paramsJSON(t, v)) + `}`)); err != nil {
			t.Fatal(err)
		}
		if gs.params.MinValidatorStake.String() != v {
			t.Fatalf("%s rewritten to %s", v, gs.params.MinValidatorStake)
		}
		if len(logs.FilterMessageSnippet("keeping the persisted").All()) != 1 || len(logs.FilterMessageSnippet("is not positive").All()) != 0 {
			t.Fatalf("%s: wrong log lines", v)
		}
	}
}

// Both governance write paths refuse a minimum <= 0 (or absent) and leave the
// parameters untouched: UpdateNetworkParameters and an executed network-parameter
// proposal.
func TestGovernanceCannotSetNonPositiveMinimum(t *testing.T) {
	for _, field := range []string{`0`, `-1`, ``} {
		gs := NewGovernanceSystem(zap.NewNop())
		before := new(big.Int).Set(gs.params.MinValidatorStake)

		var p NetworkParameters
		if err := json.Unmarshal(paramsJSON(t, field), &p); err != nil {
			t.Fatal(err)
		}
		err := gs.UpdateNetworkParameters(&p)
		if err == nil || !strings.Contains(err.Error(), "minimum validator stake must be positive") {
			t.Fatalf("UpdateNetworkParameters(%q): %v", field, err)
		}

		var content map[string]any
		if err := json.Unmarshal(paramsJSON(t, field), &content); err != nil {
			t.Fatal(err)
		}
		err = gs.executeNetworkParameterProposal(&Proposal{ID: "p", Content: map[string]interface{}{"parameters": content}})
		if err == nil || !strings.Contains(err.Error(), "minimum validator stake must be positive") {
			t.Fatalf("executeNetworkParameterProposal(%q): %v", field, err)
		}
		if gs.params.MinValidatorStake.Cmp(before) != 0 {
			t.Fatalf("a refused update changed the minimum (%q)", field)
		}
	}
	// a positive minimum is accepted.
	gs := NewGovernanceSystem(zap.NewNop())
	var p NetworkParameters
	if err := json.Unmarshal(paramsJSON(t, `5`), &p); err != nil {
		t.Fatal(err)
	}
	if err := gs.UpdateNetworkParameters(&p); err != nil || gs.params.MinValidatorStake.Int64() != 5 {
		t.Fatalf("positive minimum refused: %v", err)
	}
}
