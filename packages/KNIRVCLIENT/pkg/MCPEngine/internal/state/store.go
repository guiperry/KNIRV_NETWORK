// Package state is the small key/value store that install and run state are
// persisted to, so they survive a restart (E11). The database implements it.
package state

// Store persists string values under string keys.
type Store interface {
	SetState(key, value string) error
	// ListState returns every key with the given prefix, mapped to its value.
	ListState(prefix string) (map[string]string, error)
}
