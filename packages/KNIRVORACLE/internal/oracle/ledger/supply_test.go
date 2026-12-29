package ledger

import (
	"encoding/json"
	"errors"
	"testing"
)

// T-932: stale-cap guard and issued-versus-burned report.

func mustRec(t *testing.T, seq uint64, kind string, payload any) Record {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return Record{Seq: seq, Kind: kind, Payload: raw}
}

func genesisRec(t *testing.T, initial, max string) Record {
	return mustRec(t, 1, KindGenesis, Genesis{
		ChainID: "knirvoracle-1", Name: "KNIRV Network Token", Symbol: "NRN", Owner: "owner",
		InitialSupply: initial, MaxSupply: max,
	})
}

func TestCheckSupplyCapAcceptsMatchingCap(t *testing.T) {
	s, err := Replay([]Record{genesisRec(t, "1000", "1000000000000")})
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckSupplyCap(s, "1000000000000"); err != nil {
		t.Fatalf("matching cap refused: %v", err)
	}
}

func TestCheckSupplyCapFlagsOldCap(t *testing.T) {
	s, err := Replay([]Record{genesisRec(t, "1000", "10000000000")})
	if err != nil {
		t.Fatal(err)
	}
	err = CheckSupplyCap(s, "1000000000000")
	if !errors.Is(err, ErrStaleSupplyCap) {
		t.Fatalf("old-cap ledger not flagged stale: %v", err)
	}
}

func TestCheckSupplyCapComparesIntegersNotSpelling(t *testing.T) {
	s, err := Replay([]Record{genesisRec(t, "1000", "01000000000000")})
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckSupplyCap(s, "1000000000000"); err != nil {
		t.Fatalf("same integer with leading zero refused: %v", err)
	}
}

func TestCheckSupplyCapRefusesNonDecimal(t *testing.T) {
	s, err := Replay([]Record{genesisRec(t, "1000", "1000000000000")})
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckSupplyCap(s, "1e12"); err == nil || errors.Is(err, ErrStaleSupplyCap) {
		t.Fatalf("non-decimal configured cap must be a parse error, got %v", err)
	}
}

func TestSupplyReportIssuedVersusBurned(t *testing.T) {
	recs := []Record{
		genesisRec(t, "1000", "1000000000000"),
		mustRec(t, 2, KindTokenMint, TokenMint{To: "alice", Amount: "500"}),
		mustRec(t, 3, KindTokenBurn, TokenBurn{From: "alice", Amount: "100", Reason: "test"}),
		mustRec(t, 4, KindTokenFee, TokenFee{From: "alice", RewardPool: "pool", Burn: "20", Reward: "30"}),
	}
	rep, err := BuildSupplyReport(recs)
	if err != nil {
		t.Fatal(err)
	}
	want := SupplyReport{
		Genesis: "1000", Minted: "500", Issued: "1500", Burned: "120",
		Explicit: "120", Other: "0", Current: "1380", MaxCap: "1000000000000",
	}
	if rep != want {
		t.Fatalf("report = %+v, want %+v", rep, want)
	}
}

func TestSupplyReportNoMintsNoBurns(t *testing.T) {
	rep, err := BuildSupplyReport([]Record{genesisRec(t, "1000", "1000000000000")})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Issued != "1000" || rep.Burned != "0" || rep.Current != "1000" || rep.Other != "0" {
		t.Fatalf("report = %+v", rep)
	}
}
