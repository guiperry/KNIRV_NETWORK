package oracle

import (
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
	"github.com/knirvcorp/knirvoracle/internal/testhooks"
)

// A clean restart must not mark the ledger broken: the separate leaf-hash list
// and the state log agree.
func TestCleanRestartLeavesLedgerUnbroken(t *testing.T) {
	cfg, _ := testOracleConfig(t)
	recipient, err := types.AddressFromString("knirv1w508d6qejxtdg4y5r3zarvary0c5xw7kaqx36e")
	if err != nil {
		t.Fatalf("recipient: %v", err)
	}
	first := startOracle(t, cfg)
	if _, err := first.GetNRNToken().Mint(recipient, big.NewInt(42)); err != nil {
		t.Fatalf("mint: %v", err)
	}
	first.ledger.Close()

	second := startOracle(t, cfg)
	defer second.ledger.Close()
	if second.ledgerBroken {
		t.Fatal("clean restart marked the ledger broken")
	}
	if got := second.GetStatus()["ledger_broken"]; got != false {
		t.Fatalf("status ledger_broken = %v, want false", got)
	}
}

// A leaf-hash list one entry short of the state log must start the Oracle (no
// crash-loop), mark the ledger broken and degraded, and report it in status.
// The list must not be repaired.
func TestLeafListMismatchAtStartupMarksLedgerBrokenAndStatusReportsIt(t *testing.T) {
	cfg, dir := testOracleConfig(t)
	recipient, err := types.AddressFromString("knirv1w508d6qejxtdg4y5r3zarvary0c5xw7kaqx36e")
	if err != nil {
		t.Fatalf("recipient: %v", err)
	}
	first := startOracle(t, cfg)
	if _, err := first.GetNRNToken().Mint(recipient, big.NewInt(42)); err != nil {
		t.Fatalf("mint: %v", err)
	}
	first.ledger.Close()

	listPath := ledger.LeafListPath(filepath.Join(dir, "state_log.json"))
	raw, err := os.ReadFile(listPath)
	if err != nil {
		t.Fatalf("read leaf list: %v", err)
	}
	// The list must hold at least two entries so the cut leaves a non-empty short list.
	cut := strings.LastIndex(strings.TrimSuffix(string(raw), "\n"), "\n") + 1
	if len(raw) == 0 || cut == 0 {
		t.Fatalf("leaf list must hold at least two entries before the cut; have %d bytes", len(raw))
	}
	short := string(raw)[:cut]
	if err := os.WriteFile(listPath, []byte(short), 0600); err != nil {
		t.Fatalf("write leaf list: %v", err)
	}

	second := startOracle(t, cfg)
	defer second.ledger.Close()
	if !second.ledgerBroken {
		t.Fatal("a short leaf-hash list must mark the ledger broken")
	}
	if !second.ledgerDegraded {
		t.Fatal("a broken ledger must also be degraded")
	}
	if got := second.GetStatus()["ledger_broken"]; got != true {
		t.Fatalf("status ledger_broken = %v, want true", got)
	}
	after, err := os.ReadFile(listPath)
	if err != nil {
		t.Fatalf("re-read leaf list: %v", err)
	}
	// Strict equality with the pre-startup bytes: startup must not repair (even by appending).
	if string(after) != short {
		t.Fatalf("startup rewrote the leaf-hash list: %d bytes before, %d after", len(short), len(after))
	}
}

// PI R2 fix 1 (validator note): a broken state log must always be reported as degraded too.
// A write failure marks the log broken at runtime; status must show ledger_degraded as well.
func TestBrokenWriteReportsDegradedInStatus(t *testing.T) {
	cfg, _ := testOracleConfig(t)
	recipient, err := types.AddressFromString("knirv1w508d6qejxtdg4y5r3zarvary0c5xw7kaqx36e")
	if err != nil {
		t.Fatalf("recipient: %v", err)
	}
	o := startOracle(t, cfg)
	defer o.ledger.Close()
	if got := o.GetStatus()["ledger_degraded"]; got != false {
		t.Fatalf("fresh oracle ledger_degraded = %v, want false", got)
	}
	restore := testhooks.SetLedgerFault(o.ledger.Path(), func(stage string) error {
		if stage == "after_sync" {
			return errCrashInjected
		}
		return nil
	})
	_, mintErr := o.GetNRNToken().Mint(recipient, big.NewInt(42))
	restore()
	if mintErr == nil {
		t.Fatal("mint succeeded through an injected write failure")
	}
	status := o.GetStatus()
	if status["ledger_broken"] != true {
		t.Fatalf("status ledger_broken = %v, want true after a failed write", status["ledger_broken"])
	}
	if status["ledger_degraded"] != true {
		t.Fatalf("status ledger_degraded = %v, want true whenever the ledger is broken", status["ledger_degraded"])
	}
}

// GetStatus is nil-safe on the ledger. With no ledger it must not panic and
// must report an unbroken ledger with an empty state log.
func TestGetStatusWithNilLedgerReportsUnbrokenWithoutPanic(t *testing.T) {
	cfg, _ := testOracleConfig(t)
	o := startOracle(t, cfg)
	// Stop cancels and drains the replication loop before the ledger is
	// dropped, so no tick can reach the nil ledger afterwards.
	if err := o.Stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	o.ledger = nil
	status := o.GetStatus()
	if got := status["ledger_broken"]; got != false {
		t.Fatalf("nil ledger: status ledger_broken = %v, want false", got)
	}
	if got := status["state_log_size"]; got != 0 {
		t.Fatalf("nil ledger: state_log_size = %v, want 0", got)
	}
}
