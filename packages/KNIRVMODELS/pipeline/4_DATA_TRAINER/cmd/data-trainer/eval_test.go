package main

import (
	"math"
	"testing"

	"github.com/lab/hasher/data-trainer/internal/loader"
	gptpkg "knirvmodels/pkg/hands/gpt"
	"knirvmodels/pkg/hashing/schema"
)

// TestHeldOutBPBOnStepCadence ties TG0-G5 together on TG0-G4's step cadence:
// G3 dedups prefix frames, the G5 held-out split is disjoint, and a
// StepEvaluator driven by TrainConfig.EvalFreq measures bits-per-byte on a
// tiny held-out fixture. Pure (no model / gorgonia VM / file I/O), so it is
// deterministic. Mirrors G4's checkpoint_resume_test.go sibling-test pattern.
func TestHeldOutBPBOnStepCadence(t *testing.T) {
	frames := []schema.TrainingFrame{
		{SourceFile: "a", ChunkID: 1, TokenSequence: []int32{1, 2, 3}, TargetTokenID: 4, WindowEnd: 3},
		{SourceFile: "a", ChunkID: 2, TokenSequence: []int32{5, 6, 7}, TargetTokenID: 8, WindowEnd: 3},
		{SourceFile: "b", ChunkID: 1, TokenSequence: []int32{9, 10, 11}, TargetTokenID: 12, WindowEnd: 3},
		{SourceFile: "b", ChunkID: 2, TokenSequence: []int32{13, 14, 15}, TargetTokenID: 16, WindowEnd: 3},
	}
	seqs, stats := loader.DedupSequences(frames)
	if stats.Sequences != 4 {
		t.Fatalf("G3 dedup produced %d sequences, want 4", stats.Sequences)
	}

	// G5 held-out split: disjoint partition (holds for any heldOutPct).
	split := loader.HeldOutSplit(seqs, 50)
	if len(split.Train)+len(split.HeldOut) != len(seqs) {
		t.Fatalf("split not a partition: %d+%d != %d", len(split.Train), len(split.HeldOut), len(seqs))
	}
	seen := map[loader.SequenceKey]bool{}
	for _, s := range split.Train {
		seen[s.Key] = true
	}
	for _, s := range split.HeldOut {
		if seen[s.Key] {
			t.Fatalf("key %+v in both train and held-out", s.Key)
		}
	}

	// Tiny held-out next-token fixture: p=1/2 for each of 4 target tokens,
	// 1 byte/token -> MeanCrossEntropyNats = ln2, BitsPerByte = 1.0
	// (hand-computed, independent of the split's exact membership).
	heldProbs := []float64{0.5, 0.5, 0.5, 0.5}

	// G4 step cadence + G5 EvalFreq (TrainConfig.EvalFreq becomes live).
	cfg := gptpkg.TrainConfig{EvalFreq: 2, BatchSize: 2, NumEpochs: 1}
	ev := gptpkg.NewStepEvaluator(cfg)
	zero := gptpkg.DataCursor{BatchSize: 2, NumExamples: len(seqs), NumEpochs: 1}
	var evals []gptpkg.EvalResult
	gptpkg.WalkBatches(zero, func(b gptpkg.Batch, next gptpkg.DataCursor) bool {
		if ev.DueBatch(b) {
			r := ev.Evaluate(next.Step, heldProbs)
			if math.Abs(r.BPB-1.0) > 1e-12 {
				t.Fatalf("step %d: bpb = %.12g, want 1.0 (p=1/2, 1 byte/token)", r.Step, r.BPB)
			}
			if r.Tokens != len(heldProbs) {
				t.Fatalf("step %d: Tokens = %d, want %d", r.Step, r.Tokens, len(heldProbs))
			}
			evals = append(evals, r)
		}
		return true
	})
	// 4 examples / batch 2 / 1 epoch -> completed steps 1,2; EvalFreq=2 fires at 2.
	if len(evals) != 1 || evals[0].Step != 2 {
		t.Fatalf("fired at %+v, want exactly step 2", evals)
	}
	for _, r := range evals {
		if r.Step%cfg.EvalFreq != 0 {
			t.Fatalf("fired off-cadence at step %d", r.Step)
		}
	}
}
