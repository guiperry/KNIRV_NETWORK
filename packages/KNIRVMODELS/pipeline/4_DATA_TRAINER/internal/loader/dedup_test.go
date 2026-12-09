package loader

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"knirvmodels/pkg/hashing/schema"
)

func tokenMultiset(tokens []int32) map[int32]int {
	m := make(map[int32]int)
	for _, t := range tokens {
		m[t]++
	}
	return m
}

// prefixFrames expands a source token slice into the growing prefix frames the
// encoder emits for one (source_file, chunk_id) sequence: frame k carries the
// first k tokens and predicts token k+1.
func prefixFrames(source []int32, file string, chunk int32) []schema.TrainingFrame {
	frames := make([]schema.TrainingFrame, 0, len(source)-1)
	for k := 1; k < len(source); k++ {
		frames = append(frames, schema.TrainingFrame{
			SourceFile:    file,
			ChunkID:       chunk,
			WindowStart:   0,
			WindowEnd:     int32(k),
			TokenSequence: append([]int32(nil), source[:k]...),
			TargetTokenID: source[k],
		})
	}
	return frames
}

func writeDedupFrames(t *testing.T, dir string, frames []schema.TrainingFrame) string {
	t.Helper()
	path := filepath.Join(dir, "training_frames.json")
	data, err := json.Marshal(frames)
	if err != nil {
		t.Fatalf("marshal frames: %v", err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatalf("write frames: %v", err)
	}
	return path
}

func TestDedupSequences_RebuildsPrefixFramesOnce(t *testing.T) {
	source := []int32{10, 20, 30, 40, 50}
	frames := prefixFrames(source, "a.txt", 7)
	frames = append(frames, frames[len(frames)-1])
	frames = append(frames, schema.TrainingFrame{SourceFile: "a.txt", ChunkID: 7})

	seqs, stats := DedupSequences(frames)
	if len(seqs) != 1 {
		t.Fatalf("want 1 sequence, got %d", len(seqs))
	}
	seq := seqs[0]
	if seq.Key != (SequenceKey{SourceFile: "a.txt", ChunkID: 7}) {
		t.Fatalf("unexpected key: %+v", seq.Key)
	}
	if !reflect.DeepEqual(seq.Tokens, source) {
		t.Fatalf("tokens = %v, want %v", seq.Tokens, source)
	}
	if !reflect.DeepEqual(tokenMultiset(seq.Tokens), tokenMultiset(source)) {
		t.Fatalf("token multiset differs from the source text")
	}
	if !reflect.DeepEqual(seq.Targets, source[1:]) {
		t.Fatalf("targets = %v, want %v", seq.Targets, source[1:])
	}
	if !reflect.DeepEqual(seq.Input(), source[:len(source)-1]) {
		t.Fatalf("input = %v, want %v", seq.Input(), source[:len(source)-1])
	}
	if stats.Sequences != 1 || stats.Frames != 6 || stats.SkippedEmpty != 1 || stats.DuplicatePrefixes != 4 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestDedupSequences_DistinctKeysStaySeparate(t *testing.T) {
	frames := []schema.TrainingFrame{
		{SourceFile: "a.txt", ChunkID: 1, TokenSequence: []int32{1, 2}, TargetTokenID: 3},
		{SourceFile: "a.txt", ChunkID: 1, TokenSequence: []int32{1}, TargetTokenID: 2},
		{SourceFile: "a.txt", ChunkID: 2, TokenSequence: []int32{4, 5}, TargetTokenID: 6},
		{SourceFile: "b.txt", ChunkID: 1, TokenSequence: []int32{7, 8}, TargetTokenID: 9},
	}
	seqs, stats := DedupSequences(frames)
	if len(seqs) != 3 {
		t.Fatalf("want 3 sequences, got %d", len(seqs))
	}
	if stats.Sequences != 3 || stats.DuplicatePrefixes != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	got := map[SequenceKey][]int32{}
	for _, s := range seqs {
		got[s.Key] = s.Tokens
	}
	if !reflect.DeepEqual(got[SequenceKey{SourceFile: "a.txt", ChunkID: 1}], []int32{1, 2, 3}) {
		t.Fatalf("key {a,1} tokens = %v", got[SequenceKey{SourceFile: "a.txt", ChunkID: 1}])
	}
	if !reflect.DeepEqual(got[SequenceKey{SourceFile: "a.txt", ChunkID: 2}], []int32{4, 5, 6}) {
		t.Fatalf("key {a,2} tokens = %v", got[SequenceKey{SourceFile: "a.txt", ChunkID: 2}])
	}
	if !reflect.DeepEqual(got[SequenceKey{SourceFile: "b.txt", ChunkID: 1}], []int32{7, 8, 9}) {
		t.Fatalf("key {b,1} tokens = %v", got[SequenceKey{SourceFile: "b.txt", ChunkID: 1}])
	}
}

func TestDedupSequences_EmptyInput(t *testing.T) {
	seqs, stats := DedupSequences(nil)
	if len(seqs) != 0 {
		t.Fatalf("want 0 sequences, got %d", len(seqs))
	}
	if stats != (DedupStats{}) {
		t.Fatalf("want zero stats, got %+v", stats)
	}
}

func TestLoadDedupedSequences_Standalone(t *testing.T) {
	dir := t.TempDir()
	source := []int32{11, 22, 33, 44}
	path := writeDedupFrames(t, dir, prefixFrames(source, "s.txt", 3))
	seqs, _, err := LoadDedupedSequences(path)
	if err != nil {
		t.Fatalf("load deduped: %v", err)
	}
	if len(seqs) != 1 || !reflect.DeepEqual(seqs[0].Tokens, source) {
		t.Fatalf("sequences = %+v", seqs)
	}
}

func TestLoadDedupedSequences_VerifiedBatch(t *testing.T) {
	dir := t.TempDir()
	batchID := "batch-dedup"
	batchDir := filepath.Join(dir, "batches", batchID)
	if err := os.MkdirAll(batchDir, 0755); err != nil {
		t.Fatal(err)
	}
	source := []int32{5, 6, 7, 8, 9}
	data, err := json.Marshal(prefixFrames(source, "v.txt", 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(batchDir, "training_frames.json"), data, 0644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	manifest := fmt.Sprintf(`{"version":1,"batch_id":%q,"artifacts":{"json":"training_frames.json"},"sha256":{"json":"%x"},"sequence_dedup":true}`, batchID, sum)
	if err := os.WriteFile(filepath.Join(dir, "latest.json"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}

	seqs, _, err := LoadDedupedSequences(filepath.Join(dir, "training_frames.json"))
	if err != nil {
		t.Fatalf("load deduped batch: %v", err)
	}
	if len(seqs) != 1 || !reflect.DeepEqual(seqs[0].Tokens, source) {
		t.Fatalf("sequences = %+v", seqs)
	}
	resolved, err := ResolveFramesInput(filepath.Join(dir, "training_frames.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.Deduped || resolved.BatchID != batchID {
		t.Fatalf("unexpected resolution: %+v", resolved)
	}
}
