package main

import (
	"testing"

	"github.com/lab/hasher/data-trainer/internal/loader"
	gptpkg "knirvmodels/pkg/hands/gpt"
	"knirvmodels/pkg/hashing/schema"
)

// TestDedupedSequencesResumeReproducesNextBatch ties TG0-G3's deduplicated
// whole sequences to TG0-G4's data cursor: a step-level checkpoint taken over
// the deduped sequence stream reproduces the exact next batch on resume.
// It is pure (no model, no gorgonia VM, no file I/O), so it is deterministic.
func TestDedupedSequencesResumeReproducesNextBatch(t *testing.T) {
	frames := []schema.TrainingFrame{
		{SourceFile: "a", ChunkID: 1, TokenSequence: []int32{1, 2}, TargetTokenID: 3, WindowEnd: 2},
		{SourceFile: "a", ChunkID: 1, TokenSequence: []int32{1, 2, 3}, TargetTokenID: 4, WindowEnd: 3},
		{SourceFile: "a", ChunkID: 1, TokenSequence: []int32{1, 2, 3, 4}, TargetTokenID: 5, WindowEnd: 4},
		{SourceFile: "b", ChunkID: 2, TokenSequence: []int32{9, 8, 7}, TargetTokenID: 6, WindowEnd: 3},
		{SourceFile: "b", ChunkID: 2, TokenSequence: []int32{9, 8, 7}, TargetTokenID: 6, WindowEnd: 3}, // exact dup
	}
	seqs, stats := loader.DedupSequences(frames)
	if stats.Sequences != 2 {
		t.Fatalf("dedup produced %d sequences, want 2 (G3)", stats.Sequences)
	}
	if stats.DuplicatePrefixes == 0 {
		t.Fatalf("expected collapsed duplicate prefixes (G3)")
	}

	const (
		B = 2 // batch size
		E = 3 // epochs
		K = 1 // interrupt after 1 batch
	)
	N := len(seqs)
	zero := gptpkg.DataCursor{BatchSize: B, NumExamples: N, NumEpochs: E}
	full := gptpkg.PlanBatches(zero)

	var trained []gptpkg.Batch
	ck := gptpkg.WalkBatches(zero, func(b gptpkg.Batch, next gptpkg.DataCursor) bool {
		trained = append(trained, b)
		return len(trained) < K
	})

	nextBatch, ok := ck.NextBatch()
	if !ok {
		t.Fatalf("no next batch after checkpoint cursor")
	}
	if nextBatch != full[K] {
		t.Fatalf("resume next batch = %+v, want %+v", nextBatch, full[K])
	}
	resumed := gptpkg.PlanBatches(ck)
	if len(trained)+len(resumed) != len(full) {
		t.Fatalf("trained(%d)+resumed(%d) != full(%d)", len(trained), len(resumed), len(full))
	}
	for i, b := range resumed {
		if b != full[K+i] {
			t.Fatalf("resumed batch %d = %+v, want %+v", i, b, full[K+i])
		}
	}
}
