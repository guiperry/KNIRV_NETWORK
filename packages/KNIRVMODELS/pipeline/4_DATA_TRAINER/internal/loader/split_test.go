package loader

import (
	"reflect"
	"testing"

	"knirvmodels/pkg/hashing/schema"
)

// TG0-G5 deterministic held-out-split tests. Seed-independent.

// testSequences builds deduped sequences from prefix frames via TG0-G3's
// DedupSequences (genuine G3 dependency), returning one Sequence per key.
func testSequences(t *testing.T) []Sequence {
	t.Helper()
	frames := []schema.TrainingFrame{
		{SourceFile: "a.txt", ChunkID: 1, TokenSequence: []int32{1, 2}, TargetTokenID: 3, WindowEnd: 2},
		{SourceFile: "a.txt", ChunkID: 1, TokenSequence: []int32{1, 2, 3}, TargetTokenID: 4, WindowEnd: 3},
		{SourceFile: "b.txt", ChunkID: 1, TokenSequence: []int32{5, 6}, TargetTokenID: 7, WindowEnd: 2},
		{SourceFile: "b.txt", ChunkID: 2, TokenSequence: []int32{8, 9}, TargetTokenID: 10, WindowEnd: 2},
		{SourceFile: "c.txt", ChunkID: 1, TokenSequence: []int32{11, 12}, TargetTokenID: 13, WindowEnd: 2},
		{SourceFile: "c.txt", ChunkID: 2, TokenSequence: []int32{14, 15}, TargetTokenID: 16, WindowEnd: 2},
	}
	seqs, stats := DedupSequences(frames)
	if stats.Sequences != 5 || stats.DuplicatePrefixes != 1 {
		t.Fatalf("DedupSequences: %d seqs, %d dup prefixes (want 5,1)", stats.Sequences, stats.DuplicatePrefixes)
	}
	return seqs
}

func splitKeys(seqs []Sequence) map[SequenceKey]bool {
	m := make(map[SequenceKey]bool)
	for _, s := range seqs {
		m[s.Key] = true
	}
	return m
}

// TestHeldOutSplitDisjoint — REQUIRED: the split is a disjoint partition.
func TestHeldOutSplitDisjoint(t *testing.T) {
	seqs := testSequences(t)
	split := HeldOutSplit(seqs, 40)
	train, held := splitKeys(split.Train), splitKeys(split.HeldOut)
	if len(split.Train)+len(split.HeldOut) != len(seqs) {
		t.Fatalf("partition lost/duplicated sequences: %d+%d != %d", len(split.Train), len(split.HeldOut), len(seqs))
	}
	for k := range train {
		if held[k] {
			t.Fatalf("key %+v appears in BOTH train and held-out", k)
		}
	}
	for k := range held {
		if train[k] {
			t.Fatalf("key %+v appears in BOTH train and held-out", k)
		}
	}
	// every input key is covered exactly once across the two sets
	for k := range splitKeys(seqs) {
		if !train[k] && !held[k] {
			t.Fatalf("key %+v missing from split", k)
		}
	}
	// edge cases: 0% -> nothing held out; 100% -> everything held out.
	if len(HeldOutSplit(seqs, 0).HeldOut) != 0 {
		t.Fatalf("0%% must hold out nothing")
	}
	if len(HeldOutSplit(seqs, 100).Train) != 0 {
		t.Fatalf("100%% must hold out everything")
	}
}

// TestHeldOutSplitStable — REQUIRED: reproducible, order-independent, and
// identity-stable (a sequence never moves when other sequences are added).
func TestHeldOutSplitStable(t *testing.T) {
	seqs := testSequences(t)
	a := HeldOutSplit(seqs, 40)
	b := HeldOutSplit(seqs, 40)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("repeated HeldOutSplit is not reproducible")
	}
	// reversed input order must give the identical split (key-sorted output)
	rev := make([]Sequence, len(seqs))
	for i := range seqs {
		rev[i] = seqs[len(seqs)-1-i]
	}
	c := HeldOutSplit(rev, 40)
	if !reflect.DeepEqual(a, c) {
		t.Fatalf("HeldOutSplit is not order-independent")
	}
	// adding a new distinct key must not move any existing key's side
	ext := append(append([]Sequence(nil), seqs...),
		Sequence{Key: SequenceKey{SourceFile: "z.txt", ChunkID: 99}, Tokens: []int32{1, 2}, Targets: []int32{2}})
	d := HeldOutSplit(ext, 40)
	dTrain, dHeld := splitKeys(d.Train), splitKeys(d.HeldOut)
	for k := range splitKeys(a.Train) {
		if !dTrain[k] || dHeld[k] {
			t.Fatalf("existing train key %+v moved when corpus grew", k)
		}
	}
	for k := range splitKeys(a.HeldOut) {
		if !dHeld[k] || dTrain[k] {
			t.Fatalf("existing held-out key %+v moved when corpus grew", k)
		}
	}
}
