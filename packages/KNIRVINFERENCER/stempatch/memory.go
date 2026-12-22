package stempatch

import (
	"errors"
	"fmt"
	"sync"
)

// MemoryStore is an in-memory PatchStore that keeps Put order. Tests and the spike only.
type MemoryStore struct {
	mu    sync.Mutex
	order []string
	items map[string]Patch
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{items: map[string]Patch{}}
}

// Put stores p. A duplicate id is an error.
func (s *MemoryStore) Put(p Patch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[p.PatchID]; ok {
		return fmt.Errorf("duplicate patch id %q", p.PatchID)
	}
	s.items[p.PatchID] = p
	s.order = append(s.order, p.PatchID)
	return nil
}

// Get returns the patch with id, if present.
func (s *MemoryStore) Get(id string) (Patch, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.items[id]
	return p, ok
}

// Delete removes the patch with id. Deleting a missing id is an error.
func (s *MemoryStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[id]; !ok {
		return fmt.Errorf("no patch %q to delete", id)
	}
	delete(s.items, id)
	for i, got := range s.order {
		if got == id {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
	return nil
}

// List returns the stored patches in Put order.
func (s *MemoryStore) List() []Patch {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Patch, 0, len(s.order))
	for _, id := range s.order {
		out = append(out, s.items[id])
	}
	return out
}

// MemoryWriter records writes. FailNext makes the next WritePatch fail once.
type MemoryWriter struct {
	mu       sync.Mutex
	writes   []Patch
	FailNext bool
}

// WritePatch implements PatchWriter.
func (w *MemoryWriter) WritePatch(p Patch) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.FailNext {
		w.FailNext = false
		return errors.New("memory writer: forced failure")
	}
	w.writes = append(w.writes, p)
	return nil
}

// Written returns the patches written so far, in order.
func (w *MemoryWriter) Written() []Patch {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]Patch(nil), w.writes...)
}
