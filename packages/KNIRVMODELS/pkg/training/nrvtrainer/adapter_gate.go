package nrvtrainer

// Per-user adapter gate (S-1/27, T-676).
//
// An adapter trained on a user's records is activated only when it beats the
// currently active adapter on a held-out split. The previous adapter stays
// registered so activation can be rolled back. Deleting a dataset removes the
// adapters trained from it.
//
// Stdlib only, so the gate is testable without the KNIRVBASE container types.

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"sync"
)

// Gate rule, owner ruling OQ-1371 (option A). A candidate adapter activates only
// if (1) its held-out score is >= MinHeldOutScore (inclusive) AND (2) it beats the
// active adapter's held-out score by more than MinBeatMargin. MinBeatMargin is
// 0.00, so the candidate must be strictly better; a tie keeps the active adapter.
// When no adapter is active, only rule (1) applies.
const (
	DefaultHeldOutFraction = 0.2
	DefaultMinHeldOut      = 5
	MinHeldOutScore        = 0.70
	MinBeatMargin          = 0.00
)

var (
	ErrNoHeldOut        = errors.New("adapter gate: held-out split is empty")
	ErrGateRejected     = errors.New("adapter gate: candidate did not beat the active adapter")
	ErrNoPreviousActive = errors.New("adapter gate: no previous adapter to roll back to")
	ErrUnknownAdapter   = errors.New("adapter gate: unknown adapter")
)

// Record is one captured interaction. ID must be stable: the split depends on it.
type Record struct {
	ID      string
	Dataset string
	Payload []byte
}

// bucket maps a record ID to a uniform 64-bit value. SHA-256 is used instead of
// FNV-1a: FNV-1a over sequential IDs (rec-000, rec-001, ...) clusters above
// 0.27 of the range, which left the 20% held-out split empty.
func bucket(id string) uint64 {
	sum := sha256.Sum256([]byte(id))
	return binary.BigEndian.Uint64(sum[:8])
}

// SplitHeldOut partitions records into train and held-out sets. The split is
// deterministic per record ID (SHA-256 bucket), so a record never changes sides
// between training runs. Output order is sorted by ID.
func SplitHeldOut(records []Record, fraction float64) (train, heldOut []Record) {
	if fraction <= 0 || fraction >= 1 {
		fraction = DefaultHeldOutFraction
	}
	threshold := uint64(fraction * float64(^uint64(0)))
	sorted := make([]Record, len(records))
	copy(sorted, records)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	for _, r := range sorted {
		if bucket(r.ID) <= threshold {
			heldOut = append(heldOut, r)
		} else {
			train = append(train, r)
		}
	}
	return train, heldOut
}

// Evaluator scores an adapter on held-out records. Higher is better.
type Evaluator func(adapterID string, heldOut []Record) (float64, error)

// Decision is the outcome of one gate check.
type Decision struct {
	Candidate      string
	Active         string
	CandidateScore float64
	ActiveScore    float64
	Accepted       bool
}

// Registry tracks adapters per dataset: which is active and which came before.
// It is in-memory here; the persistent store is a follow-up.
type Registry struct {
	mu       sync.Mutex
	active   map[string]string   // dataset -> active adapter id
	history  map[string][]string // dataset -> activation stack, oldest first
	datasets map[string]string   // adapter id -> dataset it was trained on
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{
		active:   map[string]string{},
		history:  map[string][]string{},
		datasets: map[string]string{},
	}
}

// Register records a trained adapter for a dataset. It is not active yet.
func (r *Registry) Register(dataset, adapterID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if adapterID == "" {
		return errors.New("adapter gate: empty adapter id")
	}
	r.datasets[adapterID] = dataset
	return nil
}

// Active returns the active adapter for a dataset, or "" if none.
func (r *Registry) Active(dataset string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active[dataset]
}

// Gate evaluates candidate and the active adapter on held-out records and
// activates candidate only if it scores at least MinHeldOutScore and beats the
// active adapter by more than MinBeatMargin (see the rule above). When no
// adapter is active yet, candidate must still clear MinHeldOutScore.
func (r *Registry) Gate(dataset, candidate string, heldOut []Record, eval Evaluator) (Decision, error) {
	if len(heldOut) == 0 {
		return Decision{Candidate: candidate}, ErrNoHeldOut
	}
	r.mu.Lock()
	known := r.datasets[candidate] == dataset
	active := r.active[dataset]
	r.mu.Unlock()
	if !known {
		return Decision{Candidate: candidate}, fmt.Errorf("%w: %s not registered for %s", ErrUnknownAdapter, candidate, dataset)
	}

	d := Decision{Candidate: candidate, Active: active}
	cs, err := eval(candidate, heldOut)
	if err != nil {
		return d, fmt.Errorf("adapter gate: evaluate candidate: %w", err)
	}
	d.CandidateScore = cs

	if active == "" {
		d.Accepted = cs >= MinHeldOutScore
	} else {
		as, err := eval(active, heldOut)
		if err != nil {
			return d, fmt.Errorf("adapter gate: evaluate active: %w", err)
		}
		d.ActiveScore = as
		d.Accepted = cs-as > MinBeatMargin && cs >= MinHeldOutScore
	}

	if !d.Accepted {
		return d, ErrGateRejected
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if prev := r.active[dataset]; prev != "" {
		r.history[dataset] = append(r.history[dataset], prev)
	}
	r.active[dataset] = candidate
	return d, nil
}

// Rollback reactivates the previous adapter for a dataset.
func (r *Registry) Rollback(dataset string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.history[dataset]
	if len(h) == 0 {
		return "", ErrNoPreviousActive
	}
	prev := h[len(h)-1]
	r.history[dataset] = h[:len(h)-1]
	r.active[dataset] = prev
	return prev, nil
}

// DeleteDataset removes a dataset and every adapter trained from it. It returns
// the removed adapter ids so the caller can delete the weight files.
func (r *Registry) DeleteDataset(dataset string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var removed []string
	for id, ds := range r.datasets {
		if ds == dataset {
			removed = append(removed, id)
			delete(r.datasets, id)
		}
	}
	delete(r.active, dataset)
	delete(r.history, dataset)
	sort.Strings(removed)
	return removed
}
