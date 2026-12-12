package cycle

// T-236 G1: the cycle's gold gate follows the one admission rule.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"knirvmodels/pkg/hashing/supervision/admission"
)

func g1Line(id, request string, c admission.Case) string {
	o, _ := json.Marshal(c.Outcome())
	return fmt.Sprintf(`{"event_id":"%s","session_id":"g1s-%s","instance_id":"i","sequence":1,"event_kind":"gate","source_scope":"cli","tenant_scope":"local","workspace":{"fingerprint":"g1f"},"task":{"request":"%s","intent":"review","risk":"low"},"state_before":{"phase":"develop","budget":{}},"policy_bundle_hash":"p","trace":{"agent":"a","proposal":"ok"},"decision":{"recommended_action":"request_review","next_phase":"develop_review"},"outcome":%s,"license":"operator-generated","collected_at":"2026-01-01T00:00:00Z"}`+"\n", id, id, request, o)
}

// Every golden row goes through the real gate: exactly the admitted rows reach gold.
func TestCycleGateFollowsGoldenTable(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	var b strings.Builder
	want := map[string]bool{}
	for i, c := range admission.GoldenCases {
		req := fmt.Sprintf("g1 golden task %d %s", i, c.Name)
		b.WriteString(g1Line(fmt.Sprintf("g1e%d", i), req, c))
		want[req] = c.Admit
	}
	if err := os.WriteFile(filepath.Join(bronze, "g1.jsonl"), []byte(b.String()), 0o640); err != nil {
		t.Fatal(err)
	}
	gold := filepath.Join(work, "gold.jsonl")
	if _, err := materialize(bronze, gold); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, ep := range m6GoldEpisodes(t, gold) {
		got[ep.Task.Request] = true
	}
	for req, admit := range want {
		if got[req] != admit {
			t.Fatalf("cycle gate disagrees with the golden table for %q: in gold=%v, golden admit=%v", req, got[req], admit)
		}
	}
}

// Two events with the same content: the unverified one comes first, and the
// verified twin must still reach gold (dedup tie-break, D4).
func TestCycleKeepsVerifiedTwinOverUnverified(t *testing.T) {
	bronze, work := t.TempDir(), t.TempDir()
	lines := g1Line("g1twin-a", "g1 twin task", admission.Case{Verified: true}) +
		g1Line("g1twin-b", "g1 twin task", admission.Case{Verified: true, TestsPassed: true})
	if err := os.WriteFile(filepath.Join(bronze, "twin.jsonl"), []byte(lines), 0o640); err != nil {
		t.Fatal(err)
	}
	gold := filepath.Join(work, "gold.jsonl")
	n, err := materialize(bronze, gold)
	if err != nil || n != 1 {
		t.Fatalf("verified twin lost to its unverified duplicate: n=%d err=%v want 1", n, err)
	}
}
