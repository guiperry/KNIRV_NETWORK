package gpt

import (
	"fmt"
	"math"
)

// ---- TG0-G6a: KV-cache inference -------------------------------------------
//
// A real, incremental decode cache. buildGraph/Forward rebuild the whole
// transformer graph for the entire context on every call and recompute every
// position's keys and values. Autoregressive decode only ever needs the NEW
// position's logits, so this cache stores each layer's per-head keys and
// values for every position already seen and, at each step, computes just the
// final position's forward pass from those cached values. Past positions are
// never recomputed.
//
// The arithmetic deliberately mirrors buildGraph / foxMultiHeadAttention /
// feedForward op-for-op (the same float32 matmuls, softmax over keys, FoX
// decay alpha^(pos-key), sinusoidal positional encoding, Tanh FFN, residual
// adds and output projection). For the LAST position of a context of length N
// every key 0..N-1 is valid (the causal mask only affects future keys, of
// which the last row has none), so the cached last-position logits equal
// Forward(context)'s last row up to float32 accumulation order — the property
// asserted by kv_cache_test.go within a stated tolerance.
//
// GPU-free and seed-independent: the cache only reads the model's persisted
// tensors and never mutates them. It does not import gorgonia, so it adds no
// new VM/graph dependency and does not touch gpt.go (no collision with the
// G1/G2/G4r2/G5 gpt.go hunks).

// kvLayerCache holds one transformer layer's cached keys/values per head.
// k[h]/v[h] are flattened [n*headDim] row-major: row j occupies
// [j*headDim:(j+1)*headDim]. n is the number of cached positions.
type kvLayerCache struct {
	k [][]float32
	v [][]float32
	n int
}

// KVCache is the incremental inference state for one GPT.
type KVCache struct {
	cfg    *Config
	layers []kvLayerCache
	tokens []int
}

// NewKVCache builds an empty cache bound to model's architecture.
func NewKVCache(model *GPT) *KVCache {
	cfg := model.config
	cache := &KVCache{cfg: cfg, layers: make([]kvLayerCache, cfg.NumLayers)}
	for l := range cache.layers {
		cache.layers[l].k = make([][]float32, cfg.NumHeads)
		cache.layers[l].v = make([][]float32, cfg.NumHeads)
	}
	return cache
}

// Len reports how many positions have been cached.
func (c *KVCache) Len() int { return len(c.tokens) }

// rowMatMul computes [1,inDim] x [inDim,outDim] -> [1,outDim] in float32,
// matching gorgonia.Mul for a single row vector (w is [inDim,outDim] row-major).
func rowMatMul(x, w []float32, inDim, outDim int) []float32 {
	out := make([]float32, outDim)
	for in := 0; in < inDim; in++ {
		xv := x[in]
		base := in * outDim
		for o := 0; o < outDim; o++ {
			out[o] += xv * w[base+o]
		}
	}
	return out
}

// positionEncoding returns the [EmbedDim] sinusoidal encoding for position p.
// It is the row-p slice of sinusoidalPositionalEncoding(g, N, EmbedDim): the
// formula depends only on p, not on N, so the incremental pass reproduces the
// full graph's row exactly.
func (c *KVCache) positionEncoding(p int) []float32 {
	dim := c.cfg.EmbedDim
	enc := make([]float32, dim)
	for i := 0; i < dim; i++ {
		angle := float64(p) / math.Pow(10000, float64(2*(i/2))/float64(dim))
		if i%2 == 0 {
			enc[i] = float32(math.Sin(angle))
		} else {
			enc[i] = float32(math.Cos(angle))
		}
	}
	return enc
}

// kvEmbeddingRow returns the [EmbedDim] embedding row for token tok, matching
// buildGraph's one-hot lookup (tok % VocabSize, negatives wrapped). Named
// distinctly from G1's (*GPT).embeddingRow, which returns only a row index.
func (c *KVCache) kvEmbeddingRow(model *GPT, tok int) ([]float32, error) {
	dim := c.cfg.EmbedDim
	idx := tok % c.cfg.VocabSize
	if idx < 0 {
		idx += c.cfg.VocabSize
	}
	data, ok := model.embeddings.Data().([]float32)
	if !ok {
		return nil, fmt.Errorf("KVCache: unexpected embeddings value type %T", model.embeddings.Data())
	}
	if (idx+1)*dim > len(data) {
		return nil, fmt.Errorf("KVCache: embeddings too small for token %d", tok)
	}
	row := make([]float32, dim)
	copy(row, data[idx*dim:(idx+1)*dim])
	return row, nil
}

// Step consumes one token at the next position and returns that position's
// [VocabSize] logits. Successive calls never recompute past positions; they
// append one row of keys/values per layer per head and run a single-position
// forward against them.
func (c *KVCache) Step(model *GPT, tok int) ([]float32, error) {
	cfg := c.cfg
	if cfg.EmbedDim <= 0 || cfg.NumHeads <= 0 || cfg.VocabSize <= 0 {
		return nil, fmt.Errorf("KVCache.Step: invalid config")
	}
	headDim := cfg.EmbedDim / cfg.NumHeads
	if headDim <= 0 {
		return nil, fmt.Errorf("KVCache.Step: invalid headDim")
	}
	p := len(c.tokens) // absolute position of this token
	c.tokens = append(c.tokens, tok)

	emb, err := c.kvEmbeddingRow(model, tok)
	if err != nil {
		return nil, err
	}
	pos := c.positionEncoding(p)
	x := make([]float32, cfg.EmbedDim)
	for i := range x {
		x[i] = emb[i] + pos[i]
	}

	scale := float32(1.0 / math.Sqrt(float64(headDim)))
	alpha := cfg.DecayAlpha
	if alpha <= 0 || alpha > 1 {
		alpha = 1
	}

	for l, lp := range model.layers {
		if l >= len(c.layers) {
			break
		}
		lc := &c.layers[l]
		concat := make([]float32, cfg.NumHeads*headDim) // == EmbedDim

		// FoX decay for the last row i=p: decay[j] = alpha^(p-j), built with
		// the same repeated float32 multiply as foxDecayMatrix(g, p+1, alpha).
		decay := make([]float32, p+1)
		v := float32(1.0)
		for j := p; j >= 0; j-- {
			decay[j] = v
			v *= alpha
		}

		for h := 0; h < cfg.NumHeads; h++ {
			wq := lp.wQuery[h].Data().([]float32)
			wk := lp.wKey[h].Data().([]float32)
			wv := lp.wValue[h].Data().([]float32)
			q := rowMatMul(x, wq, cfg.EmbedDim, headDim)
			k := rowMatMul(x, wk, cfg.EmbedDim, headDim)
			vv := rowMatMul(x, wv, cfg.EmbedDim, headDim)

			// append this position's key/value to the cache
			lc.k[h] = append(lc.k[h], k...)
			lc.v[h] = append(lc.v[h], vv...)

			// scores over cached keys 0..p (last row has no masked future keys)
			scores := make([]float32, p+1)
			for j := 0; j <= p; j++ {
				kj := lc.k[h][j*headDim : (j+1)*headDim]
				var dot float32
				for d := 0; d < headDim; d++ {
					dot += q[d] * kj[d]
				}
				scores[j] = dot * scale
			}
			// stable softmax over keys
			maxScore := scores[0]
			for _, s := range scores {
				if s > maxScore {
					maxScore = s
				}
			}
			weights := make([]float32, p+1)
			var sum float32
			for j, s := range scores {
				e := float32(math.Exp(float64(s - maxScore)))
				weights[j] = e
				sum += e
			}
			if sum > 0 {
				for j := range weights {
					weights[j] /= sum
				}
			}
			// headOut = sum_j softmax[j]*decay[j]*value[j]
			headOut := make([]float32, headDim)
			for j := 0; j <= p; j++ {
				w := weights[j] * decay[j]
				vj := lc.v[h][j*headDim : (j+1)*headDim]
				for d := 0; d < headDim; d++ {
					headOut[d] += w * vj[d]
				}
			}
			copy(concat[h*headDim:(h+1)*headDim], headOut)
		}
		lc.n = p + 1

		// attention output projection + residual
		wo := lp.wOutput.Data().([]float32)
		attn := rowMatMul(concat, wo, cfg.EmbedDim, cfg.EmbedDim)
		for i := range x {
			x[i] += attn[i]
		}
		// FFN: Tanh(x*w1)*w2 + residual
		w1 := lp.w1.Data().([]float32)
		w2 := lp.w2.Data().([]float32)
		hidden := rowMatMul(x, w1, cfg.EmbedDim, cfg.FFNHiddenDim)
		for i := range hidden {
			hidden[i] = float32(math.Tanh(float64(hidden[i])))
		}
		ff := rowMatMul(hidden, w2, cfg.FFNHiddenDim, cfg.EmbedDim)
		for i := range x {
			x[i] += ff[i]
		}
	}

	outProj := model.outputProj.Data().([]float32)
	logits := rowMatMul(x, outProj, cfg.EmbedDim, cfg.VocabSize)
	return logits, nil
}

// KVCacheLogits runs a fresh incremental pass over tokenIDs and returns the
// final position's [VocabSize] logits. It is the KV-cache equivalent of
// Forward(tokenIDs)[(len-1)*VocabSize : len*VocabSize].
func KVCacheLogits(model *GPT, tokenIDs []int) ([]float32, error) {
	cache := NewKVCache(model)
	var last []float32
	var err error
	for _, tok := range tokenIDs {
		last, err = cache.Step(model, tok)
		if err != nil {
			return nil, err
		}
	}
	return last, nil
}

// GenerateWithKVCache is the KV-cache inference entry point: it prefills
// startTokens through the cache, then samples maxNewTokens tokens from each
// step's cached logits. It mirrors Generate but never re-runs a full forward
// over the whole context at every step.
func GenerateWithKVCache(model *GPT, startTokens []int, maxNewTokens int, temperature float32, topK int) []int {
	cache := NewKVCache(model)
	tokens := append([]int(nil), startTokens...)
	var logits []float32
	var err error
	for _, tok := range tokens {
		logits, err = cache.Step(model, tok)
		if err != nil {
			return tokens
		}
	}
	for i := 0; i < maxNewTokens; i++ {
		if len(logits) == 0 {
			break
		}
		next := SampleToken(logits, temperature, topK)
		tokens = append(tokens, next)
		logits, err = cache.Step(model, next)
		if err != nil {
			break
		}
	}
	return tokens
}
