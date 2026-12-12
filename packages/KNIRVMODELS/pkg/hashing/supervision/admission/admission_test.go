package admission

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"knirvmodels/pkg/hashing/schema"
)

// goldenTableSHA256 pins the canonical JSON of GoldenCases. A change to the rule
// must change the table, and then this hash, on purpose.
const goldenTableSHA256 = "c50f71b6d98ce3c7bf13f525d85438c33bd7fd158deb6bdef8f8ff4fa1bf8e06"

func TestGoldenTablePinned(t *testing.T) {
	b, err := json.Marshal(GoldenCases)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	if got := hex.EncodeToString(sum[:]); got != goldenTableSHA256 {
		t.Fatalf("golden table changed: sha256 %s, pinned %s", got, goldenTableSHA256)
	}
}

// Every combination of the three flags appears exactly once.
func TestGoldenTableCoversEveryCombination(t *testing.T) {
	seen := map[[3]bool]bool{}
	for _, c := range GoldenCases {
		k := [3]bool{c.Verified, c.TestsPassed, c.HumanOverride}
		if seen[k] {
			t.Fatalf("golden table repeats %v", k)
		}
		seen[k] = true
	}
	if len(seen) != 8 {
		t.Fatalf("golden table covers %d of 8 flag combinations", len(seen))
	}
}

func TestDecideMatchesGoldenTable(t *testing.T) {
	for _, c := range GoldenCases {
		r, ok := Decide(c.Outcome())
		if ok != c.Admit || r != c.Reason {
			t.Fatalf("%s: Decide = (%q, %v), golden (%q, %v)", c.Name, r, ok, c.Reason, c.Admit)
		}
		if Admissible(c.Outcome()) != c.Admit {
			t.Fatalf("%s: Admissible disagrees with Decide", c.Name)
		}
	}
}

// The hard line: an outcome that is not verified, did not pass its tests, or was
// overridden by a human is never admitted.
func TestUnverifiedOutcomeNeverAdmitted(t *testing.T) {
	for _, v := range []bool{false, true} {
		for _, tp := range []bool{false, true} {
			for _, h := range []bool{false, true} {
				o := schema.OutcomeLabel{Verified: v, TestsPassed: tp, HumanOverride: h}
				want := v && tp && !h
				if got := Admissible(o); got != want {
					t.Fatalf("unverified outcome admitted or verified refused: %+v admitted=%v want %v", o, got, want)
				}
			}
		}
	}
}

func TestPreferAdmissibleTwin(t *testing.T) {
	ok := schema.OutcomeLabel{Verified: true, TestsPassed: true}
	bad := schema.OutcomeLabel{Verified: true}
	if !Prefer(bad, ok) {
		t.Fatal("dedup tie-break: an admissible twin must replace a non-admissible one")
	}
	if Prefer(ok, bad) {
		t.Fatal("dedup tie-break: a non-admissible twin replaced an admissible one")
	}
	if Prefer(ok, ok) || Prefer(bad, bad) {
		t.Fatal("dedup tie-break: equal twins must keep the first seen")
	}
}
