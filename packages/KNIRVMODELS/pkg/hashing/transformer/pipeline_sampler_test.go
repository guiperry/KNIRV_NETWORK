package transformer

import (
	"fmt"
	"strings"
	"testing"

	gpt "knirvmodels/pkg/hands/gpt"
)

// TG0-G6b transformer-side tests. These cover the `% 100` bucket deletion in
// pipeline.go:parseStage2Result. They are GPU-free and seed-independent (no
// engine, no gorgonia VM — parseStage2Result is called directly with crafted
// logits).

// stage2Valid asserts every field of a Stage2Result is in-schema.
func stage2Valid(t *testing.T, r *Stage2Result, wt WASMType) {
	t.Helper()
	if r == nil {
		t.Fatalf("nil Stage2Result for %s", wt)
	}
	switch wt {
	case WASMTypeRule:
		if len(r.PolicyPrinciples) == 0 {
			t.Fatalf("no PolicyPrinciples for %s", wt)
		}
		for _, p := range r.PolicyPrinciples {
			if p.Priority < 0 || p.Priority > 9 {
				t.Fatalf("Priority %d out of schema range 0..9 (old bucket could be negative)", p.Priority)
			}
		}
	case WASMTypeResolution:
		if !strings.HasPrefix(r.ErrorClass.Name, "Error") {
			t.Fatalf("ErrorClass.Name %q not in schema", r.ErrorClass.Name)
		}
		cats := map[string]bool{"network": true, "type": true, "inference": true, "system": true}
		if !cats[r.ErrorClass.Category] {
			t.Fatalf("ErrorClass.Category %q not in schema enum", r.ErrorClass.Category)
		}
		for _, ct := range r.CoreTechniques {
			if ct.Applicability < 0 || ct.Applicability > 1 {
				t.Fatalf("Applicability %v out of schema range [0,1]", ct.Applicability)
			}
		}
	case WASMTypePatch:
		sevs := map[string]bool{"low": true, "medium": true, "high": true, "critical": true}
		urgs := map[string]bool{"normal": true, "high": true, "immediate": true}
		if !sevs[r.PatchScope.Severity] {
			t.Fatalf("Severity %q not in schema enum", r.PatchScope.Severity)
		}
		if !urgs[r.PatchScope.Urgency] {
			t.Fatalf("Urgency %q not in schema enum", r.PatchScope.Urgency)
		}
		if len(r.AffectedComponents) < 1 || len(r.AffectedComponents) > 3 {
			t.Fatalf("AffectedComponents count %d out of schema range 1..3", len(r.AffectedComponents))
		}
	}
}

// stage2Fingerprint serialises the bucket-derived decision fields so two
// parseStage2Result results can be compared for equality.
func stage2Fingerprint(r *Stage2Result, wt WASMType) string {
	switch wt {
	case WASMTypeRule:
		return fmt.Sprintf("%d/%d", r.PolicyPrinciples[0].Priority, r.PolicyPrinciples[1].Priority)
	case WASMTypeResolution:
		return r.ErrorClass.Name + "/" + r.ErrorClass.Category + "/" + fmt.Sprintf("%.2f", r.CoreTechniques[0].Applicability) + "/" + fmt.Sprintf("%.2f", r.CoreTechniques[1].Applicability)
	case WASMTypePatch:
		return r.PatchScope.Severity + "/" + r.PatchScope.Urgency + "/" + strings.Join(r.AffectedComponents, ",")
	}
	return ""
}

// TestParseStage2ResultDropsPercent100Bucket is the TG0-G6b gate covering the
// bucket removal. The old truncating percent-100 bucket panicked on a
// negative logits[0] (negative enum index) and emitted negative /
// out-of-schema priorities. Every WASMType must now return schema-valid fields
// without panicking.
func TestParseStage2ResultDropsPercent100Bucket(t *testing.T) {
	hs := &HEARTService{}
	const vocab = 16
	for _, wt := range []WASMType{WASMTypeRule, WASMTypeResolution, WASMTypePatch} {
		logits := make([]float32, vocab)
		for i := range logits {
			logits[i] = float32(i) - 8 // logits[0] = -8 (negative -> old bucket panics)
		}
		r, err := hs.parseStage2Result(logits, wt)
		if err != nil {
			t.Fatalf("parseStage2Result(%s): %v", wt, err)
		}
		stage2Valid(t, r, wt)
	}
}

// TestParseStage2ResultUsesConstrainedSamplerNotBucket proves the decision now
// depends on the FULL logits distribution: two inputs with an IDENTICAL
// logits[0] but a high logit at a non-zero schema token must produce different
// decisions. The old percent-100 bucket read only index 0 and would
// have produced identical decisions (and identical bucket) for both.
func TestParseStage2ResultUsesConstrainedSamplerNotBucket(t *testing.T) {
	hs := &HEARTService{}
	const vocab = 16
	base := make([]float32, vocab)
	base[0] = 0.5
	alt := append([]float32(nil), base...)
	alt[2] = 9.0 // high logit on a non-zero, in-schema token

	for _, wt := range []WASMType{WASMTypeRule, WASMTypeResolution, WASMTypePatch} {
		r1, err := hs.parseStage2Result(base, wt)
		if err != nil {
			t.Fatalf("parseStage2Result(base, %s): %v", wt, err)
		}
		r2, err := hs.parseStage2Result(alt, wt)
		if err != nil {
			t.Fatalf("parseStage2Result(alt, %s): %v", wt, err)
		}
		stage2Valid(t, r1, wt)
		stage2Valid(t, r2, wt)
		if stage2Fingerprint(r1, wt) == stage2Fingerprint(r2, wt) {
			t.Fatalf("%s decision ignores the full logits distribution (old bucket read only logits[0])", wt)
		}
	}
}

// TestGptSchemaMaskNeverOutOfSchema is the transformer-side mirror of the
// required masked-sample assertion: the very gpt.Schema mask pipeline.go uses
// must permit ONLY in-schema tokens.
func TestGptSchemaMaskNeverOutOfSchema(t *testing.T) {
	const vocab = 16
	s := gpt.Schema{Enums: []int{2, 7}, Ranges: []gpt.NumericRange{{Min: 10, Max: 12}}}
	allowed := map[int]bool{2: true, 7: true, 10: true, 11: true, 12: true}
	mask := s.TokenMask(vocab)
	if len(mask) != vocab {
		t.Fatalf("mask len = %d, want %d", len(mask), vocab)
	}
	for i := range mask {
		if mask[i] != allowed[i] {
			t.Fatalf("mask[%d] = %v, want %v", i, mask[i], allowed[i])
		}
	}
}

// TestParseStage2ResultFieldsAreDistinct is the r2 regression test for t9 §4
// (the blocking REVISE). r1 sampled both principle priorities (and both
// technique applicabilities) from the SAME mask with the same deterministic
// ArgmaxMasked, so they were ALWAYS equal. g6bDistinct now picks the second
// field with the first EXCLUDED from the mask; for these logits the top-2
// allowed tokens are DISTINCT, so the two fields MUST differ.
func TestParseStage2ResultFieldsAreDistinct(t *testing.T) {
	hs := &HEARTService{}
	const vocab = 16
	logits := make([]float32, vocab)
	for i := range logits {
		logits[i] = -50
	}
	logits[9] = 5.0 // top-1 allowed token (priority 9 / applicability 0.09)
	logits[3] = 4.0 // top-2 allowed token (priority 3 / applicability 0.03), DISTINCT

	rule, err := hs.parseStage2Result(logits, WASMTypeRule)
	if err != nil {
		t.Fatalf("parseStage2Result(rule): %v", err)
	}
	stage2Valid(t, rule, WASMTypeRule)
	if rule.PolicyPrinciples[0].Priority == rule.PolicyPrinciples[1].Priority {
		t.Fatalf("two principle priorities collapsed to one value %d (t9 §4 regression)", rule.PolicyPrinciples[0].Priority)
	}

	res, err := hs.parseStage2Result(logits, WASMTypeResolution)
	if err != nil {
		t.Fatalf("parseStage2Result(resolution): %v", err)
	}
	stage2Valid(t, res, WASMTypeResolution)
	if res.CoreTechniques[0].Applicability == res.CoreTechniques[1].Applicability {
		t.Fatalf("two technique applicabilities collapsed to one value %v (t9 §4 regression)", res.CoreTechniques[0].Applicability)
	}
}

// TestParseStage2ResultAtRealVocabSize closes t9 §5.4 for the transformer
// side: stage-2 values are trusted in production, so parseStage2Result must
// stay in-schema, panic-free and DISTINCT at the REAL vocabulary length
// (gpt.DefaultConfig().VocabSize), where [0,99] is NOT clamped to a 16-token
// vocab. GPU-free: no model, only a []float32 logits vector.
func TestParseStage2ResultAtRealVocabSize(t *testing.T) {
	hs := &HEARTService{}
	vocab := gpt.DefaultConfig().VocabSize
	logits := make([]float32, vocab)
	for i := range logits {
		logits[i] = -1
	}
	// distinct top-2 for the 0..9 priority range
	logits[9] = 8
	logits[4] = 7
	// distinct top-2 for the 0..99 applicability range, with the top ABOVE the
	// 16-token clamp boundary (token 99 is only in-range at real vocab)
	logits[99] = 10
	logits[70] = 9

	for _, wt := range []WASMType{WASMTypeRule, WASMTypeResolution, WASMTypePatch} {
		r, err := hs.parseStage2Result(logits, wt)
		if err != nil {
			t.Fatalf("parseStage2Result(%s) at real vocab %d: %v", wt, vocab, err)
		}
		stage2Valid(t, r, wt)
	}

	rule, err := hs.parseStage2Result(logits, WASMTypeRule)
	if err != nil {
		t.Fatalf("rule at real vocab: %v", err)
	}
	if rule.PolicyPrinciples[0].Priority == rule.PolicyPrinciples[1].Priority {
		t.Fatalf("priorities not distinct at real vocab: %d/%d", rule.PolicyPrinciples[0].Priority, rule.PolicyPrinciples[1].Priority)
	}

	res, err := hs.parseStage2Result(logits, WASMTypeResolution)
	if err != nil {
		t.Fatalf("resolution at real vocab: %v", err)
	}
	if res.CoreTechniques[0].Applicability == res.CoreTechniques[1].Applicability {
		t.Fatalf("applicabilities not distinct at real vocab: %v/%v", res.CoreTechniques[0].Applicability, res.CoreTechniques[1].Applicability)
	}
	// prove the [0,99] range is honored (not clamped): token 99 carries the
	// highest range099 logit, so the top applicability must be 99/100 = 0.99.
	if got := fmt.Sprintf("%.2f", res.CoreTechniques[0].Applicability); got != "0.99" {
		t.Fatalf("top applicability = %s, want 0.99 (token 99 must be allowed at real vocab, not clamped)", got)
	}
}
