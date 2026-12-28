package stems

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"knirv-installer/internal/services"
)

// Verifier checks a raw Controller-signed grant and returns its content. The
// host wires the KNIRVSDK canonical verification behind it.
type Verifier interface {
	VerifyGrant(raw []byte, now time.Time) (Grant, error)
}

// Processes is the part of internal/services the registry uses.
type Processes interface {
	Register(svc services.Service) error
	Start(name string) error
	Stop(name string) error
}

// Config holds the registry's collaborators. All of them are required.
type Config struct {
	Store    Store
	Verifier Verifier
	Procs    Processes
	LocalOff func() bool // true while the local off lock is set
	Clock    func() time.Time
}

// Registry owns Stem records and their lifecycle. One lock covers each call,
// so a grant check and a start cannot interleave.
type Registry struct {
	mu  sync.Mutex
	cfg Config
}

// NewRegistry validates cfg. A nil LocalOff is refused rather than read as off.
func NewRegistry(cfg Config) (*Registry, error) {
	if cfg.Store == nil || cfg.Verifier == nil || cfg.Procs == nil || cfg.LocalOff == nil {
		return nil, errors.New("stems: store, verifier, processes and local-off check are required")
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	return &Registry{cfg: cfg}, nil
}

func svcName(id string) string { return "stem-" + id }

func serviceFor(store Store, id string) services.Service {
	return services.Service{
		Name:    svcName(id),
		Command: "knirv-client",
		Args:    []string{"stem", "run", id},
		Env:     []string{"STEM_ID=" + id},
		DataDir: filepath.Join(store.Dir(id), "data"),
	}
}

// Create adds a Stem. A Stem created on the computer starts in awaiting_grant
// and cannot start until the Controller signs a grant for it.
func (r *Registry) Create(id, name, cortexID, hands, model string, autostart bool) (Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !ValidID(id) {
		return Record{}, refuse("invalid stem id")
	}
	if cortexID == "" {
		return Record{}, refuse("cortex id required")
	}
	if hands != HandsLocal && hands != HandsCloud {
		return Record{}, refuse("hands source must be local or cloud")
	}
	if _, err := r.cfg.Store.Load(id); err == nil {
		return Record{}, refuse("stem %s exists", id)
	} else if !errors.Is(err, ErrNotFound) {
		return Record{}, err
	}
	now := r.cfg.Clock()
	rec := Record{
		ID: id, Name: name, CortexID: cortexID,
		GrantStatus: GrantNone, State: StateAwaitingGrant,
		HandsSource: hands, ModelOrAdapter: model, AutoStart: autostart,
		CreatedAt: now, LastActiveAt: now, ProofLabel: ProofLabel,
	}
	svc := serviceFor(r.cfg.Store, id)
	if err := svc.Validate(); err != nil {
		return Record{}, err
	}
	// F3: save the record before registering the process. The manager has no
	// Unregister, so a failed save must not leave a registration behind.
	if err := r.cfg.Store.Save(rec); err != nil {
		return Record{}, err
	}
	if err := r.cfg.Procs.Register(svc); err != nil {
		// Roll back the record so the id is free again.
		if delErr := r.cfg.Store.Delete(id); delErr != nil {
			return Record{}, fmt.Errorf("stems: register %s: %w (rollback delete failed: %v)", id, err, delErr)
		}
		return Record{}, err
	}
	return rec, nil
}

// AttachGrant verifies a Controller-signed grant for one Stem and records it.
// The grant must name this Stem and its Cortex, cover the Stem's current scope,
// be unexpired, carry a new nonce, and be issued after the last accepted grant.
func (r *Registry) AttachGrant(id string, raw []byte) (Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, err := r.cfg.Store.Load(id)
	if err != nil {
		return Record{}, err
	}
	if rec.State == StateDeleted {
		return Record{}, refuse("stem deleted")
	}
	now := r.cfg.Clock()
	g, err := r.cfg.Verifier.VerifyGrant(raw, now)
	if err != nil {
		return Record{}, refuse("grant signature rejected")
	}
	switch {
	case g.StemID != id:
		return Record{}, refuse("grant is for another stem")
	case g.CortexID != rec.CortexID:
		return Record{}, refuse("grant is for another cortex")
	case g.Nonce == "":
		return Record{}, refuse("grant has no nonce")
	case g.Nonce == rec.GrantNonce:
		return Record{}, refuse("replayed grant")
	case !rec.GrantIssued.IsZero() && !g.IssuedAt.After(rec.GrantIssued):
		return Record{}, refuse("grant is older than the accepted one")
	case g.ExpiresAt.IsZero():
		return Record{}, refuse("grant has no expiry")
	case !now.Before(g.ExpiresAt):
		return Record{}, refuse("grant expired")
	case g.Scope != scopeOf(rec.HandsSource, rec.ModelOrAdapter):
		return Record{}, refuse("grant scope does not match the stem")
	}
	rec.GrantID = g.ID
	rec.GrantNonce = g.Nonce
	rec.GrantIssued = g.IssuedAt
	rec.GrantExpires = g.ExpiresAt
	rec.GrantStatus = GrantValid
	rec.Scope = g.Scope
	if rec.State == StateAwaitingGrant {
		rec.State = StateStopped
	}
	if err := r.cfg.Store.Save(rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// Start runs the Stem's process. It refuses while local off is set, without a
// valid grant, after the grant has expired, and when the scope changed without
// a new grant. Each check runs on every start.
func (r *Registry) Start(id string) (Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, err := r.cfg.Store.Load(id)
	if err != nil {
		return Record{}, err
	}
	if rec.State == StateDeleted {
		return Record{}, refuse("stem deleted")
	}
	if r.cfg.LocalOff() {
		return Record{}, refuse("local off")
	}
	if rec.GrantStatus != GrantValid {
		return Record{}, refuse("no valid grant")
	}
	now := r.cfg.Clock()
	if rec.GrantExpires.IsZero() || !now.Before(rec.GrantExpires) {
		rec.GrantStatus = GrantExpired
		if err := r.cfg.Store.Save(rec); err != nil {
			return Record{}, err
		}
		return Record{}, refuse("grant expired")
	}
	if rec.Scope != scopeOf(rec.HandsSource, rec.ModelOrAdapter) {
		return Record{}, refuse("scope changed without a new grant")
	}
	if rec.State == StateRunning {
		return rec, nil
	}
	if err := r.cfg.Procs.Start(svcName(id)); err != nil {
		rec.State = StateFailed
		_ = r.cfg.Store.Save(rec)
		return Record{}, fmt.Errorf("stems: start %s: %w", id, err)
	}
	rec.State = StateRunning
	rec.LastActiveAt = now
	if err := r.cfg.Store.Save(rec); err != nil {
		// F2: the process is up but its state cannot be recorded. Roll the
		// process back so it does not run while the stored state says stopped.
		if stopErr := r.cfg.Procs.Stop(svcName(id)); stopErr != nil {
			return Record{}, fmt.Errorf("stems: persist start %s: %w (rollback stop failed: %v)", id, err, stopErr)
		}
		return Record{}, fmt.Errorf("stems: persist start %s: %w", id, err)
	}
	return rec, nil
}

// Stop ends the Stem's process. It needs no grant and works while local off is
// set, and it still works after the grant has expired.
func (r *Registry) Stop(id string) (Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, err := r.cfg.Store.Load(id)
	if err != nil {
		return Record{}, err
	}
	if rec.State == StateDeleted {
		return Record{}, refuse("stem deleted")
	}
	if rec.State != StateRunning {
		return rec, nil
	}
	if err := r.cfg.Procs.Stop(svcName(id)); err != nil {
		return Record{}, fmt.Errorf("stems: stop %s: %w", id, err)
	}
	rec.State = StateStopped
	rec.LastActiveAt = r.cfg.Clock()
	if err := r.cfg.Store.Save(rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// Restart stops then starts. Start runs every check again.
func (r *Registry) Restart(id string) (Record, error) {
	if _, err := r.Stop(id); err != nil {
		return Record{}, err
	}
	return r.Start(id)
}

// StopAll stops every running Stem. The host calls it when local off is set.
// F1: a bad record does not stop the pass. Healthy records are still stopped,
// and the list error is returned with the stop errors.
func (r *Registry) StopAll() error {
	recs, listErr := r.cfg.Store.List()
	errs := []error{listErr}
	for _, rec := range recs {
		if rec.State != StateRunning {
			continue
		}
		if _, err := r.Stop(rec.ID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Change is a partial update. Nil fields are left as they are.
type Change struct {
	Name           *string
	HandsSource    *string
	ModelOrAdapter *string
	AutoStart      *bool
}

// Configure applies a change. Name and autostart apply at once. A change to the
// hands source or model or adapter changes the scope: the Stem must be stopped,
// its grant is dropped, and it waits for a new Controller grant that covers the
// new scope.
func (r *Registry) Configure(id string, c Change) (Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, err := r.cfg.Store.Load(id)
	if err != nil {
		return Record{}, err
	}
	if rec.State == StateDeleted {
		return Record{}, refuse("stem deleted")
	}
	scopeChanged := false
	if c.HandsSource != nil {
		if *c.HandsSource != HandsLocal && *c.HandsSource != HandsCloud {
			return Record{}, refuse("hands source must be local or cloud")
		}
		if *c.HandsSource != rec.HandsSource {
			scopeChanged = true
		}
		rec.HandsSource = *c.HandsSource
	}
	if c.ModelOrAdapter != nil {
		if *c.ModelOrAdapter != rec.ModelOrAdapter {
			scopeChanged = true
		}
		rec.ModelOrAdapter = *c.ModelOrAdapter
	}
	if c.Name != nil {
		rec.Name = *c.Name
	}
	if c.AutoStart != nil {
		rec.AutoStart = *c.AutoStart
	}
	if scopeChanged {
		if rec.State == StateRunning {
			return Record{}, refuse("stop the stem before changing its scope")
		}
		rec.Scope = ""
		rec.GrantID = ""
		rec.GrantExpires = time.Time{}
		rec.GrantStatus = GrantNone
		rec.State = StateAwaitingGrant
	}
	if err := r.cfg.Store.Save(rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// Delete stops the Stem if it runs, then removes its record and data. The
// process registration stays in the manager (open item: no Unregister there).
func (r *Registry) Delete(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, err := r.cfg.Store.Load(id)
	if err != nil {
		return err
	}
	if rec.State == StateRunning {
		if err := r.cfg.Procs.Stop(svcName(id)); err != nil {
			return fmt.Errorf("stems: stop %s before delete: %w", id, err)
		}
	}
	return r.cfg.Store.Delete(id)
}

// Get returns one record.
func (r *Registry) Get(id string) (Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg.Store.Load(id)
}

// List returns every record.
func (r *Registry) List() ([]Record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg.Store.List()
}
