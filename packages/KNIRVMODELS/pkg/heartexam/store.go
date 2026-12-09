package heartexam

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var (
	ErrExamNotFound   = errors.New("heartexam: no stored exam for version")
	ErrStoreWrite     = errors.New("heartexam: exam store write failed")
	ErrInvalidVersion = errors.New("heartexam: empty or unsafe exam version")
)

// AttemptRecord is the persisted outcome of one promotion attempt against a
// sealed exam version (§3.6.5 "a promotion attempt uses a new exam version",
// §3.6.7 "demotion is automatic and logged"). It carries the deterministic
// GradeReport plus its canonical hash, and the state the attempt targeted.
// Ordinal is assigned by the store (deterministic sequence, no clock).
type AttemptRecord struct {
	ExamVersion string      `json:"exam_version"`
	Stage       Stage       `json:"stage"`
	Attempt     int         `json:"attempt"`
	Ordinal     int         `json:"ordinal"`
	Report      GradeReport `json:"report"`
	Canonical   string      `json:"canonical"`
	ToState     State       `json:"to_state"`
	Passed      bool        `json:"passed"`
}

// ExamStore persists sealed exam versions and attempt results behind an
// interface (§3.6.5 "Registered and sealed", §3.6.7 "logged"). Implementations
// must be deterministic: the same writes yield the same bytes/order. The
// GPU/owner tracks never write through this store directly.
type ExamStore interface {
	SaveExam(exam *Exam) error
	LoadExam(version string) (*Exam, error)
	ListExamVersions() ([]string, error)
	SaveAttempt(rec AttemptRecord) error
	LoadAttempts(version string) ([]AttemptRecord, error)
}

// checkVersion rejects empty or path-traversal versions. A version is a
// content hash, but the file store must still fail closed on untrusted input.
func checkVersion(version string) error {
	if version == "" || strings.ContainsAny(version, "/\\") || version == "." || version == ".." {
		return ErrInvalidVersion
	}
	return nil
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreWrite, err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreWrite, err)
	}
	return nil
}

// MemStore is an in-memory, deterministic ExamStore for synthetic tests.
type MemStore struct {
	exams    map[string]*Exam
	attempts map[string][]AttemptRecord
}

func NewMemStore() *MemStore {
	return &MemStore{
		exams:    make(map[string]*Exam),
		attempts: make(map[string][]AttemptRecord),
	}
}

func (m *MemStore) SaveExam(exam *Exam) error {
	if exam == nil || !exam.Sealed {
		return ErrNotSealed
	}
	if err := checkVersion(exam.Version); err != nil {
		return err
	}
	cp := *exam
	cp.Items = append([]Item(nil), exam.Items...)
	m.exams[exam.Version] = &cp
	return nil
}

func (m *MemStore) LoadExam(version string) (*Exam, error) {
	if err := checkVersion(version); err != nil {
		return nil, err
	}
	e, ok := m.exams[version]
	if !ok {
		return nil, ErrExamNotFound
	}
	cp := *e
	cp.Items = append([]Item(nil), e.Items...)
	return &cp, nil
}

func (m *MemStore) ListExamVersions() ([]string, error) {
	out := make([]string, 0, len(m.exams))
	for v := range m.exams {
		out = append(out, v)
	}
	sort.Strings(out)
	return out, nil
}

func (m *MemStore) SaveAttempt(rec AttemptRecord) error {
	if err := checkVersion(rec.ExamVersion); err != nil {
		return err
	}
	rec.Ordinal = len(m.attempts[rec.ExamVersion]) + 1
	m.attempts[rec.ExamVersion] = append(m.attempts[rec.ExamVersion], rec)
	return nil
}

func (m *MemStore) LoadAttempts(version string) ([]AttemptRecord, error) {
	if err := checkVersion(version); err != nil {
		return nil, err
	}
	return append([]AttemptRecord(nil), m.attempts[version]...), nil
}

// JSONFileStore is a file/JSON ExamStore. Layout (all deterministic):
//
//	<Dir>/exams/<version>.json       one sealed exam per file
//	<Dir>/attempts/<version>.jsonl   append-only attempt results
//
// Filenames are keyed by the content-hashed version; JSON is produced with
// encoding/json (map keys are sorted), so writes are byte-stable.
type JSONFileStore struct {
	Dir string
}

func NewJSONFileStore(dir string) *JSONFileStore {
	return &JSONFileStore{Dir: dir}
}

func (s *JSONFileStore) examPath(version string) string {
	return filepath.Join(s.Dir, "exams", version+".json")
}

func (s *JSONFileStore) attemptPath(version string) string {
	return filepath.Join(s.Dir, "attempts", version+".jsonl")
}

func (s *JSONFileStore) SaveExam(exam *Exam) error {
	if exam == nil || !exam.Sealed {
		return ErrNotSealed
	}
	if err := checkVersion(exam.Version); err != nil {
		return err
	}
	b, err := json.MarshalIndent(exam, "", "  ")
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStoreWrite, err)
	}
	return writeFile(s.examPath(exam.Version), b)
}

func (s *JSONFileStore) LoadExam(version string) (*Exam, error) {
	if err := checkVersion(version); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(s.examPath(version))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrExamNotFound
		}
		return nil, fmt.Errorf("%w: %v", ErrStoreWrite, err)
	}
	var e Exam
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStoreWrite, err)
	}
	return &e, nil
}

func (s *JSONFileStore) ListExamVersions() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.Dir, "exams"))
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, fmt.Errorf("%w: %v", ErrStoreWrite, err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		out = append(out, strings.TrimSuffix(e.Name(), ".json"))
	}
	sort.Strings(out)
	return out, nil
}

func (s *JSONFileStore) SaveAttempt(rec AttemptRecord) error {
	if err := checkVersion(rec.ExamVersion); err != nil {
		return err
	}
	path := s.attemptPath(rec.ExamVersion)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreWrite, err)
	}
	existing, err := s.LoadAttempts(rec.ExamVersion)
	if err != nil {
		return err
	}
	rec.Ordinal = len(existing) + 1
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStoreWrite, err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStoreWrite, err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreWrite, err)
	}
	return nil
}

func (s *JSONFileStore) LoadAttempts(version string) ([]AttemptRecord, error) {
	if err := checkVersion(version); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(s.attemptPath(version))
	if err != nil {
		if os.IsNotExist(err) {
			return []AttemptRecord{}, nil
		}
		return nil, fmt.Errorf("%w: %v", ErrStoreWrite, err)
	}
	out := []AttemptRecord{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec AttemptRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrStoreWrite, err)
		}
		out = append(out, rec)
	}
	return out, nil
}
