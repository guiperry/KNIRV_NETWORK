package stems

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Store persists Stem records and gives each Stem a data directory.
type Store interface {
	Save(r Record) error
	Load(id string) (Record, error)
	List() ([]Record, error)
	Delete(id string) error
	Dir(id string) string
}

// FileStore keeps each Stem in Root/<id>/stem.json, written atomically with
// mode 0600.
type FileStore struct {
	Root string
}

// Dir returns the Stem's directory. It does not check the id.
func (s FileStore) Dir(id string) string { return filepath.Join(s.Root, id) }

// Save writes the record atomically.
func (s FileStore) Save(r Record) error {
	if !ValidID(r.ID) {
		return refuse("invalid stem id")
	}
	if err := os.MkdirAll(s.Dir(r.ID), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.Dir(r.ID), "stem.json"), b, 0o600)
}

// Load reads one record. An unknown or malformed id is ErrNotFound.
func (s FileStore) Load(id string) (Record, error) {
	if !ValidID(id) {
		return Record{}, ErrNotFound
	}
	b, err := os.ReadFile(filepath.Join(s.Dir(id), "stem.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, err
	}
	return r, nil
}

// List returns every readable stored record. Directories with a bad id are
// skipped. A record that fails to load is reported in the error, but the other
// records are still returned.
func (s FileStore) List() ([]Record, error) {
	entries, err := os.ReadDir(s.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Record
	var errs []error
	for _, e := range entries {
		if !e.IsDir() || !ValidID(e.Name()) {
			continue
		}
		r, err := s.Load(e.Name())
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("stem %s: %w", e.Name(), err))
			continue
		}
		out = append(out, r)
	}
	return out, errors.Join(errs...)
}

// Delete removes the Stem's directory, including its data.
func (s FileStore) Delete(id string) error {
	if !ValidID(id) {
		return ErrNotFound
	}
	return os.RemoveAll(s.Dir(id))
}

// writeAtomic writes a temp file in the same directory, syncs it, sets the mode
// and renames it over path.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".stem-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		return err
	}
	return os.Rename(name, path)
}
