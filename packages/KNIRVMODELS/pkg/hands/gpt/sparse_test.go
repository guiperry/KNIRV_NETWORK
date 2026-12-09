package gpt

import (
	"math"
	"testing"
)

// TG0-G1 tests. All are CPU-only and seed-independent: they compare the
// sparse path against the untouched dense path (Forward) or assert that rows
// for tokens that never appear are byte-identical, so no fixed random seed is
// required. tinyGorgoniteConfig() comes from gpt_test.go.

func TestSparseEmbeddingGatherReadsOnlyPresentRows(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	tokens := []int{1, 3, 1, 5} // token 1 repeats on purpose

	got, err := model.SparseEmbeddingGather(tokens)
	if err != nil {
		t.Fatalf("SparseEmbeddingGather: %v", err)
	}
	if len(got) != len(tokens)*cfg.EmbedDim {
		t.Fatalf("gathered %d values, want %d", len(got), len(tokens)*cfg.EmbedDim)
	}
	emb := model.embeddings.Data().([]float32)
	for i, tok := range tokens {
		for d := 0; d < cfg.EmbedDim; d++ {
			if got[i*cfg.EmbedDim+d] != emb[tok*cfg.EmbedDim+d] {
				t.Fatalf("gathered row %d (token %d) dim %d = %v, want embedding row %v",
					i, tok, d, got[i*cfg.EmbedDim+d], emb[tok*cfg.EmbedDim+d])
			}
		}
	}
}

func TestApplySparseEmbeddingUpdateTouchesOnlyPresentRows(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	tokens := []int{1, 3, 1} // duplicate token: deltas must be summed

	before, err := model.SparseEmbeddingGather(tokens)
	if err != nil {
		t.Fatalf("SparseEmbeddingGather: %v", err)
	}
	emb := model.embeddings.Data().([]float32)
	snapshot := append([]float32(nil), emb...)

	after := make([]float32, len(before))
	copy(after, before)
	for i := range after {
		after[i] += 0.5 + float32(i%3)*0.25
	}

	// The expected result is the original embeddings with each gathered
	// delta added to its token row (duplicates accumulated).
	want := append([]float32(nil), snapshot...)
	for i, tok := range tokens {
		for d := 0; d < cfg.EmbedDim; d++ {
			want[tok*cfg.EmbedDim+d] += after[i*cfg.EmbedDim+d] - before[i*cfg.EmbedDim+d]
		}
	}

	if err := model.applySparseEmbeddingUpdate(tokens, before, after); err != nil {
		t.Fatalf("applySparseEmbeddingUpdate: %v", err)
	}
	for i := range want {
		if emb[i] != want[i] {
			t.Fatalf("embeddings[%d] = %v, want %v (rows for absent tokens must be byte-identical)", i, emb[i], want[i])
		}
	}
}

func TestForwardLastPositionMatchesForwardLastRow(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	tokens := []int{3, 1, 4, 1, 5, 9}

	full, err := model.Forward(tokens)
	if err != nil {
		t.Fatalf("Forward: %v", err)
	}
	last, err := model.ForwardLastPosition(tokens)
	if err != nil {
		t.Fatalf("ForwardLastPosition: %v", err)
	}
	if len(last) != cfg.VocabSize {
		t.Fatalf("last-position logits length = %d, want %d (only one row)", len(last), cfg.VocabSize)
	}
	want := full[(len(tokens)-1)*cfg.VocabSize:]
	for i := range want {
		diff := math.Abs(float64(last[i]) - float64(want[i]))
		limit := 1e-4 + 1e-4*math.Abs(float64(want[i]))
		if diff > limit {
			t.Fatalf("last-position logit %d = %.9g, full forward last row %.9g (|diff| %.3g > %.3g)",
				i, last[i], want[i], diff, limit)
		}
	}
}

func TestTrainStepSparseUpdatesOnlyPresentEmbeddingRows(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	tokens := []int{1, 2, 3, 4}
	targets := []int{2, 3, 4, 5}

	emb := model.embeddings.Data().([]float32)
	before := append([]float32(nil), emb...)
	loss, err := model.TrainStepSparse(tokens, targets, 0.05)
	if err != nil {
		t.Fatalf("TrainStepSparse: %v", err)
	}
	if math.IsNaN(float64(loss)) || math.IsInf(float64(loss), 0) {
		t.Fatalf("loss must be finite, got %v", loss)
	}
	present := map[int]bool{1: true, 2: true, 3: true, 4: true}
	for row := 0; row < cfg.VocabSize; row++ {
		if present[row] {
			continue
		}
		for d := 0; d < cfg.EmbedDim; d++ {
			if emb[row*cfg.EmbedDim+d] != before[row*cfg.EmbedDim+d] {
				t.Fatalf("embedding row %d (absent token) changed after sparse step", row)
			}
		}
	}
}

func TestTrainStepSparseLossDecreases(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	tokens := []int{1, 2, 3, 4}
	targets := []int{2, 3, 4, 5}

	first, err := model.TrainStepSparse(tokens, targets, 0.05)
	if err != nil {
		t.Fatalf("TrainStepSparse: %v", err)
	}
	var last float32
	for step := 0; step < 40; step++ {
		last, err = model.TrainStepSparse(tokens, targets, 0.05)
		if err != nil {
			t.Fatalf("TrainStepSparse at step %d: %v", step, err)
		}
		if math.IsNaN(float64(last)) || math.IsInf(float64(last), 0) {
			t.Fatalf("loss became non-finite at step %d: %v", step, last)
		}
	}
	if last >= first {
		t.Fatalf("expected sparse loss to decrease: first=%.4f last=%.4f", first, last)
	}
}

func TestTrainStepLastPositionLossFinite(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	tokens := []int{1, 2, 3, 4}

	emb := model.embeddings.Data().([]float32)
	before := append([]float32(nil), emb...)
	loss, err := model.TrainStepLastPosition(tokens, 5, 0.05)
	if err != nil {
		t.Fatalf("TrainStepLastPosition: %v", err)
	}
	if math.IsNaN(float64(loss)) || math.IsInf(float64(loss), 0) {
		t.Fatalf("loss must be finite, got %v", loss)
	}
	present := map[int]bool{1: true, 2: true, 3: true, 4: true}
	for row := 0; row < cfg.VocabSize; row++ {
		if present[row] {
			continue
		}
		for d := 0; d < cfg.EmbedDim; d++ {
			if emb[row*cfg.EmbedDim+d] != before[row*cfg.EmbedDim+d] {
				t.Fatalf("embedding row %d (absent token) changed after last-position step", row)
			}
		}
	}
}

func TestTrainModelSparseEmbeddingOptIn(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	dataset := DatasetFromWindows([][]int{{1, 2, 3, 4, 5}})

	emb := model.embeddings.Data().([]float32)
	before := append([]float32(nil), emb...)
	trainCfg := TrainConfig{
		LearningRate:    0.05,
		NumEpochs:       1,
		BatchSize:       1,
		GradientClip:    1.0,
		MaxSteps:        1,
		SparseEmbedding: true,
	}
	if err := TrainModel(model, dataset, trainCfg); err != nil {
		t.Fatalf("TrainModel (SparseEmbedding): %v", err)
	}
	present := map[int]bool{1: true, 2: true, 3: true, 4: true}
	for row := 0; row < cfg.VocabSize; row++ {
		if present[row] {
			continue
		}
		for d := 0; d < cfg.EmbedDim; d++ {
			if emb[row*cfg.EmbedDim+d] != before[row*cfg.EmbedDim+d] {
				t.Fatalf("embedding row %d (absent token) changed under TrainModel sparse opt-in", row)
			}
		}
	}
}
