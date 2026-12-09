package heartexam

import (
	"fmt"
	"math"
	"sort"
)

// DefaultSpotCheckFraction is the §3.6.5 "~10% human spot-check" sample rate.
// The SELECTION is deterministic and GPU-free; the human review itself is
// owner-gated (see gates.go) and is intentionally not performed here.
const DefaultSpotCheckFraction = 0.10

// SpotCheckStatus is the owner's verdict on one sampled item.
type SpotCheckStatus string

const (
	SpotCheckPending  SpotCheckStatus = "pending"
	SpotCheckApproved SpotCheckStatus = "approved"
	SpotCheckRejected SpotCheckStatus = "rejected"
)

// SpotCheckRecord is one item selected for the ~10% human spot-check. It is a
// plain, JSON-serialisable record type (no UI). Ordinal is the rank in the
// deterministic selection; SelectionKey is the hash that decided the rank.
// The human verdict fields stay at their zero values until the owner-gated
// reviewer fills them through the CLI.
type SpotCheckRecord struct {
	ExamVersion  string          `json:"exam_version"`
	ItemID       ItemID          `json:"item_id"`
	Ordinal      int             `json:"ordinal"`
	SelectionKey string          `json:"selection_key"`
	Status       SpotCheckStatus `json:"status"`
	Reviewer     string          `json:"reviewer,omitempty"`
	Verdict      string          `json:"verdict,omitempty"`
	ReviewedAt   string          `json:"reviewed_at,omitempty"`
}

// SelectSpotCheck deterministically picks ~fraction of a sealed exam's items
// for the human spot-check (§3.6.5). Selection is hash-ordered by
// (exam version, item id) so it is independent of slice order, uses no
// randomness, and always yields the same queue for the same sealed exam. The
// number selected is ceil(fraction * total), clamped to [1, total] for a
// non-empty exam and to 0 for an empty one. fraction <= 0 or > 1 uses the
// default. The exam must be sealed or the call fails closed.
func SelectSpotCheck(exam *Exam, fraction float64) ([]SpotCheckRecord, error) {
	if exam == nil || !exam.Sealed {
		return nil, ErrNotSealed
	}
	if fraction <= 0 || fraction > 1 {
		fraction = DefaultSpotCheckFraction
	}
	type keyed struct {
		id  ItemID
		key string
	}
	ks := make([]keyed, 0, len(exam.Items))
	seen := make(map[ItemID]bool, len(exam.Items))
	for _, it := range exam.Items {
		if seen[it.ID] {
			continue
		}
		seen[it.ID] = true
		ks = append(ks, keyed{
			id:  it.ID,
			key: hashString(fmt.Sprintf("%s|%s", exam.Version, it.ID)),
		})
	}
	sort.Slice(ks, func(i, j int) bool {
		if ks[i].key != ks[j].key {
			return ks[i].key < ks[j].key
		}
		return ks[i].id < ks[j].id
	})
	total := len(ks)
	if total == 0 {
		return []SpotCheckRecord{}, nil
	}
	// Exact integer ceiling of fraction*total (avoids float rounding that
	// would turn e.g. 0.1*30 = 3.0000000000000004 into 4). Deterministic.
	const scale = 1_000_000
	num := int64(math.Round(fraction * scale))
	if num < 1 {
		num = 1
	}
	n := int((int64(total)*num + scale - 1) / scale)
	if n < 1 {
		n = 1
	}
	if n > total {
		n = total
	}
	out := make([]SpotCheckRecord, n)
	for i := 0; i < n; i++ {
		out[i] = SpotCheckRecord{
			ExamVersion:  exam.Version,
			ItemID:       ks[i].id,
			Ordinal:      i + 1,
			SelectionKey: ks[i].key,
			Status:       SpotCheckPending,
		}
	}
	return out, nil
}
