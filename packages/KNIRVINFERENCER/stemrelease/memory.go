package stemrelease

import (
	"errors"
	"sync"
)

// MemorySource is an in-memory ValueSource for tests and the spike; not for production.
type MemorySource struct {
	mu     sync.Mutex
	values map[string]map[string]memValue
	calls  []string
}

type memValue struct {
	value    []byte
	minLevel TrustLevel
}

// NewMemorySource returns an empty source.
func NewMemorySource() *MemorySource {
	return &MemorySource{values: map[string]map[string]memValue{}}
}

// Put stores one value for a Cortex.
func (s *MemorySource) Put(cortexID, name string, value []byte, min TrustLevel) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values[cortexID] == nil {
		s.values[cortexID] = map[string]memValue{}
	}
	s.values[cortexID][name] = memValue{value: value, minLevel: min}
}

// ReadValue implements ValueSource and records each requested name.
func (s *MemorySource) ReadValue(cortexID, name string) ([]byte, TrustLevel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, name)
	v, ok := s.values[cortexID][name]
	if !ok {
		return nil, 0, errors.New("no such value")
	}
	return v.value, v.minLevel, nil
}

// Calls returns the names requested so far, in order.
func (s *MemorySource) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// MemoryLog is an in-memory ReleaseLog. FailNext makes the next Append fail.
type MemoryLog struct {
	mu       sync.Mutex
	entries  []LogEntry
	FailNext bool
}

// Append records an entry unless FailNext is set.
func (l *MemoryLog) Append(e LogEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.FailNext {
		l.FailNext = false
		return errors.New("log unavailable")
	}
	l.entries = append(l.entries, e)
	return nil
}

// Entries returns a copy of the log.
func (l *MemoryLog) Entries() []LogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]LogEntry(nil), l.entries...)
}

// MemoryStore is an in-memory ReleaseStore.
type MemoryStore struct {
	mu sync.Mutex
	m  map[string]Released
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore { return &MemoryStore{m: map[string]Released{}} }

func storeKey(stemID, cortexID, name string) string {
	return stemID + "\x00" + cortexID + "\x00" + name
}

// Get returns a released value if one is stored.
func (s *MemoryStore) Get(stemID, cortexID, name string) (Released, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.m[storeKey(stemID, cortexID, name)]
	return r, ok
}

// Put stores a released value.
func (s *MemoryStore) Put(stemID, cortexID, name string, r Released) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[storeKey(stemID, cortexID, name)] = r
}
