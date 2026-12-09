package gpt

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
)

// ---- TG0-G6b: Go-side schema-constrained sampler --------------------------
//
// Constrained decoding for the stage field JSON (three_layer_inference.md:279
// and E-1 schema validity). A Schema turns declarative field constraints —
// discrete enums and inclusive numeric ranges — into a vocabulary token mask.
// SampleTokenMasked / ArgmaxMasked then sample/select ONLY tokens the schema
// allows, so a decoded token can never fall out of the schema. All GPU-free,
// deterministic kernels; the mask is the single source of truth that is also
// used by pkg/hashing/transformer/pipeline.go to replace the `% 100` bucket.
//
// This file is authored on top of TG0-G6a: sampler_test.go composes
// SampleTokenMasked with G6a's KVCacheLogits, so this unit does not compile
// unless kv_cache.go (G6a) is applied first (genuine stack dependency).

// NumericRange is an inclusive [Min,Max] range of allowed token IDs for a
// numeric schema field (e.g. the ten digit tokens 0-9 of a numeric value).
type NumericRange struct {
	Min int
	Max int
}

// Schema constrains one decode position to enum token IDs and/or numeric
// ranges of token IDs. Enums and Ranges are unioned; any token ID outside the
// vocabulary [0,VocabSize) is ignored by TokenMask.
type Schema struct {
	Enums  []int
	Ranges []NumericRange
}

// TokenMask returns a VocabSize-length boolean mask: mask[t] is true iff token
// t is allowed by the schema (in Enums or inside a NumericRange) and inside
// the vocabulary. Out-of-range enum/range values are clamped/ignored, so the
// mask is always exactly VocabSize long and safe to index.
func (s Schema) TokenMask(vocabSize int) []bool {
	if vocabSize <= 0 {
		return nil
	}
	mask := make([]bool, vocabSize)
	for _, e := range s.Enums {
		if e >= 0 && e < vocabSize {
			mask[e] = true
		}
	}
	for _, r := range s.Ranges {
		lo, hi := r.Min, r.Max
		if lo < 0 {
			lo = 0
		}
		if hi >= vocabSize {
			hi = vocabSize - 1
		}
		for t := lo; t <= hi && t < vocabSize; t++ {
			if t >= 0 {
				mask[t] = true
			}
		}
	}
	return mask
}

// AllowedTokens returns the ascending, in-vocabulary token IDs permitted by s.
func (s Schema) AllowedTokens(vocabSize int) []int {
	out := make([]int, 0)
	for t, ok := range s.TokenMask(vocabSize) {
		if ok {
			out = append(out, t)
		}
	}
	return out
}

// maskAllowed validates the mask against the logits and returns the indices
// where mask[i] is true. It errors when the mask is empty so a caller can
// never silently sample an out-of-schema token.
func maskAllowed(logits []float32, mask []bool) ([]int, error) {
	if len(logits) == 0 {
		return nil, fmt.Errorf("gpt: empty logits")
	}
	if len(mask) != len(logits) {
		return nil, fmt.Errorf("gpt: mask length %d != logits length %d", len(mask), len(logits))
	}
	allowed := make([]int, 0, len(logits))
	for i := range logits {
		if mask[i] {
			allowed = append(allowed, i)
		}
	}
	if len(allowed) == 0 {
		return nil, fmt.Errorf("gpt: schema mask allows no tokens")
	}
	return allowed, nil
}

// scoredProbs returns temperature-scaled, softmax probabilities over the
// allowed indices only, optionally restricted to the topK highest allowed.
// Disallowed tokens are never considered, so the distribution is entirely
// supported on in-schema tokens.
func scoredProbs(logits []float32, allowed []int, temperature float32, topK int) []float32 {
	scored := make([]float32, len(allowed))
	for k, idx := range allowed {
		v := logits[idx]
		if temperature > 0 && temperature != 1.0 {
			v /= temperature
		}
		scored[k] = v
	}
	maxLogit := scored[0]
	for _, v := range scored {
		if v > maxLogit {
			maxLogit = v
		}
	}
	probs := make([]float32, len(allowed))
	var sum float32
	for k, v := range scored {
		e := float32(math.Exp(float64(v - maxLogit)))
		probs[k] = e
		sum += e
	}
	if sum <= 0 || math.IsNaN(float64(sum)) || math.IsInf(float64(sum), 0) {
		for k := range probs {
			probs[k] = 1 / float32(len(probs))
		}
		return probs
	}
	for k := range probs {
		probs[k] /= sum
	}

	if topK > 0 && topK < len(allowed) {
		order := make([]int, len(allowed))
		for i := range order {
			order[i] = i
		}
		sort.Slice(order, func(a, b int) bool { return probs[order[a]] > probs[order[b]] })
		var kept float32
		for rank, oi := range order {
			if rank >= topK {
				probs[oi] = 0
			} else {
				kept += probs[oi]
			}
		}
		if kept > 0 {
			for i := range probs {
				probs[i] /= kept
			}
		}
	}
	return probs
}

// SampleTokenMasked samples one token whose ID is allowed by mask. Disallowed
// tokens are excluded from the softmax entirely, so the returned token can
// NEVER be out-of-schema. Returns an error if no token is allowed.
func SampleTokenMasked(logits []float32, temperature float32, topK int, mask []bool) (int, error) {
	allowed, err := maskAllowed(logits, mask)
	if err != nil {
		return 0, err
	}
	probs := scoredProbs(logits, allowed, temperature, topK)
	r := rand.Float32()
	var cumulative float32
	for k, p := range probs {
		cumulative += p
		if r < cumulative {
			return allowed[k], nil
		}
	}
	return allowed[len(allowed)-1], nil
}

// ArgmaxMasked deterministically returns the allowed token with the highest
// logit. It is the deterministic member of the constrained sampler and never
// emits an out-of-schema token.
func ArgmaxMasked(logits []float32, mask []bool) (int, error) {
	allowed, err := maskAllowed(logits, mask)
	if err != nil {
		return 0, err
	}
	best := allowed[0]
	bestVal := logits[best]
	for _, i := range allowed[1:] {
		if logits[i] > bestVal {
			best, bestVal = i, logits[i]
		}
	}
	return best, nil
}
