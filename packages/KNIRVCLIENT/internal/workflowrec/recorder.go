// Package workflowrec records client workflows with explicit consent.
//
// Nothing is recorded without an explicit Start carrying a granted consent for
// ConsentScope. Every event is redacted before it is kept. Recordings stay
// local, are pending review after Stop, and can be exported only once approved.
package workflowrec

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// ConsentScope is the only consent scope that allows recording.
const ConsentScope = "workflow-recording"

var (
	ErrNoConsent        = errors.New("workflowrec: recording requires granted consent for scope " + ConsentScope)
	ErrNotRecording     = errors.New("workflowrec: no active recording")
	ErrAlreadyRecording = errors.New("workflowrec: a recording is already active")
	ErrNotReviewed      = errors.New("workflowrec: recording must be approved in review before export")
	ErrNotPending       = errors.New("workflowrec: recording is not pending review")
	ErrBadID            = errors.New("workflowrec: invalid recording id")

	idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// Consent is the user's explicit decision for a scope.
type Consent struct {
	Scope     string
	Granted   bool
	GrantedAt time.Time
}

// Event is one redacted step of a workflow.
type Event struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	Text string    `json:"text"`
}

// Status is the review state of a stored recording.
type Status string

const (
	StatusPendingReview Status = "pending_review"
	StatusApproved      Status = "approved"
	StatusRejected      Status = "rejected"
)

// Recording is the stored form of one session.
type Recording struct {
	ID               string    `json:"id"`
	Label            string    `json:"label"`
	ConsentGrantedAt time.Time `json:"consent_granted_at"`
	StartedAt        time.Time `json:"started_at"`
	StoppedAt        time.Time `json:"stopped_at"`
	Status           Status    `json:"status"`
	Redactions       int       `json:"redactions"`
	Events           []Event   `json:"events"`
}

// Recorder holds at most one active recording and stores finished ones in dir.
type Recorder struct {
	mu       sync.Mutex
	dir      string
	redactor *Redactor
	active   *Recording
	now      func() time.Time
}

// NewRecorder creates a recorder that stores recordings under dir (mode 0700).
// A nil redactor selects the default rules.
func NewRecorder(dir string, redactor *Redactor) (*Recorder, error) {
	if redactor == nil {
		redactor = NewRedactor()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Recorder{dir: dir, redactor: redactor, now: time.Now}, nil
}

// Active reports whether a recording is in progress.
func (r *Recorder) Active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active != nil
}

// Start begins a recording. It fails unless consent is granted for ConsentScope.
// The label is redacted before it is kept, like every other field.
func (r *Recorder) Start(consent Consent, label string) (string, error) {
	if !consent.Granted || consent.Scope != ConsentScope {
		return "", ErrNoConsent
	}
	id, err := newID()
	if err != nil {
		return "", err
	}
	cleanLabel, n := r.redactor.Redact(label)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != nil {
		return "", ErrAlreadyRecording
	}
	r.active = &Recording{
		ID:               id,
		Label:            cleanLabel,
		ConsentGrantedAt: consent.GrantedAt,
		StartedAt:        r.now(),
		Status:           StatusPendingReview,
		Redactions:       n,
		Events:           []Event{},
	}
	return id, nil
}

// Record appends one event to the active recording after redaction.
// The kind and the text are both redacted; the raw values are never stored.
func (r *Recorder) Record(kind, text string) error {
	cleanKind, kn := r.redactor.Redact(kind)
	cleanText, tn := r.redactor.Redact(text)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active == nil {
		return ErrNotRecording
	}
	r.active.Redactions += kn + tn
	r.active.Events = append(r.active.Events, Event{At: r.now(), Kind: cleanKind, Text: cleanText})
	return nil
}

// Stop ends the active recording and stores it as pending review.
// If the write fails, the recording stays active so it can be stopped again.
func (r *Recorder) Stop() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active == nil {
		return "", ErrNotRecording
	}
	rec := r.active
	rec.StoppedAt = r.now()
	if err := r.save(rec); err != nil {
		rec.StoppedAt = time.Time{}
		return "", err
	}
	r.active = nil
	return rec.ID, nil
}

func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (r *Recorder) path(id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", ErrBadID
	}
	return filepath.Join(r.dir, id+".json"), nil
}

// save writes the recording atomically with owner-only permissions.
func (r *Recorder) save(rec *Recording) error {
	p, err := r.path(rec.ID)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
