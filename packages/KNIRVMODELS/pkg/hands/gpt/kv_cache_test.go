package gpt

import (
	"math"
	"testing"
)

// TG0-G6a tests. GPU-free and seed-independent: they compare the incremental
// KV-cache logits against the untouched model.Forward full graph, or assert
// structural properties of the incremental pass. tinyGorgoniteConfig() comes
// from gpt_test.go; no rand.Seed call is made, so these do not interact with
// golden_logits_test.go's //go:debug randseednop=0.

// TestKVCacheMatchesFullForward is the TG0-G6a acceptance gate: incremental
// KV-cache last-position logits must equal the full forward pass's last row
// within a stated tolerance (three_layer_inference.md:671).
//
// Stated tolerance: |got - want| <= kvAbsTol + kvRelTol*|want|, with
// kvAbsTol = kvRelTol = 1e-3. Both paths are pure float32 CPU math with the
// same op sequence (see kv_cache.go); the tolerance absorbs float32
// accumulation-order differences between the graph VM and the incremental
// kernels, and is far tighter than the spread a non-cached/incorrect forward
// would produce.
const (
	kvAbsTol = 1e-3
	kvRelTol = 1e-3
)

func TestKVCacheMatchesFullForward(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	context := []int{1, 3, 5, 2, 4} // length <= ContextLen (6)

	full, err := model.Forward(context)
	if err != nil {
		t.Fatalf("Forward: %v", err)
	}
	if len(full) != len(context)*cfg.VocabSize {
		t.Fatalf("Forward returned %d logits, want %d", len(full), len(context)*cfg.VocabSize)
	}
	want := full[(len(context)-1)*cfg.VocabSize : len(context)*cfg.VocabSize]

	got, err := KVCacheLogits(model, context)
	if err != nil {
		t.Fatalf("KVCacheLogits: %v", err)
	}
	if len(got) != cfg.VocabSize {
		t.Fatalf("cached logits len = %d, want %d", len(got), cfg.VocabSize)
	}
	for i := range want {
		diff := math.Abs(float64(got[i]) - float64(want[i]))
		limit := kvAbsTol + kvRelTol*math.Abs(float64(want[i]))
		if diff > limit {
			t.Fatalf("cached logit %d = %.9g, full forward last row %.9g (|diff| %.3g > %.3g)",
				i, got[i], want[i], diff, limit)
		}
	}
}

// TestKVCacheStepIsIncremental checks that Step appends exactly one cached
// position per call and always returns one row of VocabSize logits.
func TestKVCacheStepIsIncremental(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	cache := NewKVCache(model)
	tokens := []int{2, 4, 6}
	for i, tok := range tokens {
		logits, err := cache.Step(model, tok)
		if err != nil {
			t.Fatalf("Step %d: %v", i, err)
		}
		if len(logits) != cfg.VocabSize {
			t.Fatalf("Step %d returned %d logits, want %d", i, len(logits), cfg.VocabSize)
		}
		if cache.Len() != i+1 {
			t.Fatalf("cache Len = %d after %d steps, want %d", cache.Len(), i+1, i+1)
		}
	}
}

// TestGenerateWithKVCacheProducesRequestedLength mirrors
// TestGenerate_ProducesRequestedLength for the KV-cache inference entry point.
func TestGenerateWithKVCacheProducesRequestedLength(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	out := GenerateWithKVCache(model, []int{1, 2}, 5, 1.0, 0)
	if len(out) != 2+5 {
		t.Fatalf("expected %d tokens, got %d", 2+5, len(out))
	}
	for _, tok := range out {
		if tok < 0 || tok >= cfg.VocabSize {
			t.Fatalf("generated token %d out of vocab range [0,%d)", tok, cfg.VocabSize)
		}
	}
}
