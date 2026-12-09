package loader

import (
	"encoding/json"
	"fmt"
	"os"

	"knirvmodels/pkg/hashing/schema"
)

// SequenceKey identifies one whole source sequence. The encoder emits a family
// of growing prefix frames per (source_file, chunk_id); training every prefix
// separately counts the early tokens many times over. Grouping by this key and
// rebuilding a single whole sequence is the TG0-G3 fix.
type SequenceKey struct {
	SourceFile string
	ChunkID    int32
}

// Sequence is a de-duplicated whole sequence rebuilt from its prefix frames.
// Tokens is the reconstructed source token sequence (each source token appears
// once). Targets holds the all-position next-token targets: Targets[i] is the
// token following Tokens[i]. Input() and Targets have equal length and reproduce
// buildTargetIDs over the maximal prefix frame, so a single TrainStep trains the
// whole sequence exactly once instead of once per prefix.
type Sequence struct {
	Key     SequenceKey
	Tokens  []int32
	Targets []int32
}

// Input returns the token sequence to feed to a single TrainStep. It is the
// whole sequence minus its final token; Targets supplies the matching labels.
func (s Sequence) Input() []int32 {
	if len(s.Tokens) == 0 {
		return nil
	}
	return s.Tokens[:len(s.Tokens)-1]
}

// DedupStats reports what the de-duplication pass did.
type DedupStats struct {
	Frames            int // total frames examined
	SkippedEmpty      int // frames with no TokenSequence (defensive)
	DuplicatePrefixes int // prefix frames collapsed into an existing sequence
	Sequences         int // resulting whole sequences
}

// DedupSequences rebuilds one whole sequence per (source_file, chunk_id) from
// the encoder's prefix frames. Within a key the longest prefix frame is the
// whole source sequence up to its final token; appending that frame's
// TargetTokenID recovers the full source text, whose token multiset therefore
// matches the source text (three_layer_inference.md:671). Every shorter prefix
// frame, and any exact duplicate, is collapsed so the sequence trains once.
//
// Output order is the first-appearance order of each key, which keeps the
// result deterministic for a given input archive.
func DedupSequences(frames []schema.TrainingFrame) ([]Sequence, DedupStats) {
	best := make(map[SequenceKey]schema.TrainingFrame)
	keys := make([]SequenceKey, 0, len(frames))
	stats := DedupStats{Frames: len(frames)}

	for _, f := range frames {
		if len(f.TokenSequence) == 0 {
			stats.SkippedEmpty++
			continue
		}
		key := SequenceKey{SourceFile: f.SourceFile, ChunkID: f.ChunkID}
		cur, ok := best[key]
		if !ok {
			best[key] = f
			keys = append(keys, key)
			continue
		}
		stats.DuplicatePrefixes++
		if longerPrefix(f, cur) {
			best[key] = f
		}
	}

	seqs := make([]Sequence, 0, len(keys))
	for _, key := range keys {
		f := best[key]
		tokens := make([]int32, len(f.TokenSequence)+1)
		copy(tokens, f.TokenSequence)
		tokens[len(tokens)-1] = f.TargetTokenID
		targets := append([]int32(nil), tokens[1:]...)
		seqs = append(seqs, Sequence{Key: key, Tokens: tokens, Targets: targets})
	}
	stats.Sequences = len(seqs)
	return seqs, stats
}

// longerPrefix reports whether a is a longer prefix of the sequence than b.
// Ties (equal length) break on WindowEnd, then keep the first-seen frame.
func longerPrefix(a, b schema.TrainingFrame) bool {
	if len(a.TokenSequence) != len(b.TokenSequence) {
		return len(a.TokenSequence) > len(b.TokenSequence)
	}
	return a.WindowEnd > b.WindowEnd
}

// loadDedupedAt reads an already-resolved frames artifact and returns its
// sequence-level de-duplicated view. It does not re-resolve the path, so it is
// safe to call with ResolvedInput.Path (which may already point inside a batch).
func loadDedupedAt(path string) ([]Sequence, DedupStats, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, DedupStats{}, fmt.Errorf("read frames file: %w", err)
	}
	var raw []schema.TrainingFrame
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, DedupStats{}, fmt.Errorf("decode frames JSON: %w", err)
	}
	seqs, stats := DedupSequences(raw)
	return seqs, stats, nil
}

// LoadDedupedSequences resolves the frames artifact through ResolveFramesInput
// and returns its de-duplicated whole sequences. It is the pretrain-phase entry
// point for the background GPT trainer (three_layer_inference.md:284).
func LoadDedupedSequences(path string) ([]Sequence, DedupStats, error) {
	resolved, err := ResolveFramesInput(path)
	if err != nil {
		return nil, DedupStats{}, err
	}
	return resolved.LoadSequences()
}
