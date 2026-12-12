package cycle

// M6 scratch tests (DIRECT_M6Gate): verified-outcome gate and admission record.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"knirvmodels/pkg/hashing/schema"
	"knirvmodels/pkg/hashing/supervision/admission"
)

// m6Bronze writes one Bronze event per outcome flag set. Empty flags are unverified.
func m6Bronze(t *testing.T, dir string, outcomes []string) {
	t.Helper()
	var b strings.Builder
	for i, o := range outcomes {
		fmt.Fprintf(&b, `{"event_id":"m6e%d","session_id":"m6s%d","instance_id":"i","sequence":1,"event_kind":"gate","source_scope":"cli","tenant_scope":"local","workspace":{"fingerprint":"m6f%d"},"task":{"request":"m6 task %d","intent":"review","risk":"low"},"state_before":{"phase":"develop","budget":{}},"policy_bundle_hash":"p","trace":{"agent":"a","proposal":"ok"},"decision":{"recommended_action":"request_review","next_phase":"develop_review"},"outcome":%s,"license":"operator-generated","collected_at":"2026-01-01T00:00:00Z"}`+"\n", i, i, i, i, o)
	}
	if err := os.WriteFile(filepath.Join(dir, "m6.jsonl"), []byte(b.String()), 0o640); err != nil {
		t.Fatal(err)
	}
}

var m6Outcomes = []string{
	`{"verified":true,"tests_passed":true}`,                       // admitted: verified and tests passed
	`{"verified":true}`,                                           // rejected: tests did not pass
	`{"tests_passed":true}`,                                       // rejected: not verified
	`{"human_override":true}`,                                     // rejected: a human overrode the supervisor
	`{"verified":true,"tests_passed":true,"human_override":true}`, // rejected: overridden
	`{}`,                 // rejected: unverified
	`{"verified":false}`, // rejected: explicitly not verified
}

func m6GoldEpisodes(t *testing.T, path string) []schema.SupervisionEpisode {
	t.Helper()
	fh, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	var eps []schema.SupervisionEpisode
	s := bufio.NewScanner(fh)
	for s.Scan() {
		var ep schema.SupervisionEpisode
		if err := json.Unmarshal(s.Bytes(), &ep); err != nil {
			t.Fatal(err)
		}
		eps = append(eps, ep)
	}
	return eps
}

// Rule 1: only outcomes the admission rule accepts reach gold (T-236 G1).
func TestM6GateAdmitsOnlyVerifiedOutcomes(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	m6Bronze(t, bronze, m6Outcomes)
	gold := filepath.Join(work, "gold.jsonl")
	n, err := materialize(bronze, gold)
	if err != nil || n != 1 {
		t.Fatalf("materialize: n=%d err=%v want 1", n, err)
	}
	for _, ep := range m6GoldEpisodes(t, gold) {
		if !admission.Admissible(ep.Outcome) {
			t.Fatalf("unverified episode admitted to gold: %+v", ep.Outcome)
		}
	}
}

// Rule 2: each admission is recorded, one line per gold episode, with its flags.
func TestM6GateRecordsEachAdmission(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	m6Bronze(t, bronze, m6Outcomes)
	gold := filepath.Join(work, "gold.jsonl")
	if _, err := materialize(bronze, gold); err != nil {
		t.Fatal(err)
	}
	eps := m6GoldEpisodes(t, gold)
	raw, err := os.ReadFile(filepath.Join(work, "gold_admissions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != len(eps) {
		t.Fatalf("admissions=%d gold=%d", len(lines), len(eps))
	}
	ids := map[string]bool{}
	for _, ep := range eps {
		ids[ep.EpisodeID] = true
	}
	for _, l := range lines {
		var rec AdmissionRecord
		if err := json.Unmarshal([]byte(l), &rec); err != nil {
			t.Fatal(err)
		}
		if !ids[rec.EpisodeID] || rec.Gate != admissionGate || rec.AdmittedAt.IsZero() {
			t.Fatalf("bad admission record: %+v", rec)
		}
		o := schema.OutcomeLabel{Verified: rec.Verified, TestsPassed: rec.TestsPassed, HumanOverride: rec.HumanOverride}
		if !admission.Admissible(o) || rec.Reason != string(admission.ReasonTestPassed) {
			t.Fatalf("admission without a verified outcome or reason: %+v", rec)
		}
	}
}

// Rule 3: with no verified outcome, the cycle skips, writes no gold, records nothing.
func TestM6GateNoVerifiedSkipsWithoutGold(t *testing.T) {
	bin, _ := fakeTrainer(t, 0)
	c := cfg(t, bin)
	m6Bronze(t, c.BronzeDir, []string{`{}`, `{"verified":false}`})
	st, err := Run(context.Background(), c)
	if err != nil || st.Outcome != Skipped || !strings.Contains(st.Reason, "verified") {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(c.WorkDir, "gold.jsonl")); err == nil {
		t.Fatal("gold written with no verified outcome")
	}
	if _, err := os.Stat(filepath.Join(c.WorkDir, "gold_admissions.jsonl")); err == nil {
		t.Fatal("admission recorded with no verified outcome")
	}
}

// Rule 4: the admission log is append-only and idempotent across cycles (G2, D3):
// a second cycle over the same Bronze writes no new admission line.
func TestM6GateAdmissionLogAppendsAcrossCycles(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	m6Bronze(t, bronze, m6Outcomes)
	gold := filepath.Join(work, "gold.jsonl")
	for i := 0; i < 2; i++ {
		if _, err := materialize(bronze, gold); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(work, "gold_admissions.jsonl"))
	if n := strings.Count(strings.TrimSpace(string(raw)), "\n") + 1; n != 1 {
		t.Fatalf("admission lines after two cycles = %d want 1", n)
	}
}
