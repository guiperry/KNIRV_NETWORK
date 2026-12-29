package gpt

import (
	"math"
	"math/rand"
	"testing"

	"gorgonia.org/gorgonia"
)

// t1030RefMeanCE is the float64 mean cross-entropy of logits [L x V] vs targets
// (max-shifted log-sum-exp, no graph involved).
func t1030RefMeanCE(logits []float32, targets []int, V int) float64 {
	var summed float64
	for i, tgt := range targets {
		row := logits[i*V : (i+1)*V]
		m := math.Inf(-1)
		for _, v := range row {
			m = math.Max(m, float64(v))
		}
		var s float64
		for _, v := range row {
			s += math.Exp(float64(v) - m)
		}
		summed += m + math.Log(s) - float64(row[tgt])
	}
	return summed / float64(len(targets))
}

// TestT1030CrossEntropyBuildGraphMatchesMeanCE: the loss built inside
// buildGraph (non-constant logits, the training path) must equal the float64
// mean CE of Forward logits for the same weights and targets. Fails on HEAD
// (T-919: ~250x), must pass with the T-1030 crossEntropyLoss fix.
func TestT1030CrossEntropyBuildGraphMatchesMeanCE(t *testing.T) {
	cfg := &Config{
		VocabSize: 512, EmbedDim: 64, NumHeads: 4, NumLayers: 2,
		ContextLen: 64, FFNHiddenDim: 256, DecayAlpha: 1.0,
	}
	rng := rand.New(rand.NewSource(1030))
	toks := make([]int, cfg.ContextLen)
	tgts := make([]int, cfg.ContextLen)
	for j := range toks {
		toks[j] = rng.Intn(cfg.VocabSize)
		tgts[j] = rng.Intn(cfg.VocabSize)
	}
	model := NewGPT(cfg)
	fwd, err := model.Forward(toks)
	if err != nil {
		t.Fatalf("Forward: %v", err)
	}
	ref := t1030RefMeanCE(fwd, tgts, cfg.VocabSize)

	b, err := model.buildGraph(toks, tgts)
	if err != nil {
		t.Fatalf("buildGraph: %v", err)
	}
	vm := gorgonia.NewTapeMachine(b.graph)
	defer vm.Close()
	if err := vm.RunAll(); err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	got, ok := b.loss.Value().Data().(float32)
	if !ok {
		t.Fatalf("loss value type %T", b.loss.Value().Data())
	}
	t.Logf("T1030 ref_mean_ce=%.6f buildgraph_loss=%.6f ln(V)=%.4f", ref, got, math.Log(float64(cfg.VocabSize)))
	if math.Abs(float64(got)-ref) > 1e-3*math.Max(1, math.Abs(ref)) {
		t.Fatalf("buildGraph loss %.6f != float64 mean CE %.6f", got, ref)
	}
}
