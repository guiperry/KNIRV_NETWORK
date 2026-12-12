package admission

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"

	"knirvmodels/pkg/hashing/schema"
)

// goldenV3SHA256 pins the canonical JSON of GoldenCasesV3 (admission_golden_v3.json). A change to the
// rule changes the table, the file and this pin together, on purpose. The value is computed by the gate
// with sha256sum, never typed by hand.
const goldenV3SHA256 = "c8cd1d21b17d89dd980aa9baaae2a53416d9784bd968bc80762b568a54c75ba3"

func k1Human(action, next string) *schema.OverrideInfo {
	return &schema.OverrideInfo{HumanAction: action, HumanNextPhase: next, VTScope: schema.OverrideVTScopeHumanPath}
}

func k1Confirmed(o schema.OutcomeLabel) Input {
	return Input{Outcome: o, Confirmation: &Confirmation{Valid: true, Class: CandidateClass(o)}}
}

func TestGoldenV3Pinned(t *testing.T) {
	b, err := CanonicalGoldenV3()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	if got := hex.EncodeToString(sum[:]); got != goldenV3SHA256 {
		t.Fatalf("golden v3 table changed: sha256 %s, pinned %s", got, goldenV3SHA256)
	}
	if len(GoldenCasesV3) != 24 {
		t.Fatalf("golden v3 has %d rows, want 24", len(GoldenCasesV3))
	}
	admitting := 0
	for _, c := range GoldenCasesV3 {
		if c.Admit {
			admitting++
		}
	}
	if admitting != 2 {
		t.Fatalf("golden v3 admits %d rows, want exactly 2 (gold and contrast)", admitting)
	}
}

func TestGoldenFileMatchesTable(t *testing.T) {
	want, err := CanonicalGoldenV3()
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("testdata/admission_golden_v3.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("testdata/admission_golden_v3.json differs from the table: regenerate it with goldengen (%d bytes, want %d)", len(got), len(want))
	}
}

func TestGoldenV3CoversEveryCombination(t *testing.T) {
	seen := map[[4]string]bool{}
	for _, c := range GoldenCasesV3 {
		k := [4]string{boolStr(c.Verified), boolStr(c.TestsPassed), boolStr(c.HumanOverride), c.Confirmation}
		if seen[k] {
			t.Fatalf("golden v3 repeats %v", k)
		}
		seen[k] = true
	}
	if len(seen) != 24 {
		t.Fatalf("golden v3 covers %d of 24 combinations", len(seen))
	}
}

func boolStr(b bool) string {
	if b {
		return "T"
	}
	return "F"
}

func TestClassifyMatchesGoldenV3(t *testing.T) {
	for _, c := range GoldenCasesV3 {
		cl, why := Classify(c.Input())
		if cl != c.Class || why != c.Reason || (cl != ClassNone) != c.Admit {
			t.Fatalf("%s: Classify = (%q, %q), golden (%q, %q, admit %v)", c.Name, cl, why, c.Class, c.Reason, c.Admit)
		}
	}
}

// The hard line: an override is never gold, whatever the flags and the confirmation say.
func TestOverrideNeverGold(t *testing.T) {
	for _, c := range GoldenCasesV3 {
		if c.HumanOverride && c.Class == ClassGold {
			t.Fatalf("%s: an override row is gold in the table", c.Name)
		}
		if cl, _ := Classify(c.Input()); c.HumanOverride && cl == ClassGold {
			t.Fatalf("%s: an override was classified gold", c.Name)
		}
	}
	o := schema.OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true, Override: k1Human("revise", "plan")}
	if cl, _ := Classify(Input{Outcome: o, Confirmation: &Confirmation{Valid: true, Class: ClassGold}}); cl == ClassGold {
		t.Fatal("a gold confirmation made an override gold")
	}
}

func TestContrastNeedsConfirmation(t *testing.T) {
	o := schema.OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true, Override: k1Human("revise", "plan")}
	if cl, _ := Classify(Input{Outcome: o}); cl != ClassNone {
		t.Fatalf("an override without a confirmation was classified %q", cl)
	}
	if cl, _ := Classify(k1Confirmed(o)); cl != ClassContrast {
		t.Fatalf("a confirmed human-path override was classified %q, want contrast", cl)
	}
}

func TestContrastNeedsHumanAction(t *testing.T) {
	for name, ov := range map[string]*schema.OverrideInfo{
		"no block":       nil,
		"no action":      k1Human("", "plan"),
		"no next phase":  k1Human("revise", ""),
		"empty block":    {VTScope: schema.OverrideVTScopeHumanPath},
		"action missing": {HumanNextPhase: "plan", VTScope: schema.OverrideVTScopeHumanPath},
	} {
		o := schema.OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true, Override: ov}
		if cl, _ := Classify(k1Confirmed(o)); cl != ClassNone {
			t.Fatalf("override %s was classified %q", name, cl)
		}
	}
}

func TestContrastNeedsActionAndNextPhase(t *testing.T) {
	o := schema.OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true, Override: k1Human("revise", "")}
	if cl, _ := Classify(k1Confirmed(o)); cl != ClassNone {
		t.Fatalf("an override without a next phase was classified %q", cl)
	}
}

func TestContrastNeedsHumanPathScope(t *testing.T) {
	for _, scope := range []string{"", "supervisor_path", "human path", "HUMAN_PATH"} {
		o := schema.OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true,
			Override: &schema.OverrideInfo{HumanAction: "revise", HumanNextPhase: "plan", VTScope: scope}}
		if cl, _ := Classify(k1Confirmed(o)); cl != ClassNone {
			t.Fatalf("vt_scope %q was classified %q", scope, cl)
		}
	}
}

func TestContrastRejectsStopAndAbort(t *testing.T) {
	for _, a := range []string{"stop", "abort"} {
		o := schema.OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true, Override: k1Human(a, "done")}
		if cl, _ := Classify(k1Confirmed(o)); cl != ClassNone {
			t.Fatalf("a %s override was classified %q although V and T held", a, cl)
		}
	}
}

// V and T describe the human's path: missing either one is none, and a signature does not change that.
func TestContrastNeedsHumanPathVT(t *testing.T) {
	for _, vt := range [][2]bool{{true, false}, {false, true}, {false, false}} {
		o := schema.OutcomeLabel{Verified: vt[0], TestsPassed: vt[1], HumanOverride: true, Override: k1Human("revise", "plan")}
		if cl, _ := Classify(Input{Outcome: o, Confirmation: &Confirmation{Valid: true, Class: ClassContrast}}); cl != ClassNone {
			t.Fatalf("an override with V=%v T=%v was classified %q", vt[0], vt[1], cl)
		}
	}
}

func TestSignatureDoesNotOverrideVT(t *testing.T) {
	o := schema.OutcomeLabel{Verified: true, TestsPassed: false, HumanOverride: true, Override: k1Human("revise", "plan")}
	for _, cf := range []Class{ClassGold, ClassContrast} {
		if cl, _ := Classify(Input{Outcome: o, Confirmation: &Confirmation{Valid: true, Class: cf}}); cl != ClassNone {
			t.Fatalf("a valid %s confirmation admitted an outcome that is not V and T: %q", cf, cl)
		}
	}
}

// A confirmation is bound to its class: one signed for gold cannot admit a contrast and the reverse.
func TestConfirmationClassBound(t *testing.T) {
	gold := schema.OutcomeLabel{Verified: true, TestsPassed: true}
	contrast := schema.OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true, Override: k1Human("revise", "plan")}
	if cl, _ := Classify(Input{Outcome: contrast, Confirmation: &Confirmation{Valid: true, Class: ClassGold}}); cl != ClassNone {
		t.Fatalf("a gold confirmation admitted a contrast: %q", cl)
	}
	if cl, _ := Classify(Input{Outcome: gold, Confirmation: &Confirmation{Valid: true, Class: ClassContrast}}); cl != ClassNone {
		t.Fatalf("a contrast confirmation admitted gold: %q", cl)
	}
	if cl, _ := Classify(k1Confirmed(gold)); cl != ClassGold {
		t.Fatalf("a confirmed V and T outcome was %q, want gold", cl)
	}
}

// An invalid confirmation is none; it never falls back to "unconfirmed".
func TestInvalidConfirmationNeverFallsBack(t *testing.T) {
	gold := schema.OutcomeLabel{Verified: true, TestsPassed: true}
	if cl, _ := Classify(Input{Outcome: gold, Confirmation: &Confirmation{Valid: false, Class: ClassGold}}); cl != ClassNone {
		t.Fatalf("an invalid confirmation admitted gold: %q", cl)
	}
}

func TestPreferClassRanksGoldAboveContrast(t *testing.T) {
	if !PreferClass(ClassNone, ClassContrast) || !PreferClass(ClassContrast, ClassGold) || !PreferClass(ClassNone, ClassGold) {
		t.Fatal("a higher class must replace a lower one")
	}
	if PreferClass(ClassGold, ClassContrast) || PreferClass(ClassContrast, ClassNone) || PreferClass(ClassGold, ClassGold) || PreferClass(ClassNone, ClassNone) {
		t.Fatal("a lower or equal class must not replace the kept one")
	}
}

func TestOverrideKeyIgnoresNote(t *testing.T) {
	a := schema.OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true, Override: k1Human("revise", "plan")}
	b := a
	noted := *a.Override
	noted.Note, noted.RedactionVersion = "wording differs", "r1"
	b.Override = &noted
	if OverrideKey(a) == "" || OverrideKey(a) != OverrideKey(b) {
		t.Fatal("the same human choice with a different note must have the same key")
	}
	other := a
	changed := *a.Override
	changed.HumanAction = "rework"
	other.Override = &changed
	if OverrideKey(a) == OverrideKey(other) {
		t.Fatal("different human actions must have different keys")
	}
	if OverrideKey(schema.OutcomeLabel{Verified: true, TestsPassed: true}) != "" {
		t.Fatal("a gold outcome must have no override key")
	}
}

// The v2 rule stays as it is until K2 and K5 re-point their sites.
func TestV2RuleStillThere(t *testing.T) {
	if Gate != "verified-outcome-v2" || GateV3 != "verified-outcome-v3" {
		t.Fatalf("gates: %q %q", Gate, GateV3)
	}
	if !Admissible(schema.OutcomeLabel{Verified: true, TestsPassed: true}) || Admissible(schema.OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true}) {
		t.Fatal("the v2 compat rule changed")
	}
}
