package adapters

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Errors a caller maps to HTTP statuses.
var (
	ErrInvalid        = errors.New("invalid adapter")
	ErrBaseMismatch   = errors.New("adapter was bound to a different base model")
	ErrNotFound       = errors.New("adapter not found")
	ErrCortexMismatch = errors.New("adapter belongs to a different Cortex")
	ErrUnmanaged      = errors.New("llama-server is not managed by this process, so its adapter set cannot be changed")
)

// Base describes the model llama-server runs.
type Base struct {
	Model string
	Path  string
	// SHA256 is computed on first use (a 4 GB model takes seconds) and must equal
	// the base_sha256 ULoRA recorded in an adapter.
	SHA256 func() (string, error)
}

// Restarter restarts llama-server with exactly this adapter set, in order (index =
// llama adapter id), and returns once it is healthy with every adapter at scale 0.
type Restarter func(ctx context.Context, set []Entry) error

// Manager owns the adapter set and its relation to the running llama-server.
type Manager struct {
	store   *Store
	base    Base
	restart Restarter
	gate    *Gate

	// DrainTimeout bounds how long a change waits for in-flight requests.
	DrainTimeout time.Duration

	// ExpectedCortexID, when set, is the Cortex this registry serves. Register
	// refuses any adapter whose knirv.cortex_id differs, including one that has no
	// knirv.cortex_id at all. Empty means no owner check (ULoRA does not write the
	// key yet, so enforcement is opt-in).
	ExpectedCortexID string

	// RequireCortex makes the owner check mandatory at Restore (fail closed): with
	// it set, an empty ExpectedCortexID refuses every stored adapter. Without it
	// Restore enforces the check exactly when ExpectedCortexID is set, as Register
	// does, so callers that set neither behave as before.
	RequireCortex bool

	mu     sync.RWMutex
	loaded []Entry // what llama-server actually has; index = adapter id
	reload sync.Mutex
}

// NewManager returns a manager over the stored set. Call Restore once to start
// llama-server with it. A nil restart means llama-server is not ours to restart:
// reads work, changes are refused with ErrUnmanaged.
func NewManager(store *Store, base Base, restart Restarter, gate *Gate) *Manager {
	return &Manager{store: store, base: base, restart: restart, gate: gate, DrainTimeout: 60 * time.Second}
}

// Gate is what request handlers pass through.
func (m *Manager) Gate() *Gate { return m.gate }

// Base reports the base model.
func (m *Manager) Base() Base { return m.base }

// Loaded is the adapter set llama-server is running, with ids.
func (m *Manager) Loaded() []Entry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]Entry(nil), m.loaded...)
}

// SetLoaded records the set llama-server was started with (used at startup).
func (m *Manager) SetLoaded(set []Entry) {
	m.mu.Lock()
	m.loaded = append([]Entry(nil), set...)
	m.mu.Unlock()
}

// Resolve maps an adapter name to its llama id.
func (m *Manager) Resolve(name string) (int, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for i, e := range m.loaded {
		if e.Name == name {
			return i, true
		}
	}
	return 0, false
}

// Registered returns the stored set (what will be loaded after the next reload).
func (m *Manager) Registered() []Entry { return m.store.List() }

// Register validates an adapter file against the base model and adds it.
//
// Refusals: not a LoRA adapter, wrong architecture, or bound to a different base
// model (sha256). An adapter with no recorded base hash is refused too: it may be
// shape-compatible with this model and still meaningless on it.
func (m *Manager) Register(ctx context.Context, name, path string) (Entry, error) {
	if !ValidName(name) {
		return Entry{}, fmt.Errorf("%w: name must match [a-z0-9][a-z0-9._-]{0,63}", ErrInvalid)
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return Entry{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return Entry{}, fmt.Errorf("%w: %s is not a readable file", ErrInvalid, path)
	}
	info, err := ReadInfo(path)
	if err != nil {
		return Entry{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if info.Type != "adapter" || info.AdapterType != "lora" {
		return Entry{}, fmt.Errorf("%w: %s is not a LoRA adapter (general.type=%q adapter.type=%q)", ErrInvalid, path, info.Type, info.AdapterType)
	}
	if info.BaseSHA256 == "" {
		return Entry{}, fmt.Errorf("%w: %s records no base model hash (knirv.base_sha256); write it with ULoRA so it can be matched to its base", ErrInvalid, path)
	}
	want, err := m.base.SHA256()
	if err != nil {
		return Entry{}, fmt.Errorf("hash base model: %w", err)
	}
	if !strings.EqualFold(info.BaseSHA256, want) {
		return Entry{}, fmt.Errorf("%w: adapter %s was bound to base %s…, but llama-server runs %s…", ErrBaseMismatch, name, short(info.BaseSHA256), short(want))
	}
	if m.ExpectedCortexID != "" && info.CortexID != m.ExpectedCortexID {
		if info.CortexID == "" {
			return Entry{}, fmt.Errorf("%w: adapter %s records no knirv.cortex_id; this registry serves Cortex %s", ErrCortexMismatch, name, m.ExpectedCortexID)
		}
		return Entry{}, fmt.Errorf("%w: adapter %s is bound to Cortex %s, not %s", ErrCortexMismatch, name, info.CortexID, m.ExpectedCortexID)
	}
	e := Entry{Name: name, Path: path, BaseSHA256: info.BaseSHA256, BundleHash: info.BundleHash, Skill: info.Skill, Alpha: info.Alpha, CortexID: info.CortexID}

	next := m.store.List()
	replaced := false
	for i := range next {
		if next[i].Name == name {
			next[i], replaced = e, true
		}
	}
	if !replaced {
		next = append(next, e)
	}
	if err := m.apply(ctx, next); err != nil {
		return Entry{}, err
	}
	return e, nil
}

// Remove drops an adapter and restarts llama-server without it.
func (m *Manager) Remove(ctx context.Context, name string) error {
	var next []Entry
	found := false
	for _, e := range m.store.List() {
		if e.Name == name {
			found = true
			continue
		}
		next = append(next, e)
	}
	if !found {
		return fmt.Errorf("%w: %q", ErrNotFound, name)
	}
	return m.apply(ctx, next)
}

// checkCortex enforces the Cortex binding on the load path. Both the stored
// entry and the Cortex recorded in the adapter file itself (knirv.cortex_id) must
// equal ExpectedCortexID exactly; an empty id on either side is a refusal.
func (m *Manager) checkCortex(e Entry) error {
	if m.ExpectedCortexID == "" {
		if m.RequireCortex {
			return fmt.Errorf("%w: no expected Cortex is configured", ErrCortexMismatch)
		}
		return nil
	}
	if e.CortexID == "" {
		return fmt.Errorf("%w: stored entry records no cortex id; this registry serves Cortex %s", ErrCortexMismatch, m.ExpectedCortexID)
	}
	if e.CortexID != m.ExpectedCortexID {
		return fmt.Errorf("%w: stored entry is bound to Cortex %s, not %s", ErrCortexMismatch, e.CortexID, m.ExpectedCortexID)
	}
	info, err := ReadInfo(e.Path)
	if err != nil {
		return fmt.Errorf("%w: cannot read adapter metadata: %v", ErrCortexMismatch, err)
	}
	if info.CortexID != m.ExpectedCortexID {
		return fmt.Errorf("%w: adapter file records Cortex %q, not %s", ErrCortexMismatch, info.CortexID, m.ExpectedCortexID)
	}
	return nil
}

// Restore starts llama-server with the stored set; call once at startup. An
// adapter that fails the Cortex check is skipped (never loaded), like a missing
// file, so the base model still serves.
func (m *Manager) Restore(ctx context.Context) error {
	if m.restart == nil {
		return nil
	}
	var set []Entry
	for _, e := range m.store.List() {
		if _, err := os.Stat(e.Path); err != nil {
			log.Printf("[KNIRVLLAMA] adapter %q is registered but %s is gone; not loading it", e.Name, e.Path)
			continue
		}
		if err := m.checkCortex(e); err != nil {
			log.Printf("[KNIRVLLAMA] adapter %q refused at restore: %v", e.Name, err)
			continue
		}
		set = append(set, e)
	}
	if err := m.restart(ctx, set); err != nil {
		if len(set) == 0 {
			return err
		}
		// One bad adapter must not stop the base model from serving.
		log.Printf("[KNIRVLLAMA] llama-server would not start with the stored adapters (%v); starting without them", err)
		if err := m.restart(ctx, nil); err != nil {
			return err
		}
		set = nil
	}
	m.SetLoaded(set)
	return nil
}

// apply swaps the live set: drain, restart with the new set, and on failure restart
// with the previous one so a bad adapter cannot take the model down with it.
func (m *Manager) apply(ctx context.Context, next []Entry) error {
	if m.restart == nil {
		return ErrUnmanaged
	}
	m.reload.Lock()
	defer m.reload.Unlock()

	resume, err := m.gate.Pause(m.DrainTimeout)
	if err != nil {
		return err
	}
	defer resume()

	prev := m.Loaded()
	if err := m.restart(ctx, next); err != nil {
		log.Printf("[KNIRVLLAMA] adapter reload failed (%v); restoring %d previous adapter(s)", err, len(prev))
		if rerr := m.restart(ctx, prev); rerr != nil {
			return fmt.Errorf("reload failed (%v) and restoring the previous set also failed: %w", err, rerr)
		}
		return fmt.Errorf("llama-server rejected the adapter set (previous set restored): %w", err)
	}
	if err := m.store.Set(next); err != nil {
		return fmt.Errorf("adapters are loaded but the registry could not be saved: %w", err)
	}
	m.SetLoaded(next)
	return nil
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
