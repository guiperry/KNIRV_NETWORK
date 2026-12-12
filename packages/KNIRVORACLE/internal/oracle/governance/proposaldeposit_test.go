package governance

import (
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// Q506 diff 2: the minimum proposal deposit is 100 whole NRN x 10^Decimals()
// (big.Int); a persisted value migrates ONLY when it is exactly the old default
// 100000000, any other persisted value is kept with a warning.

func textProposal() *ProposalRequest {
	return &ProposalRequest{
		Type: ProposalTypeTextProposal, Title: "t", Description: "d", Proposer: testAddr(1),
		Content: map[string]interface{}{"text": "x"},
	}
}

// hydrateWithParams persists a snapshot whose params are the defaults with the
// given mutation applied, and hydrates gs from it.
func hydrateWithParams(t *testing.T, gs *GovernanceSystem, mutate func(*NetworkParameters)) {
	t.Helper()
	params := DefaultNetworkParameters()
	mutate(params)
	raw, err := json.Marshal(snapshot{Params: params, Votes: map[string]map[string]*Vote{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := gs.Hydrate(raw); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultProposalDepositIs100NRNAt18Decimals(t *testing.T) {
	got := DefaultNetworkParameters().ProposalDeposit
	if want := bigStr("100000000000000000000"); got.Cmp(want) != 0 {
		t.Fatalf("default ProposalDeposit = %s, want %s", got, want)
	}
	if got.Cmp(big.NewInt(100000000)) == 0 {
		t.Fatal("default is still the legacy 1e8 literal")
	}
	// decimals 6 would give the old slip: pin the helper at both.
	if MinValidatorStakeBaseUnits(100, 6).String() != "100000000" || MinValidatorStakeBaseUnits(100, 18).String() != "100000000000000000000" {
		t.Fatal("helper does not scale by decimals")
	}
}

func TestSetProposalDepositNRNRejectsZeroAndKeepsTheValue(t *testing.T) {
	gs := newGS(t)
	before := new(big.Int).Set(gs.params.ProposalDeposit)
	if err := gs.SetProposalDepositNRN(0, 18); err == nil {
		t.Fatal("zero deposit accepted")
	}
	if gs.params.ProposalDeposit.Cmp(before) != 0 {
		t.Fatal("a refused call changed the deposit")
	}
	// An unset system never has a free (zero) deposit.
	if gs.params.ProposalDeposit.Sign() <= 0 {
		t.Fatal("default deposit is not positive")
	}
}

// Boundary in base units at 18 decimals on BOTH sites (ValidateProposal and
// CreateProposal), against an independent literal: min-1 refused, min and min+1
// accepted; the old dust deposit 1e8 is now refused.
func TestProposalDepositBoundaryAtTheTokensDecimals(t *testing.T) {
	gs := newGS(t)
	if err := gs.SetProposalDepositNRN(100, 18); err != nil {
		t.Fatal(err)
	}
	min := bigStr("100000000000000000000")
	minus := new(big.Int).Sub(min, big.NewInt(1))
	plus := new(big.Int).Add(min, big.NewInt(1))
	if err := gs.ValidateProposal(textProposal(), minus); !errors.Is(err, ErrInsufficientDeposit) {
		t.Fatalf("validate min-1: %v", err)
	}
	if err := gs.ValidateProposal(textProposal(), big.NewInt(100000000)); !errors.Is(err, ErrInsufficientDeposit) {
		t.Fatalf("validate legacy 1e8: %v", err)
	}
	if err := gs.ValidateProposal(textProposal(), min); err != nil {
		t.Fatalf("validate min: %v", err)
	}
	if err := gs.ValidateProposal(textProposal(), plus); err != nil {
		t.Fatalf("validate min+1: %v", err)
	}
	if _, err := gs.CreateProposal(textProposal(), minus); !errors.Is(err, ErrInsufficientDeposit) {
		t.Fatalf("create min-1: %v", err)
	}
	if _, err := gs.CreateProposal(textProposal(), min); err != nil {
		t.Fatalf("create min: %v", err)
	}
	if _, err := gs.CreateProposal(textProposal(), plus); err != nil {
		t.Fatalf("create min+1: %v", err)
	}
}

// SUP 22:28 cases for the deposit: fresh / hydrated old default migrates (log
// once, old and new) / hydrated custom kept + warning on both sides of the old
// value / restart idempotent.
func TestProposalDepositHydrationCases(t *testing.T) {
	configured := bigStr("100000000000000000000")

	// fresh state: configured default, nothing hydrated.
	gs := newGS(t)
	if err := gs.SetProposalDepositNRN(100, 18); err != nil {
		t.Fatal(err)
	}
	if gs.params.ProposalDeposit.Cmp(configured) != 0 {
		t.Fatalf("fresh deposit = %s", gs.params.ProposalDeposit)
	}

	// hydrated old default: migrates, logged once with old and new.
	gs, logs := newObservedGS(t)
	if err := gs.SetProposalDepositNRN(100, 18); err != nil {
		t.Fatal(err)
	}
	hydrateWithParams(t, gs, func(p *NetworkParameters) { p.ProposalDeposit = big.NewInt(100000000) })
	if gs.params.ProposalDeposit.Cmp(configured) != 0 {
		t.Fatalf("legacy deposit kept: %s", gs.params.ProposalDeposit)
	}
	mig := logs.FilterMessageSnippet("proposal deposit migrated from the legacy").All()
	if len(mig) != 1 {
		t.Fatalf("migration log lines = %d, want 1", len(mig))
	}
	if f := mig[0].ContextMap(); f["old"] != "100000000" || f["new"] != configured.String() {
		t.Fatalf("migration log fields = %v", f)
	}

	// restart idempotent: hydrating the migrated value again changes nothing, logs nothing.
	gs2, logs2 := newObservedGS(t)
	if err := gs2.SetProposalDepositNRN(100, 18); err != nil {
		t.Fatal(err)
	}
	hydrateWithParams(t, gs2, func(p *NetworkParameters) { p.ProposalDeposit = new(big.Int).Set(gs.params.ProposalDeposit) })
	if gs2.params.ProposalDeposit.Cmp(configured) != 0 || logs2.Len() != 0 {
		t.Fatalf("restart not idempotent: %s, %d log lines", gs2.params.ProposalDeposit, logs2.Len())
	}

	// hydrated custom values, on BOTH sides of the old default and far away: kept,
	// one warning, never rewritten.
	for _, custom := range []string{"100000001", "99999999", "100000000000000000000000", "5000000000000000000", "1"} {
		gs, logs := newObservedGS(t)
		if err := gs.SetProposalDepositNRN(100, 18); err != nil {
			t.Fatal(err)
		}
		v := bigStr(custom)
		hydrateWithParams(t, gs, func(p *NetworkParameters) { p.ProposalDeposit = new(big.Int).Set(v) })
		if gs.params.ProposalDeposit.Cmp(v) != 0 {
			t.Fatalf("custom %s rewritten to %s", custom, gs.params.ProposalDeposit)
		}
		if n := len(logs.FilterMessageSnippet("keeping the persisted").All()); n != 1 {
			t.Fatalf("custom %s: warning lines = %d, want 1", custom, n)
		}
		if n := len(logs.FilterMessageSnippet("migrated from the legacy").All()); n != 0 {
			t.Fatalf("custom %s logged as migrated", custom)
		}
	}

	// a persisted value equal to the configured default: kept, silent.
	gs, logs = newObservedGS(t)
	if err := gs.SetProposalDepositNRN(100, 18); err != nil {
		t.Fatal(err)
	}
	hydrateWithParams(t, gs, func(p *NetworkParameters) { p.ProposalDeposit = new(big.Int).Set(configured) })
	if logs.Len() != 0 {
		t.Fatalf("an equal persisted value logged: %v", logs.All())
	}

	// nothing configured (hand-built system): Hydrate never rewrites.
	gs = newGS(t)
	hydrateWithParams(t, gs, func(p *NetworkParameters) { p.ProposalDeposit = big.NewInt(100000000) })
	if gs.params.ProposalDeposit.Cmp(big.NewInt(100000000)) != 0 {
		t.Fatalf("Hydrate changed the deposit with nothing configured: %s", gs.params.ProposalDeposit)
	}
}

// Independence from the validator minimum: each field migrates only on its OWN
// old default, one log line per migrated field, and no other parameter changes.
func TestProposalDepositAndMinStakeMigrateIndependently(t *testing.T) {
	oldStake, oldDep := big.NewInt(1000000000), big.NewInt(100000000)
	customStake, customDep := bigStr("5000000000000000000"), bigStr("7000000000000000000")
	stakeNew, depNew := bigStr("1000000000000000000000"), bigStr("100000000000000000000")
	cases := []struct {
		name         string
		stake, dep   *big.Int
		wantS, wantD *big.Int
		migrations   int
	}{
		{"both old", oldStake, oldDep, stakeNew, depNew, 2},
		{"stake old, deposit custom", oldStake, customDep, stakeNew, customDep, 1},
		{"stake custom, deposit old", customStake, oldDep, customStake, depNew, 1},
		{"both custom", customStake, customDep, customStake, customDep, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gs, logs := newObservedGS(t)
			if err := gs.SetMinValidatorStakeNRN(1000, 18); err != nil {
				t.Fatal(err)
			}
			if err := gs.SetProposalDepositNRN(100, 18); err != nil {
				t.Fatal(err)
			}
			def := DefaultNetworkParameters()
			hydrateWithParams(t, gs, func(p *NetworkParameters) {
				p.MinValidatorStake, p.ProposalDeposit = new(big.Int).Set(c.stake), new(big.Int).Set(c.dep)
			})
			if gs.params.MinValidatorStake.Cmp(c.wantS) != 0 || gs.params.ProposalDeposit.Cmp(c.wantD) != 0 {
				t.Fatalf("stake=%s deposit=%s", gs.params.MinValidatorStake, gs.params.ProposalDeposit)
			}
			if n := len(logs.FilterMessageSnippet("migrated from the legacy").All()); n != c.migrations {
				t.Fatalf("migration lines = %d, want %d", n, c.migrations)
			}
			// nothing else was rewritten (the transfer limits keep their own values).
			if gs.params.MaxTransferAmount.Cmp(def.MaxTransferAmount) != 0 || gs.params.MinTransferAmount.Cmp(def.MinTransferAmount) != 0 ||
				gs.params.QuorumThreshold != def.QuorumThreshold || gs.params.VotingPeriod != def.VotingPeriod {
				t.Fatal("an unrelated parameter changed on hydrate")
			}
		})
	}
}

// Existing proposals and their deposits are untouched by the migration.
func TestExistingProposalsKeepTheirDepositAcrossTheMigration(t *testing.T) {
	gs := newGS(t)
	gs.params.ProposalDeposit = big.NewInt(100000000) // legacy
	var captured []byte
	gs.SetRecorder(func(kind string, payload any) error {
		if kind != ledger.KindGovernanceState {
			return nil
		}
		b, err := json.Marshal(payload)
		captured = b
		return err
	})
	p, err := gs.CreateProposal(textProposal(), big.NewInt(100000000))
	if err != nil {
		t.Fatal(err)
	}
	gs2 := newGS(t)
	if err := gs2.SetProposalDepositNRN(100, 18); err != nil {
		t.Fatal(err)
	}
	if err := gs2.Hydrate(captured); err != nil {
		t.Fatal(err)
	}
	got, err := gs2.GetProposal(p.ID)
	if err != nil || got.Deposit.Cmp(big.NewInt(100000000)) != 0 {
		t.Fatalf("existing proposal changed: %+v %v", got, err)
	}
	if gs2.params.ProposalDeposit.String() != "100000000000000000000" {
		t.Fatalf("deposit not migrated: %s", gs2.params.ProposalDeposit)
	}
}

func depositParamsJSON(t *testing.T, field string) []byte {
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
		delete(m, "proposal_deposit")
	} else {
		m["proposal_deposit"] = json.RawMessage(field)
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A persisted deposit that is absent, 0, -0 or negative is invalid (a free
// proposal): replaced by the configured deposit, one error log old/new, startup
// not refused, restart silent.
func TestPersistedNonPositiveDepositIsReplaced(t *testing.T) {
	configured := "100000000000000000000"
	for _, c := range []struct{ name, field, old string }{
		{"zero", `0`, "0"}, {"negative zero", `-0`, "0"}, {"minus one", `-1`, "-1"}, {"absent", ``, "<nil>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			gs, logs := newObservedGS(t)
			if err := gs.SetProposalDepositNRN(100, 18); err != nil {
				t.Fatal(err)
			}
			if err := gs.Hydrate([]byte(`{"proposals":[],"votes":{},"validators":[],"params":` + string(depositParamsJSON(t, c.field)) + `}`)); err != nil {
				t.Fatalf("startup must not be refused: %v", err)
			}
			if gs.params.ProposalDeposit.String() != configured {
				t.Fatalf("deposit = %s, want %s", gs.params.ProposalDeposit, configured)
			}
			errs := logs.FilterMessageSnippet("proposal deposit is not positive").All()
			if len(errs) != 1 || errs[0].Level.String() != "error" {
				t.Fatalf("error log lines = %d", len(errs))
			}
			if f := errs[0].ContextMap(); f["old"] != c.old || f["new"] != configured {
				t.Fatalf("log fields = %v", f)
			}
			raw, _ := json.Marshal(gs.params)
			gs2, logs2 := newObservedGS(t)
			if err := gs2.SetProposalDepositNRN(100, 18); err != nil {
				t.Fatal(err)
			}
			if err := gs2.Hydrate([]byte(`{"proposals":[],"votes":{},"validators":[],"params":` + string(raw) + `}`)); err != nil || logs2.Len() != 0 {
				t.Fatalf("restart: err=%v logs=%d", err, logs2.Len())
			}
		})
	}
}

// Both governance write paths refuse a deposit <= 0 or absent (absent used to
// panic on a nil *big.Int) and leave the parameters untouched.
func TestGovernanceCannotSetNonPositiveDeposit(t *testing.T) {
	for _, field := range []string{`0`, `-0`, `-1`, ``} {
		gs := newGS(t)
		before := new(big.Int).Set(gs.params.ProposalDeposit)
		var p NetworkParameters
		if err := json.Unmarshal(depositParamsJSON(t, field), &p); err != nil {
			t.Fatal(err)
		}
		if err := gs.UpdateNetworkParameters(&p); err == nil || !strings.Contains(err.Error(), "proposal deposit must be positive") {
			t.Fatalf("UpdateNetworkParameters(%q): %v", field, err)
		}
		var content map[string]any
		if err := json.Unmarshal(depositParamsJSON(t, field), &content); err != nil {
			t.Fatal(err)
		}
		err := gs.executeNetworkParameterProposal(&Proposal{ID: "p", Content: map[string]interface{}{"parameters": content}})
		if err == nil || !strings.Contains(err.Error(), "proposal deposit must be positive") {
			t.Fatalf("executeNetworkParameterProposal(%q): %v", field, err)
		}
		if gs.params.ProposalDeposit.Cmp(before) != 0 {
			t.Fatalf("a refused update changed the deposit (%q)", field)
		}
	}
}

// A deposit >= 1e21 and one float64 cannot hold exactly survive the real replay
// path (ledger.Apply then Hydrate) digit for digit.
func TestLargeDepositsSurviveApplyThenHydrate(t *testing.T) {
	for _, v := range []string{`1000000000000000000000000`, `100000000000000000001`, `1152921504606846976`} {
		payload := []byte(`{"proposals":[],"votes":{},"validators":[],"params":` + string(depositParamsJSON(t, v)) + `}`)
		state := ledger.NewState()
		if err := ledger.Apply(state, ledger.Record{Seq: 1, Kind: ledger.KindGovernanceState, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		gs := newGS(t)
		if err := gs.Hydrate(state.Governance); err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if gs.params.ProposalDeposit.String() != v {
			t.Fatalf("%s hydrated to %s", v, gs.params.ProposalDeposit)
		}
	}
}

// SUP 00:09: an OPEN proposal created under the old tiny deposit KEEPS its
// recorded deposit across the restart and the migration (no retroactive charge,
// no refund, still open); only NEW proposals pay the new minimum.
func TestOpenProposalKeepsItsDepositAndOnlyNewOnesPayTheNewMinimum(t *testing.T) {
	old := big.NewInt(100000000)
	gs := newGS(t)
	gs.params.ProposalDeposit = new(big.Int).Set(old) // the legacy live state
	var captured []byte
	gs.SetRecorder(func(kind string, payload any) error {
		if kind != ledger.KindGovernanceState {
			return nil
		}
		b, err := json.Marshal(payload)
		captured = b
		return err
	})
	open, err := gs.CreateProposal(textProposal(), old)
	if err != nil {
		t.Fatal(err)
	}
	statusBefore := open.Status

	// restart: new code, configured 100 NRN, hydrate the persisted state.
	gs2 := newGS(t)
	if err := gs2.SetProposalDepositNRN(100, 18); err != nil {
		t.Fatal(err)
	}
	if err := gs2.Hydrate(captured); err != nil {
		t.Fatal(err)
	}
	got, err := gs2.GetProposal(open.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Deposit.Cmp(old) != 0 || got.Status != statusBefore {
		t.Fatalf("open proposal changed: deposit=%s status=%v (was %v)", got.Deposit, got.Status, statusBefore)
	}
	if n := len(gs2.ListProposals()); n != 1 {
		t.Fatalf("proposals after restart = %d, want 1", n)
	}
	// new proposals now need the new minimum: the old tiny deposit is refused,
	// 100 NRN is accepted, and the open one is still the same record.
	if _, err := gs2.CreateProposal(textProposal(), old); !errors.Is(err, ErrInsufficientDeposit) {
		t.Fatalf("a NEW proposal with the legacy deposit: %v", err)
	}
	if _, err := gs2.CreateProposal(textProposal(), bigStr("100000000000000000000")); err != nil {
		t.Fatalf("a NEW proposal at the new minimum: %v", err)
	}
	again, _ := gs2.GetProposal(open.ID)
	if again.Deposit.Cmp(old) != 0 {
		t.Fatalf("open proposal deposit changed after new proposals: %s", again.Deposit)
	}
}
