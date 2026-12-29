package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// fixtureExpectCap is the configured 1,000,000,000,000 NRN cap in base units (18 decimals),
// the same value scripts/fresh-genesis.sh passes as --expect-cap.
const fixtureExpectCap = "1000000000000000000000000000000"

// TestWriteSupplyreportFixtures writes three ledger fixtures for the gate's real-binary
// exit-code steps (T-932 rev4). It is skipped unless SUPPLYREPORT_FIXTURE_DIR is set.
//
//	ok        matching cap, no non-genesis balance  -> exit 0
//	stale     old genesis cap only                   -> exit 3
//	blocking  matching cap plus a mint to a holder   -> exit 2
func TestWriteSupplyreportFixtures(t *testing.T) {
	dir := os.Getenv("SUPPLYREPORT_FIXTURE_DIR")
	if dir == "" {
		t.Skip("set SUPPLYREPORT_FIXTURE_DIR to write the exit-code fixtures")
	}
	write := func(name, maxCap, mintTo string) {
		l, err := ledger.Open(filepath.Join(dir, name, "state_log.json"))
		if err != nil {
			t.Fatalf("%s: open: %v", name, err)
		}
		defer l.Close()
		if _, err := l.Append(ledger.KindGenesis, ledger.Genesis{
			ChainID: "knirvoracle-1", Name: "KNIRV Network Token", Symbol: "NRN",
			Owner: "owner", InitialSupply: "1000", MaxSupply: maxCap,
		}); err != nil {
			t.Fatalf("%s: genesis: %v", name, err)
		}
		if mintTo != "" {
			if _, err := l.Append(ledger.KindTokenMint, ledger.TokenMint{To: mintTo, Amount: "5"}); err != nil {
				t.Fatalf("%s: mint: %v", name, err)
			}
		}
	}
	write("ok", fixtureExpectCap, "")
	write("stale", "1000000000000", "")
	write("blocking", fixtureExpectCap, "alice")
}
