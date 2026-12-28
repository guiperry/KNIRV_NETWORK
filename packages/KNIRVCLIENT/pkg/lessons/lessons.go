// Package lessons stores per-profile lessons (PM3.3) on top of pkg/profile.
//
// Layout (inside each profile's data folder, nothing shared between profiles):
//
//	<root>/profiles/<profile_id>/data/lessons/<lesson_id>.json
//
// Delete removes the record file. Exclude keeps the file but drops the lesson
// from Export. Symlinked lesson files or a symlinked lessons folder are refused.
package lessons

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
	"strings"
	"sync"
	"time"

	"knirv-installer/pkg/profile"
)

const (
	lessonsDirName = "lessons"
	maxTextLen     = 4000
	maxSourceLen   = 120
)

var (
	// ErrNotFound is returned when a lesson does not exist in the profile.
	ErrNotFound = errors.New("lessons: not found")
	// ErrInvalid is returned for malformed IDs or fields.
	ErrInvalid = errors.New("lessons: invalid")
	// ErrUnsafe is returned when a lesson path is a symlink or not a plain file/folder.
	ErrUnsafe = errors.New("lessons: unsafe path refused")

	idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// Lesson is one thing a profile learned from the owner.
type Lesson struct {
	ID        string    `json:"lesson_id"`
	ProfileID string    `json:"profile_id"`
	Text      string    `json:"text"`
	Source    string    `json:"source,omitempty"`
	Excluded  bool      `json:"excluded"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Export is the document returned by Store.Export.
type Export struct {
	ProfileID  string    `json:"profile_id"`
	ExportedAt time.Time `json:"exported_at"`
	Lessons    []Lesson  `json:"lessons"`
}

// Store manages lessons for profiles held by a profile.Store.
type Store struct {
	profiles *profile.Store
	mu       sync.Mutex
	now      func() time.Time
}

// Open returns a lesson Store over the given profile Store.
func Open(p *profile.Store) (*Store, error) {
	if p == nil {
		return nil, fmt.Errorf("%w: nil profile store", ErrInvalid)
	}
	return &Store{profiles: p, now: time.Now}, nil
}

// Create stores a new lesson for profileID. The profile must exist.
func (s *Store) Create(profileID, text, source string) (Lesson, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	text, err := validateFields(text, source)
	if err != nil {
		return Lesson{}, err
	}
	dir, err := s.lessonsDir(profileID, true)
	if err != nil {
		return Lesson{}, err
	}
	id, err := newID()
	if err != nil {
		return Lesson{}, err
	}
	now := s.now().UTC()
	l := Lesson{
		ID:        id,
		ProfileID: profileID,
		Text:      text,
		Source:    source,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := writeJSONAtomic(filepath.Join(dir, id+".json"), l); err != nil {
		return Lesson{}, err
	}
	return l, nil
}

// Get returns one lesson of profileID.
func (s *Store) Get(profileID, id string) (Lesson, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.lessonFile(profileID, id, false)
	if err != nil {
		return Lesson{}, err
	}
	return readLesson(path, profileID, id)
}

// List returns all lessons of profileID, excluded ones included, sorted by ID.
func (s *Store) List(profileID string) ([]Lesson, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.list(profileID)
}

// Edit replaces the text of an existing lesson.
func (s *Store) Edit(profileID, id, text string) (Lesson, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	text, err := validateFields(text, "")
	if err != nil {
		return Lesson{}, err
	}
	path, err := s.lessonFile(profileID, id, false)
	if err != nil {
		return Lesson{}, err
	}
	l, err := readLesson(path, profileID, id)
	if err != nil {
		return Lesson{}, err
	}
	l.Text = text
	l.UpdatedAt = s.now().UTC()
	if err := writeJSONAtomic(path, l); err != nil {
		return Lesson{}, err
	}
	return l, nil
}

// SetExcluded marks a lesson in or out of Export. The record stays on disk.
func (s *Store) SetExcluded(profileID, id string, excluded bool) (Lesson, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	path, err := s.lessonFile(profileID, id, false)
	if err != nil {
		return Lesson{}, err
	}
	l, err := readLesson(path, profileID, id)
	if err != nil {
		return Lesson{}, err
	}
	l.Excluded = excluded
	l.UpdatedAt = s.now().UTC()
	if err := writeJSONAtomic(path, l); err != nil {
		return Lesson{}, err
	}
	return l, nil
}

// Delete removes the lesson file from disk. It is then absent from List and Export.
func (s *Store) Delete(profileID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	path, err := s.lessonFile(profileID, id, false)
	if err != nil {
		return err
	}
	if _, err := readLesson(path, profileID, id); err != nil {
		return err
	}
	return os.Remove(path)
}

// Export returns the JSON document of profileID's lessons that are not excluded.
func (s *Store) Export(profileID string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	all, err := s.list(profileID)
	if err != nil {
		return nil, err
	}
	doc := Export{
		ProfileID:  profileID,
		ExportedAt: s.now().UTC(),
		Lessons:    make([]Lesson, 0, len(all)),
	}
	for _, l := range all {
		if !l.Excluded {
			doc.Lessons = append(doc.Lessons, l)
		}
	}
	return json.MarshalIndent(doc, "", "  ")
}

func (s *Store) list(profileID string) ([]Lesson, error) {
	dir, err := s.lessonsDir(profileID, false)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Lesson{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Lesson{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !idPattern.MatchString(id) {
			continue
		}
		l, err := readLesson(filepath.Join(dir, name), profileID, id)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// lessonsDir returns <profile data>/lessons. With create=true the folder is made.
// A symlink or non-directory at that path is refused.
func (s *Store) lessonsDir(profileID string, create bool) (string, error) {
	data, err := s.profiles.DataDir(profileID)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(data, lessonsDirName)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if !create {
			return dir, nil
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: lessons folder of profile %s", ErrUnsafe, profileID)
	}
	return dir, nil
}

// lessonFile validates id and returns its record path inside the profile.
func (s *Store) lessonFile(profileID, id string, create bool) (string, error) {
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("%w: lesson id %q", ErrInvalid, id)
	}
	dir, err := s.lessonsDir(profileID, create)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, id+".json"), nil
}

// readLesson loads a record. Symlinks and non-regular files are refused.
func readLesson(path, profileID, id string) (Lesson, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return Lesson{}, ErrNotFound
	}
	if err != nil {
		return Lesson{}, err
	}
	if !info.Mode().IsRegular() {
		return Lesson{}, fmt.Errorf("%w: lesson %s", ErrUnsafe, id)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Lesson{}, err
	}
	var l Lesson
	if err := json.Unmarshal(raw, &l); err != nil {
		return Lesson{}, fmt.Errorf("lessons: %s unreadable: %w", id, err)
	}
	if l.ID != id || l.ProfileID != profileID {
		return Lesson{}, fmt.Errorf("%w: record ids do not match file %s", ErrInvalid, id)
	}
	return l, nil
}

// validateFields trims text and checks both fields. Returns the trimmed text.
func validateFields(text, source string) (string, error) {
	text = strings.TrimSpace(text)
	switch {
	case text == "" || len(text) > maxTextLen:
		return "", fmt.Errorf("%w: text must be 1-%d characters", ErrInvalid, maxTextLen)
	case len(source) > maxSourceLen:
		return "", fmt.Errorf("%w: source longer than %d characters", ErrInvalid, maxSourceLen)
	}
	return text, nil
}

func newID() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "l-" + hex.EncodeToString(b), nil
}

func writeJSONAtomic(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".lesson-*.json")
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
