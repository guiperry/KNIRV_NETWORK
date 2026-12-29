package computeruse

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// RevokeStore keeps the pairing ids revoked at this computer across restarts
// (T-1029). A revoke that is lost on restart would re-admit the pairing, so the
// Core treats any load or save failure as fail closed (see Core.RevokePairing).
type RevokeStore interface {
	// Load returns the stored ids. A store that does not exist yet is empty,
	// not an error. Any other problem is an error.
	Load() ([]string, error)
	// Save replaces the stored ids. It must be durable when it returns nil.
	Save(ids []string) error
}

// revokeFileVersion is the on-disk schema version. Unknown versions fail closed.
const revokeFileVersion = 1

// revokeFile is the JSON document written to disk.
type revokeFile struct {
	Version  int      `json:"version"`
	Pairings []string `json:"pairings"`
}

// FileRevokeStore keeps the list in one JSON file. Writes go to a temp file
// that is fsynced and renamed over Path, so a crash leaves the old list or the
// new one, never a torn file. The file is created with mode 0600.
type FileRevokeStore struct {
	Path string
}

// Load reads the list. A missing file is an empty list. A corrupt file, an
// unknown version or an empty id is an error.
func (s FileRevokeStore) Load() ([]string, error) {
	data, err := os.ReadFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read revoke list: %w", err)
	}
	var f revokeFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("revoke list corrupt: %w", err)
	}
	if f.Version != revokeFileVersion {
		return nil, fmt.Errorf("revoke list version %d unsupported", f.Version)
	}
	for _, id := range f.Pairings {
		if id == "" {
			return nil, errors.New("revoke list holds an empty pairing id")
		}
	}
	return f.Pairings, nil
}

// Save writes the list durably. Ids are written sorted so the file is stable.
func (s FileRevokeStore) Save(ids []string) error {
	sorted := append([]string(nil), ids...)
	sort.Strings(sorted)
	data, err := json.MarshalIndent(revokeFile{Version: revokeFileVersion, Pairings: sorted}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode revoke list: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return fmt.Errorf("create revoke list dir: %w", err)
	}
	tmp := s.Path + ".tmp"
	if err := writeSynced(tmp, append(data, '\n')); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.Path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace revoke list: %w", err)
	}
	return nil
}

// writeSynced writes data to path with mode 0600 and fsyncs it before close.
func writeSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("write revoke list: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write revoke list: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync revoke list: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write revoke list: %w", err)
	}
	return nil
}
