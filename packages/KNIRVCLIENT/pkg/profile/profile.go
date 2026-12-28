// Package profile stores Model Profiles for KNIRV Client (PM2.2).
//
// Layout (one folder per profile, nothing shared between profiles):
//
//	<root>/profiles/<profile_id>/profile.json
//	<root>/profiles/<profile_id>/data/
//	<root>/profiles/<profile_id>/checkpoints/
//	<root>/profiles/<profile_id>/runs/
//
// Every path handed out for a profile is derived from its validated ID, so a
// request for one profile cannot resolve into another profile's folder.
package profile

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

// Autonomy levels from the PrivateModel plan (§4.3).
const (
	AutonomyWatch    = "watch"
	AutonomySuggest  = "suggest"
	AutonomyApproval = "act_with_approval"
	AutonomyTrusted  = "trusted"
)

// External provider policies.
const (
	ExternalOff     = "off"
	ExternalOptedIn = "opted_in"
)

const (
	profilesDirName = "profiles"
	metadataName    = "profile.json"
	dataDirName     = "data"
	checkpointsName = "checkpoints"
	runsDirName     = "runs"
)

var (
	// ErrNotFound is returned when a profile does not exist.
	ErrNotFound = errors.New("profile: not found")
	// ErrExists is returned when creating a profile whose ID is taken.
	ErrExists = errors.New("profile: already exists")
	// ErrInvalid is returned for malformed profile fields.
	ErrInvalid = errors.New("profile: invalid")

	idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// Profile is one identity's model (work, home, business).
type Profile struct {
	ID                     string    `json:"profile_id"`
	Owner                  string    `json:"owner"`
	CortexID               string    `json:"cortex_id,omitempty"`
	Name                   string    `json:"name"`
	RuntimeNode            string    `json:"runtime_node,omitempty"`
	BaseModelHash          string    `json:"base_model_hash,omitempty"`
	ActiveAdapterVersion   string    `json:"active_adapter_version,omitempty"`
	ExternalProviderPolicy string    `json:"external_provider_policy"`
	AutonomyLevel          string    `json:"autonomy_level"`
	OptInShared            bool      `json:"opt_in_shared"`
	CreatedAt              time.Time `json:"created_at"`
	UpdatedAt              time.Time `json:"updated_at"`
}

// Dirs are the per-profile folders handed to the trainers and runtime.
type Dirs struct {
	Root        string // <root>/profiles/<id>
	Data        string // lessons and training input
	Checkpoints string // adapter and model checkpoints
	Runs        string // training run logs and status
}

// Store manages profiles under one root directory.
type Store struct {
	root string
	mu   sync.Mutex
	now  func() time.Time
}

// Open returns a Store rooted at root, creating the profiles folder.
func Open(root string) (*Store, error) {
	if root == "" {
		return nil, fmt.Errorf("%w: empty root", ErrInvalid)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(abs, profilesDirName), 0o700); err != nil {
		return nil, err
	}
	return &Store{root: abs, now: time.Now}, nil
}

// ValidID reports whether id is a safe profile identifier.
func ValidID(id string) bool {
	return idPattern.MatchString(id)
}

// NewID returns a random profile identifier.
func NewID() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "p-" + hex.EncodeToString(b), nil
}

// Create validates p, fills defaults, creates the profile folders and writes
// its metadata. An empty ID is generated.
func (s *Store) Create(p Profile) (Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if p.ID == "" {
		id, err := NewID()
		if err != nil {
			return Profile{}, err
		}
		p.ID = id
	}
	if p.ExternalProviderPolicy == "" {
		p.ExternalProviderPolicy = ExternalOff
	}
	if p.AutonomyLevel == "" {
		p.AutonomyLevel = AutonomyWatch
	}
	if err := validate(p); err != nil {
		return Profile{}, err
	}
	dir := s.profileDir(p.ID)
	if _, err := os.Stat(dir); err == nil {
		return Profile{}, ErrExists
	}
	now := s.now().UTC()
	p.CreatedAt, p.UpdatedAt = now, now

	for _, sub := range []string{"", dataDirName, checkpointsName, runsDirName} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return Profile{}, err
		}
	}
	if err := writeJSONAtomic(filepath.Join(dir, metadataName), p); err != nil {
		return Profile{}, err
	}
	return p, nil
}

// Get returns the profile with the given ID.
func (s *Store) Get(id string) (Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.get(id)
}

func (s *Store) get(id string) (Profile, error) {
	if !ValidID(id) {
		return Profile{}, fmt.Errorf("%w: id %q", ErrInvalid, id)
	}
	raw, err := os.ReadFile(filepath.Join(s.profileDir(id), metadataName))
	if errors.Is(err, os.ErrNotExist) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, err
	}
	var p Profile
	if err := json.Unmarshal(raw, &p); err != nil {
		return Profile{}, fmt.Errorf("profile: %s metadata unreadable: %w", id, err)
	}
	if p.ID != id {
		return Profile{}, fmt.Errorf("%w: metadata id %q does not match folder %q", ErrInvalid, p.ID, id)
	}
	return p, nil
}

// List returns all profiles sorted by ID. Folders without readable metadata are skipped.
func (s *Store) List() ([]Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(filepath.Join(s.root, profilesDirName))
	if err != nil {
		return nil, err
	}
	var out []Profile
	for _, e := range entries {
		if !e.IsDir() || !ValidID(e.Name()) {
			continue
		}
		p, err := s.get(e.Name())
		if err != nil {
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Update replaces the mutable fields of an existing profile. Owner, ID and
// CreatedAt are preserved from the stored record.
func (s *Store) Update(p Profile) (Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.get(p.ID)
	if err != nil {
		return Profile{}, err
	}
	p.Owner = cur.Owner
	p.CreatedAt = cur.CreatedAt
	if p.ExternalProviderPolicy == "" {
		p.ExternalProviderPolicy = ExternalOff
	}
	if p.AutonomyLevel == "" {
		p.AutonomyLevel = AutonomyWatch
	}
	if err := validate(p); err != nil {
		return Profile{}, err
	}
	p.UpdatedAt = s.now().UTC()
	if err := writeJSONAtomic(filepath.Join(s.profileDir(p.ID), metadataName), p); err != nil {
		return Profile{}, err
	}
	return p, nil
}

// Delete removes the profile folder and everything in it (data, checkpoints, runs).
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.get(id); err != nil {
		return err
	}
	return os.RemoveAll(s.profileDir(id))
}

// Dirs returns the per-profile folders for id. The profile must exist.
func (s *Store) Dirs(id string) (Dirs, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.get(id); err != nil {
		return Dirs{}, err
	}
	dir := s.profileDir(id)
	return Dirs{
		Root:        dir,
		Data:        filepath.Join(dir, dataDirName),
		Checkpoints: filepath.Join(dir, checkpointsName),
		Runs:        filepath.Join(dir, runsDirName),
	}, nil
}

// DataDir returns the data folder to pass to the trainers (MOD --data-dir).
func (s *Store) DataDir(id string) (string, error) {
	d, err := s.Dirs(id)
	if err != nil {
		return "", err
	}
	return d.Data, nil
}

func (s *Store) profileDir(id string) string {
	return filepath.Join(s.root, profilesDirName, id)
}

func validate(p Profile) error {
	switch {
	case !ValidID(p.ID):
		return fmt.Errorf("%w: id %q", ErrInvalid, p.ID)
	case p.Name == "" || len(p.Name) > 120:
		return fmt.Errorf("%w: name must be 1-120 characters", ErrInvalid)
	case p.Owner == "":
		return fmt.Errorf("%w: owner required", ErrInvalid)
	}
	switch p.AutonomyLevel {
	case AutonomyWatch, AutonomySuggest, AutonomyApproval, AutonomyTrusted:
	default:
		return fmt.Errorf("%w: autonomy_level %q", ErrInvalid, p.AutonomyLevel)
	}
	switch p.ExternalProviderPolicy {
	case ExternalOff, ExternalOptedIn:
	default:
		return fmt.Errorf("%w: external_provider_policy %q", ErrInvalid, p.ExternalProviderPolicy)
	}
	return nil
}

func writeJSONAtomic(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".profile-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
