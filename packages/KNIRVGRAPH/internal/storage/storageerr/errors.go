// Package storageerr holds the storage sentinel errors in a dependency-free
// leaf package, so callers that only need to classify a "not found" result
// (for example internal/locator) do not import internal/storage and, through
// it, the badger and goleveldb backends.
package storageerr

import "errors"

// ErrNotFound reports that a key has no record. internal/storage re-exports
// this same value as storage.ErrNotFound.
var ErrNotFound = errors.New("key not found")
