package loader

import (
	"fmt"
	"hash/fnv"
	"sort"
)

// ---- TG0-G5: deterministic held-out split over TG0-G3's deduped sequences ----

// Split is the deterministic partition of a deduped sequence stream into a
// training set and a held-out (validation) set. The two slices are disjoint
// (each Sequence appears in exactly one) and together cover the input.
type Split struct {
	Train   []Sequence
	HeldOut []Sequence
}

// splitBucket returns a stable bucket in [0,mod) for a SequenceKey using
// FNV-1a 64-bit over the string form "<SourceFile>\x00<ChunkID>". The hash is
// over the KEY (the sequence identity), not the slice index, so a sequence's
// train/held-out assignment is stable regardless of slice order and regardless
// of which other sequences are present in the corpus.
func splitBucket(k SequenceKey, mod uint64) uint64 {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%s\x00%d", k.SourceFile, k.ChunkID)
	return h.Sum64() % mod
}

// HeldOutSplit deterministically partitions deduped sequences (TG0-G3's
// []Sequence) into train and held-out sets. A sequence is held out iff
// splitBucket(key,100) < heldOutPct. Consequences:
//   - disjoint: every sequence is in exactly one of Train / HeldOut;
//   - stable: no RNG, order-independent, reproducible across runs/processes,
//     and identity-based (adding other sequences cannot move a sequence).
//
// Output is key-sorted so the split is byte-for-byte identical for any input
// ordering. heldOutPct is the integer percentage [0,100]; out-of-range values
// are clamped. G3 dedup guarantees one Sequence per key, so keys are unique.
func HeldOutSplit(seqs []Sequence, heldOutPct int) Split {
	if heldOutPct < 0 {
		heldOutPct = 0
	}
	if heldOutPct > 100 {
		heldOutPct = 100
	}
	idx := make([]int, len(seqs))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool {
		ka, kb := seqs[idx[a]].Key, seqs[idx[b]].Key
		if ka.SourceFile != kb.SourceFile {
			return ka.SourceFile < kb.SourceFile
		}
		return ka.ChunkID < kb.ChunkID
	})
	split := Split{}
	for _, i := range idx {
		if int(splitBucket(seqs[i].Key, 100)) < heldOutPct {
			split.HeldOut = append(split.HeldOut, seqs[i])
		} else {
			split.Train = append(split.Train, seqs[i])
		}
	}
	return split
}
