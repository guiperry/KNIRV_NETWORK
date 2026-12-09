package gpt

import (
	"testing"
)

// TG0-G6b tests. GPU-free and seed-independent: every assertion is about
// membership in the schema's allowed token set, never about a specific random
// draw, so the package's //go:debug randseednop=0 setting is irrelevant.

// testSchema is a mixed schema: enums {2,7} plus numeric range [10,12].
func testSchema() Schema {
	return Schema{Enums: []int{2, 7}, Ranges: []NumericRange{{Min: 10, Max: 12}}}
}

func testAllowedSet() map[int]bool {
	return map[int]bool{2: true, 7: true, 10: true, 11: true, 12: true}
}

func TestSchemaTokenMask(t *testing.T) {
	const vocab = 16
	mask := testSchema().TokenMask(vocab)
	if len(mask) != vocab {
		t.Fatalf("mask len = %d, want %d", len(mask), vocab)
	}
	want := testAllowedSet()
	for i := range mask {
		if mask[i] != want[i] {
			t.Fatalf("mask[%d] = %v, want %v", i, mask[i], want[i])
		}
	}
	allowed := testSchema().AllowedTokens(vocab)
	if len(allowed) != len(want) {
		t.Fatalf("AllowedTokens = %v, want %d tokens", allowed, len(want))
	}
	for _, t2 := range allowed {
		if !want[t2] {
			t.Fatalf("AllowedTokens returned out-of-schema token %d", t2)
		}
	}
}

// TestSchemaTokenMaskClampsToVocab checks out-of-vocab enums and ranges are
// clamped/ignored rather than producing an out-of-range mask.
func TestSchemaTokenMaskClampsToVocab(t *testing.T) {
	const vocab = 4
	s := Schema{Enums: []int{-1, 99, 2}, Ranges: []NumericRange{{Min: 3, Max: 50}}}
	mask := s.TokenMask(vocab)
	want := map[int]bool{2: true, 3: true}
	for i := range mask {
		if mask[i] != want[i] {
			t.Fatalf("mask[%d] = %v, want %v", i, mask[i], want[i])
		}
	}
	if testSchema().TokenMask(0) != nil {
		t.Fatalf("TokenMask(0) must be nil")
	}
}

// TestSchemaMaskedSampleNeverOutOfSchema is the REQUIRED TG0-G6b test: a
// masked sample never emits an out-of-schema token. Disallowed logits are
// pushed to very large values to prove the mask, not the logits, decides.
func TestSchemaMaskedSampleNeverOutOfSchema(t *testing.T) {
	const vocab = 16
	s := testSchema()
	mask := s.TokenMask(vocab)
	allowed := testAllowedSet()

	logits := make([]float32, vocab)
	for i := range logits {
		logits[i] = float32(i%5) - 2 // some negative, some positive
	}
	// Crank up several DISALLOWED tokens: if the mask were ignored, sampling
	// would almost always return one of these out-of-schema tokens.
	logits[0] = 1e6
	logits[5] = 1e6
	logits[15] = 1e6

	for _, tc := range []struct {
		name        string
		temperature float32
		topK        int
	}{
		{"plain", 1.0, 0},
		{"temperature", 0.7, 0},
		{"topK", 0.8, 3},
		{"temperature+topK", 0.5, 2},
	} {
		for trial := 0; trial < 2000; trial++ {
			tok, err := SampleTokenMasked(logits, tc.temperature, tc.topK, mask)
			if err != nil {
				t.Fatalf("%s: SampleTokenMasked: %v", tc.name, err)
			}
			if !allowed[tok] {
				t.Fatalf("%s: masked sample emitted out-of-schema token %d (allowed %v)", tc.name, tok, allowed)
			}
		}
	}
}

// TestArgmaxMaskedNeverOutOfSchema checks the deterministic member of the
// constrained sampler is also always in-schema, independent of logit values.
func TestArgmaxMaskedNeverOutOfSchema(t *testing.T) {
	const vocab = 16
	for _, logits := range [][]float32{
		{1e6, 0, 0, 0, 0, 1e6, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1e6}, // disallowed are highest
		{-1, -2, -3, -4, -5, -6, -7, -8, -9, -10, -11, -12, -13, -14, -15, -16},
	} {
		tok, err := ArgmaxMasked(logits, testSchema().TokenMask(vocab))
		if err != nil {
			t.Fatalf("ArgmaxMasked: %v", err)
		}
		if !testAllowedSet()[tok] {
			t.Fatalf("ArgmaxMasked emitted out-of-schema token %d", tok)
		}
	}
}

// TestMaskedSampleNoAllowedTokensErrors checks fail-closed behaviour: an empty
// schema (no allowed token) must return an error rather than any token.
func TestMaskedSampleNoAllowedTokensErrors(t *testing.T) {
	const vocab = 16
	empty := Schema{}.TokenMask(vocab) // all false
	logits := make([]float32, vocab)
	if _, err := SampleTokenMasked(logits, 1.0, 0, empty); err == nil {
		t.Fatalf("SampleTokenMasked must error on an empty schema mask")
	}
	if _, err := ArgmaxMasked(logits, empty); err == nil {
		t.Fatalf("ArgmaxMasked must error on an empty schema mask")
	}
	if _, err := SampleTokenMasked(nil, 1.0, 0, nil); err == nil {
		t.Fatalf("SampleTokenMasked must error on empty logits")
	}
}

// TestMaskedSampleOnKVCacheLogits composes TG0-G6b's constrained sampler with
// TG0-G6a's KV-cache inference: logits produced by the incremental cache are
// decoded under a schema mask. This is the genuine stack dependency that makes
// G6b "based on G6a" (sampler_test.go does not compile unless kv_cache.go is
// applied first). GPU-free: KVCacheLogits reads weights only, no gorgonia VM.
func TestMaskedSampleOnKVCacheLogits(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	context := []int{1, 3, 5, 2}
	logits, err := KVCacheLogits(model, context)
	if err != nil {
		t.Fatalf("KVCacheLogits: %v", err)
	}
	s := Schema{Enums: []int{2, 7}, Ranges: []NumericRange{{Min: 10, Max: 12}}}
	mask := s.TokenMask(len(logits))
	allowed := testAllowedSet()
	for trial := 0; trial < 2000; trial++ {
		tok, err := SampleTokenMasked(logits, 0.9, 3, mask)
		if err != nil {
			t.Fatalf("SampleTokenMasked on KV-cache logits: %v", err)
		}
		if !allowed[tok] {
			t.Fatalf("masked sample of KV-cache logits emitted out-of-schema token %d", tok)
		}
	}
}

// TestMaskedSamplerAtRealVocabSize closes t9 §5.4: the unit tests otherwise
// all use a 16-token synthetic vocab. At the REAL vocabulary length
// (DefaultConfig().VocabSize) the numeric range [0,99] is NOT clamped, and the
// masked sampler must still never emit an out-of-schema token. GPU-free: only
// a []float32 logits vector, no model is constructed.
func TestMaskedSamplerAtRealVocabSize(t *testing.T) {
	vocab := DefaultConfig().VocabSize
	s := Schema{Ranges: []NumericRange{{Min: 0, Max: 99}}}
	mask := s.TokenMask(vocab)
	if len(mask) != vocab {
		t.Fatalf("mask len = %d, want real vocab %d", len(mask), vocab)
	}
	if !mask[99] || mask[100] {
		t.Fatalf("at real vocab %d, range [0,99] must allow token 99 and not token 100 (a 16-token clamp would truncate it)", vocab)
	}
	logits := make([]float32, vocab)
	for i := range logits {
		logits[i] = -1
	}
	logits[100] = 1e6     // OUT-of-schema token cranked above the allowed top
	logits[vocab-1] = 1e6 // another out-of-schema token
	logits[99] = 5        // highest ALLOWED logit
	for trial := 0; trial < 2000; trial++ {
		tok, err := SampleTokenMasked(logits, 1.0, 0, mask)
		if err != nil {
			t.Fatalf("SampleTokenMasked: %v", err)
		}
		if !mask[tok] {
			t.Fatalf("masked sample emitted out-of-schema token %d at real vocab", tok)
		}
	}
	argmax, err := ArgmaxMasked(logits, mask)
	if err != nil {
		t.Fatalf("ArgmaxMasked: %v", err)
	}
	if argmax != 99 {
		t.Fatalf("ArgmaxMasked = %d, want 99 (highest allowed logit at real vocab)", argmax)
	}
}
