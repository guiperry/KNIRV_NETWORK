package promotion

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// T-833: the durable veto nonce ledger. Synthetic values only.

func TestVetoLedgerSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	l := NewVetoLedger()
	l.used["nonce-a"] = struct{}{}
	l.used["nonce-b"] = struct{}{}
	if err := l.Persist(dir); err != nil {
		t.Fatalf("Persist: %v", err)
	}
	back, err := ReadVetoLedger(dir)
	if err != nil {
		t.Fatalf("ReadVetoLedger: %v", err)
	}
	for _, n := range []string{"nonce-a", "nonce-b"} {
		if _, ok := back.used[n]; !ok {
			t.Fatalf("nonce %q lost across restart", n)
		}
	}
	if len(back.used) != 2 {
		t.Fatalf("ledger has %d nonces, want 2", len(back.used))
	}
}

func TestVetoLedgerMissingFileIsEmpty(t *testing.T) {
	l, err := ReadVetoLedger(t.TempDir())
	if err != nil {
		t.Fatalf("missing ledger must read as empty, got %v", err)
	}
	if len(l.used) != 0 {
		t.Fatalf("missing ledger has %d nonces, want 0", len(l.used))
	}
}

func TestVetoLedgerCorruptFileRefuses(t *testing.T) {
	cases := map[string]string{
		"not json":       `{"schema":`,
		"unknown field":  `{"schema":"knirv.oracle.promotion-veto-ledger.v1","nonces":[],"extra":1}`,
		"wrong schema":   `{"schema":"other","nonces":[]}`,
		"trailing data":  `{"schema":"knirv.oracle.promotion-veto-ledger.v1","nonces":[]} {}`,
		"bad nonce byte": `{"schema":"knirv.oracle.promotion-veto-ledger.v1","nonces":["a b"]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, VetoLedgerFile), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadVetoLedger(dir); err == nil {
				t.Fatalf("corrupt ledger (%s) read without error: must refuse start", name)
			}
		})
	}
}

func TestVetoLedgerReleaseAllowsResend(t *testing.T) {
	l := NewVetoLedger()
	l.used["nonce-c"] = struct{}{}
	l.Release("nonce-c")
	if _, ok := l.used["nonce-c"]; ok {
		t.Fatal("released nonce still recorded: a resent veto would be refused as replay")
	}
}

func TestVetoLedgerPersistIsSorted(t *testing.T) {
	dir := t.TempDir()
	l := NewVetoLedger()
	for _, n := range []string{"zeta", "alpha", "mid"} {
		l.used[n] = struct{}{}
	}
	if err := l.Persist(dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, VetoLedgerFile))
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if !(strings.Index(s, `"alpha"`) < strings.Index(s, `"mid"`) && strings.Index(s, `"mid"`) < strings.Index(s, `"zeta"`)) {
		t.Fatalf("ledger nonces not sorted: %s", s)
	}
}
