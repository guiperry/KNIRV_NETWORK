package nrvtrainer

// Per-user adapter gate (S-1/27, T-676; persistence T-1021 step 1).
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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// registryFileName is the single state file inside a persistent registry dir.
const registryFileName = "registry.json"

var (
	ErrNoHeldOut        = errors.New("adapter gate: held-out split is empty")
	ErrGateRejected     = errors.New("adapter gate: candidate did not beat the active adapter")
	ErrNoPreviousActive = errors.New("adapter gate: no previous adapter to roll back to")
	ErrUnknownAdapter   = errors.New("adapter gate: unknown adapter")
	ErrActiveChanged    = errors.New("adapter gate: active adapter changed during evaluation; retry")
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

// registryState is the full persisted state of a Registry.
type registryState struct {
	Active   map[string]string   `json:"active"`             // dataset -> active adapter id
	History  map[string][]string `json:"history"`            // dataset -> activation stack, oldest first
	Datasets map[string]string   `json:"datasets"`           // adapter id -> dataset it was trained on
	Versions map[string]string   `json:"versions,omitempty"` // adapter id -> DatasetVersion of its training records
}

func newRegistryState() registryState {
	return registryState{
		Active:   map[string]string{},
		History:  map[string][]string{},
		Datasets: map[string]string{},
		Versions: map[string]string{},
	}
}

// clone returns a deep copy, used to roll back in-memory state when a persist fails.
func (s registryState) clone() registryState {
	out := newRegistryState()
	for k, v := range s.Active {
		out.Active[k] = v
	}
	for k, v := range s.History {
		out.History[k] = append([]string(nil), v...)
	}
	for k, v := range s.Datasets {
		out.Datasets[k] = v
	}
	for k, v := range s.Versions {
		out.Versions[k] = v
	}
	return out
}

// Registry tracks adapters per dataset: which is active and which came before.
// A Registry from NewRegistry is in-memory only. A Registry from
// NewPersistentRegistry writes its full state to <dir>/registry.json after
// every mutation (temp file + fsync + rename, mode 0600), so the active pointer
// and rollback history survive restarts.
type Registry struct {
	mu    sync.Mutex
	dir   string // "" = in-memory only
	state registryState
}

// NewRegistry returns an empty in-memory registry.
func NewRegistry() *Registry {
	return &Registry{state: newRegistryState()}
}

// NewPersistentRegistry opens (or creates) a registry persisted under dir. The
// directory is created with mode 0700 if missing. A missing state file means an
// empty registry; an unreadable or corrupt state file is an error, never silently
// reset, because that would lose the rollback history.
func NewPersistentRegistry(dir string) (*Registry, error) {
	if dir == "" {
		return nil, errors.New("adapter gate: persistent registry needs a directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("adapter gate: create registry dir: %w", err)
	}
	r := &Registry{dir: dir, state: newRegistryState()}
	data, err := os.ReadFile(filepath.Join(dir, registryFileName))
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, fmt.Errorf("adapter gate: read registry: %w", err)
	}
	var loaded registryState
	if err := json.Unmarshal(data, &loaded); err != nil {
		return nil, fmt.Errorf("adapter gate: corrupt registry %s: %w", registryFileName, err)
	}
	if loaded.Active == nil {
		loaded.Active = map[string]string{}
	}
	if loaded.History == nil {
		loaded.History = map[string][]string{}
	}
	if loaded.Datasets == nil {
		loaded.Datasets = map[string]string{}
	}
	if loaded.Versions == nil {
		loaded.Versions = map[string]string{}
	}
	r.state = loaded
	return r, nil
}

// persistLocked writes the state atomically. Caller holds r.mu. In-memory
// registries are a no-op.
func (r *Registry) persistLocked() error {
	if r.dir == "" {
		return nil
	}
	data, err := json.MarshalIndent(r.state, "", "  ")
	if err != nil {
		return fmt.Errorf("adapter gate: encode registry: %w", err)
	}
	tmp, err := os.CreateTemp(r.dir, "registry-*.tmp")
	if err != nil {
		return fmt.Errorf("adapter gate: temp registry: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("adapter gate: chmod registry: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("adapter gate: write registry: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("adapter gate: sync registry: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("adapter gate: close registry: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(r.dir, registryFileName)); err != nil {
		cleanup()
		return fmt.Errorf("adapter gate: activate registry file: %w", err)
	}
	return nil
}

// commitLocked applies mutate, persists, and restores the previous state if the
// persist fails, so memory never runs ahead of disk. Caller holds r.mu.
func (r *Registry) commitLocked(mutate func(*registryState)) error {
	prev := r.state.clone()
	mutate(&r.state)
	if err := r.persistLocked(); err != nil {
		r.state = prev
		return err
	}
	return nil
}

// Register records a trained adapter for a dataset. It is not active yet.
func (r *Registry) Register(dataset, adapterID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if adapterID == "" {
		return errors.New("adapter gate: empty adapter id")
	}
	return r.commitLocked(func(s *registryState) {
		s.Datasets[adapterID] = dataset
	})
}

// Active returns the active adapter for a dataset, or "" if none.
func (r *Registry) Active(dataset string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.Active[dataset]
}

// Gate evaluates candidate and the active adapter on held-out records and
// activates candidate only if it scores at least MinHeldOutScore and beats the
// active adapter by more than MinBeatMargin (see the rule above). When no
// adapter is active yet, candidate must still clear MinHeldOutScore.
//
// The switch is atomic: if the active pointer moved while the evaluators ran,
// Gate returns ErrActiveChanged and changes nothing.
func (r *Registry) Gate(dataset, candidate string, heldOut []Record, eval Evaluator) (Decision, error) {
	if len(heldOut) == 0 {
		return Decision{Candidate: candidate}, ErrNoHeldOut
	}
	r.mu.Lock()
	known := r.state.Datasets[candidate] == dataset
	active := r.state.Active[dataset]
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
	if cur := r.state.Active[dataset]; cur != active {
		return d, ErrActiveChanged
	}
	if err := r.commitLocked(func(s *registryState) {
		if prev := s.Active[dataset]; prev != "" {
			s.History[dataset] = append(s.History[dataset], prev)
		}
		s.Active[dataset] = candidate
	}); err != nil {
		return d, fmt.Errorf("adapter gate: persist activation: %w", err)
	}
	return d, nil
}

// Rollback reactivates the previous adapter for a dataset.
func (r *Registry) Rollback(dataset string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.state.History[dataset]
	if len(h) == 0 {
		return "", ErrNoPreviousActive
	}
	prev := h[len(h)-1]
	if err := r.commitLocked(func(s *registryState) {
		s.History[dataset] = s.History[dataset][:len(h)-1]
		s.Active[dataset] = prev
	}); err != nil {
		return "", fmt.Errorf("adapter gate: persist rollback: %w", err)
	}
	return prev, nil
}

// DeleteDataset removes a dataset and every adapter trained from it. It returns
// the removed adapter ids so the caller can delete the weight files. The error
// is non-nil only when the persistent state could not be written; in that case
// nothing was removed.
func (r *Registry) DeleteDataset(dataset string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var removed []string
	err := r.commitLocked(func(s *registryState) {
		removed = nil
		for id, ds := range s.Datasets {
			if ds == dataset {
				removed = append(removed, id)
				delete(s.Datasets, id)
				delete(s.Versions, id)
			}
		}
		delete(s.Active, dataset)
		delete(s.History, dataset)
	})
	if err != nil {
		return nil, fmt.Errorf("adapter gate: persist delete: %w", err)
	}
	sort.Strings(removed)
	return removed, nil
}
