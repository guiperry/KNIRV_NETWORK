package connection

// M2-2a: the Connection table behind Service is a Store. The default is the
// in-memory MemoryStore (a restart empties it, as before); FileStore (store_durable.go)
// is the durable implementation, server-local (Q499 O-3 A), and fails closed.
//
// The Store, not only the Service, enforces the two binding rules, so they hold
// across a restart and across two processes sharing one file:
//   - a grant binds once, for ever (the grant index is kept after disconnect);
//   - a cortex and stem pair holds at most one ACTIVE connection.

import (
	"errors"
	"fmt"
	"math/big"
	"sort"
	"sync"
)

var (
	// ErrStore wraps every store I/O failure. Service refuses (fail closed) rather than
	// act on state it could not read or write.
	ErrStore = errors.New("connection: store failure (fail closed)")
	// ErrCorruptStore means the stored table is unreadable, partial, or breaks an
	// invariant. The store refuses to load it and never overwrites it.
	ErrCorruptStore = errors.New("connection: stored table is corrupt or unreadable; refusing to load (fail closed)")
	// ErrStoreConflict is a Put that would change a stored connection's identity or
	// re-activate a disconnected one.
	ErrStoreConflict = errors.New("connection: store write conflicts with the stored connection")
	// ErrNoStore is returned by NewServiceWithStore for a nil store.
	ErrNoStore = errors.New("connection: a store is required")
)

// Store persists Connections and the two indexes the binding rules need.
type Store interface {
	// Put writes one Connection. A NEW connection (unknown id) is refused with
	// ErrGrantAlreadyBound when its grant is already bound and with
	// ErrPairAlreadyBound when it is active and its pair already has an active
	// connection; both checks and the write are one atomic step. An existing
	// connection may only be updated in place: its id, cortex, stem and grant
	// never change, and a disconnected connection never becomes active again.
	Put(c Connection) error
	// Get returns a copy of one Connection.
	Get(connectionID string) (Connection, bool, error)
	// ByGrant returns the connection a grant was bound to. It is kept after the
	// connection is disconnected: a grant binds once.
	ByGrant(grantID string) (string, bool, error)
	// ByPair returns the ACTIVE connection of a cortex and stem pair.
	ByPair(cortexID, stemID string) (string, bool, error)
}

// table is the shared in-memory form of the Connection table and its indexes.
type table struct {
	byID    map[string]*Connection
	byGrant map[string]string // grant ID -> connection ID, kept after disconnect
	byPair  map[string]string // cortex+stem -> ACTIVE connection ID
}

func newTable() *table {
	return &table{byID: map[string]*Connection{}, byGrant: map[string]string{}, byPair: map[string]string{}}
}

func validateConnection(c Connection) error {
	switch {
	case c.ConnectionID == "" || c.CortexID == "" || c.StemID == "" || c.GrantID == "":
		return fmt.Errorf("%w: connection id, cortex id, stem id and grant id are required", ErrStoreConflict)
	case c.Status != StatusActive && c.Status != StatusDisconnected:
		return fmt.Errorf("%w: unknown status %q", ErrStoreConflict, c.Status)
	case c.Proctor.ConnectionID != c.ConnectionID:
		return fmt.Errorf("%w: proctor row names another connection", ErrStoreConflict)
	case !validScope(c.Resources) || !validScope(c.Actions):
		return fmt.Errorf("%w: a scope list has an empty or oversized entry", ErrStoreConflict)
	}
	if _, err := parseCommitted(c.CommittedBaseUnits); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreConflict, err)
	}
	if err := validateReleases(c.CommitReleases); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreConflict, err)
	}
	return nil
}

// validateReleases checks the release log of one row: bounded, the releases of
// each request id numbered 1, 2, ... in log order (no duplicate occurrence), every
// amount a positive decimal and every before/after a valid amount with
// before - amount = after.
func validateReleases(rs []CommitRelease) error {
	if len(rs) > MaxCommitReleases {
		return ErrReleaseLogFull
	}
	seen := make(map[string]int, len(rs))
	for _, r := range rs {
		if r.RequestID == "" || !validHoldID(r.RequestID) || r.Occurrence != seen[r.RequestID]+1 {
			return ErrBadRelease
		}
		seen[r.RequestID]++
		amt, err := parseCommitted(r.AmountBaseUnits)
		if err != nil || amt.Sign() <= 0 {
			return ErrBadRelease
		}
		before, err1 := parseCommitted(r.BeforeBaseUnits)
		after, err2 := parseCommitted(r.AfterBaseUnits)
		if err1 != nil || err2 != nil || new(big.Int).Sub(before, amt).Cmp(after) != 0 {
			return ErrBadRelease
		}
	}
	return nil
}

// checkCommitChange enforces the committed-spend rules on an update (Q508 X5,
// T-233 S2b): the release log is append-only, and the committed amount only grows,
// except by exactly ONE new release record whose before/after equal the old and
// new amounts. Any other lower amount, or a rewritten or shortened log, is refused.
func checkCommitChange(cur, next *Connection) error {
	if len(next.CommitReleases) < len(cur.CommitReleases) {
		return fmt.Errorf("%w: connection %s release log would shrink", ErrStoreConflict, next.ConnectionID)
	}
	for i := range cur.CommitReleases {
		if next.CommitReleases[i] != cur.CommitReleases[i] {
			return fmt.Errorf("%w: connection %s release log would be rewritten", ErrStoreConflict, next.ConnectionID)
		}
	}
	oldC, _ := parseCommitted(cur.CommittedBaseUnits)
	newC, _ := parseCommitted(next.CommittedBaseUnits)
	switch added := len(next.CommitReleases) - len(cur.CommitReleases); added {
	case 0:
		if newC.Cmp(oldC) < 0 {
			return fmt.Errorf("%w: connection %s committed amount would shrink", ErrStoreConflict, next.ConnectionID)
		}
	case 1:
		r := next.CommitReleases[len(next.CommitReleases)-1]
		before, _ := parseCommitted(r.BeforeBaseUnits)
		after, _ := parseCommitted(r.AfterBaseUnits)
		if before.Cmp(oldC) != 0 || after.Cmp(newC) != 0 {
			return fmt.Errorf("%w: connection %s release record does not match the committed change", ErrStoreConflict, next.ConnectionID)
		}
	default:
		return fmt.Errorf("%w: connection %s more than one release in one write", ErrStoreConflict, next.ConnectionID)
	}
	return nil
}

// put applies one write under the rules documented on Store.Put.
func (t *table) put(c Connection) error {
	if err := validateConnection(c); err != nil {
		return err
	}
	pair := pairKey(c.CortexID, c.StemID)
	if cur, ok := t.byID[c.ConnectionID]; ok {
		if cur.CortexID != c.CortexID || cur.StemID != c.StemID || cur.GrantID != c.GrantID {
			return fmt.Errorf("%w: connection %s identity changed", ErrStoreConflict, c.ConnectionID)
		}
		if cur.Status == StatusDisconnected && c.Status == StatusActive {
			return fmt.Errorf("%w: connection %s is disconnected and cannot become active again", ErrStoreConflict, c.ConnectionID)
		}
		// The verified scope is fixed at Bind; committed spend only grows.
		if cur.GrantHash != c.GrantHash || !sameStrings(cur.Resources, c.Resources) || !sameStrings(cur.Actions, c.Actions) {
			return fmt.Errorf("%w: connection %s verified scope changed", ErrStoreConflict, c.ConnectionID)
		}
		if err := checkCommitChange(cur, &c); err != nil {
			return err
		}
	} else {
		if _, used := t.byGrant[c.GrantID]; used {
			return ErrGrantAlreadyBound
		}
		if c.Status == StatusActive {
			if _, bound := t.byPair[pair]; bound {
				return ErrPairAlreadyBound
			}
		}
	}
	cp := clone(&c)
	t.byID[c.ConnectionID] = &cp
	t.byGrant[c.GrantID] = c.ConnectionID
	if c.Status == StatusActive {
		t.byPair[pair] = c.ConnectionID
	} else if t.byPair[pair] == c.ConnectionID {
		delete(t.byPair, pair)
	}
	return nil
}

func (t *table) get(id string) (Connection, bool) {
	c, ok := t.byID[id]
	if !ok {
		return Connection{}, false
	}
	return clone(c), true
}

// list returns every connection ordered by id (a stable file layout).
func (t *table) list() []Connection {
	out := make([]Connection, 0, len(t.byID))
	for _, c := range t.byID {
		out = append(out, clone(c))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ConnectionID < out[j].ConnectionID })
	return out
}

// loadTable rebuilds a table from stored connections and checks every invariant
// a running store keeps: a stored table that breaks one is corrupt.
func loadTable(conns []Connection) (*table, error) {
	t := newTable()
	for _, c := range conns {
		if err := validateConnection(c); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCorruptStore, err)
		}
		if _, dup := t.byID[c.ConnectionID]; dup {
			return nil, fmt.Errorf("%w: duplicate connection id %s", ErrCorruptStore, c.ConnectionID)
		}
		if _, dup := t.byGrant[c.GrantID]; dup {
			return nil, fmt.Errorf("%w: grant %s is bound twice", ErrCorruptStore, c.GrantID)
		}
		pair := pairKey(c.CortexID, c.StemID)
		if c.Status == StatusActive {
			if _, dup := t.byPair[pair]; dup {
				return nil, fmt.Errorf("%w: two active connections for one cortex and stem", ErrCorruptStore)
			}
			t.byPair[pair] = c.ConnectionID
		}
		cp := clone(&c)
		t.byID[c.ConnectionID] = &cp
		t.byGrant[c.GrantID] = c.ConnectionID
	}
	return t, nil
}

// MemoryStore is the default in-process Store.
type MemoryStore struct {
	mu sync.Mutex
	t  *table
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore { return &MemoryStore{t: newTable()} }

// Put implements Store.
func (m *MemoryStore) Put(c Connection) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.t.put(c)
}

// Get implements Store.
func (m *MemoryStore) Get(connectionID string) (Connection, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.t.get(connectionID)
	return c, ok, nil
}

// ByGrant implements Store.
func (m *MemoryStore) ByGrant(grantID string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.t.byGrant[grantID]
	return id, ok, nil
}

// ByPair implements Store.
func (m *MemoryStore) ByPair(cortexID, stemID string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.t.byPair[pairKey(cortexID, stemID)]
	return id, ok, nil
}

// sizes returns the number of connections, grants and active pairs (tests).
func (m *MemoryStore) sizes() [3]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return [3]int{len(m.t.byID), len(m.t.byGrant), len(m.t.byPair)}
}
