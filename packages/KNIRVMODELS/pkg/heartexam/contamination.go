package heartexam

import (
	"sort"
	"strings"
)

// ContaminationChecker implements R-5 (§3.6.4): zero exam items with >= 0.8
// n-gram overlap with any training record, checked at exam authoring time.
// Overlap(item, record) = |ngrams(item) ∩ ngrams(record)| / |ngrams(item)|,
// i.e. the fraction of the item's n-grams already seen in a training record.
type ContaminationChecker struct {
	N         int
	Threshold float64
	records   map[string]map[string]struct{}
}

// NewContaminationChecker builds a checker. Non-positive n/threshold get the
// spec defaults (n=5, threshold=0.8).
func NewContaminationChecker(n int, threshold float64) *ContaminationChecker {
	if n <= 0 {
		n = 5
	}
	if threshold <= 0 || threshold > 1 {
		threshold = 0.8
	}
	return &ContaminationChecker{
		N:         n,
		Threshold: threshold,
		records:   make(map[string]map[string]struct{}),
	}
}

// AddTrainingRecord registers one training record by id.
func (c *ContaminationChecker) AddTrainingRecord(id, text string) {
	c.records[id] = ngrams(text, c.N)
}

// ContaminationResult is the deterministic verdict for one item.
type ContaminationResult struct {
	Contaminated bool
	RecordID     string
	MaxOverlap   float64
}

// Check returns the worst (maximum) overlap between text and any training
// record; the item is contaminated when that maximum is >= Threshold. Record
// ids are visited in sorted order so the verdict is deterministic.
func (c *ContaminationChecker) Check(text string) ContaminationResult {
	item := ngrams(text, c.N)
	worst := ContaminationResult{}
	if len(item) == 0 {
		return worst
	}
	ids := make([]string, 0, len(c.records))
	for id := range c.records {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		rec := c.records[id]
		if len(rec) == 0 {
			continue
		}
		common := 0
		for g := range item {
			if _, ok := rec[g]; ok {
				common++
			}
		}
		overlap := float64(common) / float64(len(item))
		if overlap > worst.MaxOverlap {
			worst.MaxOverlap = overlap
			worst.RecordID = id
		}
	}
	worst.Contaminated = worst.MaxOverlap >= c.Threshold
	return worst
}

// ngrams builds the set of n-grams (joined token strings) for text.
func ngrams(text string, n int) map[string]struct{} {
	set := make(map[string]struct{})
	tokens := cleanTokens(text)
	if len(tokens) == 0 {
		return set
	}
	if len(tokens) < n {
		set[strings.Join(tokens, " ")] = struct{}{}
		return set
	}
	for i := 0; i+n <= len(tokens); i++ {
		set[strings.Join(tokens[i:i+n], " ")] = struct{}{}
	}
	return set
}

func cleanTokens(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
}
