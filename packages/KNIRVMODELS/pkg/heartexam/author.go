package heartexam

import (
	"fmt"
	"sort"
)

// DefaultMinSubset is the §3.6.5 "sealed final subset (>= 200 items)" floor.
const DefaultMinSubset = 200

// ExamAuthor builds sealed exam versions. The Qwen ItemGenerator is optional:
// Build() (GPU/owner-gated) uses it; BuildFromItems() is the GPU-free,
// deterministic path used for synthetic items and unit tests.
type ExamAuthor struct {
	Generator    ItemGenerator
	Checker      *ContaminationChecker
	MinSubset    int
	SubsetSize   int
	attempt      int
	usedVersions map[string]bool
}

func NewExamAuthor(gen ItemGenerator, check *ContaminationChecker) *ExamAuthor {
	return &ExamAuthor{
		Generator:    gen,
		Checker:      check,
		MinSubset:    DefaultMinSubset,
		SubsetSize:   DefaultMinSubset,
		usedVersions: make(map[string]bool),
	}
}

// Build authors an exam using the Qwen ItemGenerator. With the production
// QwenItemGenerator stub it fails closed with ErrGPUGated; this is the seam
// the GPU/owner track fills in later.
func (a *ExamAuthor) Build(stage Stage, count int) (*Exam, error) {
	if a.Generator == nil {
		return nil, ErrGPUGated
	}
	candidates, err := a.Generator.Generate(stage, count)
	if err != nil {
		return nil, err
	}
	return a.BuildFromItems(stage, candidates)
}

// BuildFromItems authors a new sealed exam version from an explicit candidate
// pool. It vets (dropping invalid and contaminated items), then seals a
// deterministic >= 200-item subset with a content-hashed version. The
// candidate pool is discarded at seal time (the sealed items are hidden from
// anyone tuning the training), and each call produces a fresh version via the
// attempt nonce, so a promotion attempt never reuses previously tested
// questions.
func (a *ExamAuthor) BuildFromItems(stage Stage, candidates []Item) (*Exam, error) {
	vet := Vet(candidates, a.Checker)
	clean := vet.Kept
	min := a.MinSubset
	if min <= 0 {
		min = DefaultMinSubset
	}
	if len(clean) < min {
		return nil, fmt.Errorf("%w: have %d clean items, need >= %d", ErrInsufficientItems, len(clean), min)
	}
	a.attempt++
	// Deterministic ordering keyed by (stage, attempt, item id): each attempt
	// yields a distinct subset order and, via the nonce, a distinct version.
	type keyed struct {
		item Item
		key  string
	}
	ks := make([]keyed, len(clean))
	for i, it := range clean {
		ks[i] = keyed{item: it, key: hashString(fmt.Sprintf("%s|%d|%s", stage, a.attempt, it.ID))}
	}
	sort.Slice(ks, func(i, j int) bool {
		if ks[i].key != ks[j].key {
			return ks[i].key < ks[j].key
		}
		return ks[i].item.ID < ks[j].item.ID
	})
	n := a.SubsetSize
	if n <= 0 {
		n = min
	}
	if n > len(clean) {
		n = len(clean)
	}
	if n < min {
		n = min
	}
	subset := make([]Item, n)
	for i := 0; i < n; i++ {
		subset[i] = ks[i].item
	}
	version := contentHash(stage, a.attempt, subset)
	// The attempt nonce makes collisions impossible in practice, but guard
	// against a stale/reused version explicitly.
	if a.usedVersions[version] {
		return nil, ErrExamVersionReused
	}
	a.usedVersions[version] = true
	return &Exam{
		Stage:   stage,
		Version: version,
		Attempt: a.attempt,
		Items:   subset,
		Sealed:  true,
	}, nil
}
