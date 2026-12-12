package main

// T-236 G1: the Bronze-to-Gold command admits only what the one admission rule
// admits (V t2j R1).

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"knirvmodels/pkg/hashing/schema"
	"knirvmodels/pkg/hashing/supervision/admission"
)

func TestMaterializeWritesOnlyAdmittedOutcomes(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	want := map[string]bool{}
	for i, c := range admission.GoldenCases {
		o, _ := json.Marshal(c.Outcome())
		req := fmt.Sprintf("dataset golden task %d %s", i, c.Name)
		fmt.Fprintf(&b, `{"event_id":"d%d","session_id":"ds%d","instance_id":"i","sequence":1,"event_kind":"gate","source_scope":"cli","tenant_scope":"local","workspace":{"fingerprint":"df"},"task":{"request":"%s","intent":"review","risk":"low"},"state_before":{"phase":"develop","budget":{}},"policy_bundle_hash":"p","trace":{"agent":"a","proposal":"ok"},"decision":{"recommended_action":"request_review","next_phase":"develop_review"},"outcome":%s,"license":"operator-generated","collected_at":"2026-01-01T00:00:00Z"}`+"\n", i, i, req, o)
		want[req] = c.Admit
	}
	bronze := filepath.Join(dir, "bronze.jsonl")
	if err := os.WriteFile(bronze, []byte(b.String()), 0o640); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	materialize([]string{"--bronze", bronze, "--out", out, "--dimensions", "8"})

	f, err := os.Open(filepath.Join(out, "gold.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got := map[string]bool{}
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64<<10), 64<<20)
	for s.Scan() {
		var ep schema.SupervisionEpisode
		if err := json.Unmarshal(s.Bytes(), &ep); err != nil {
			t.Fatal(err)
		}
		if !admission.Admissible(ep.Outcome) {
			t.Fatalf("dataset gold holds an unadmitted outcome: %q %+v", ep.Task.Request, ep.Outcome)
		}
		got[ep.Task.Request] = true
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	for req, admit := range want {
		if got[req] != admit {
			t.Fatalf("dataset gold disagrees with the golden table for %q: in gold=%v, golden admit=%v", req, got[req], admit)
		}
	}
	card, err := os.ReadFile(filepath.Join(out, "DATA_CARD.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(card), "Not admitted: 7\n") || !strings.Contains(string(card), "Admission gate: "+admission.Gate) {
		t.Fatalf("data card does not show the admission count and gate:\n%s", card)
	}
}
