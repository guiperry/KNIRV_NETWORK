// Package workflowrec records client workflows with explicit consent.
//
// Nothing is recorded without an explicit Start carrying a granted consent for
// ConsentScope. Private windows, password fields and excluded apps are dropped
// before any text is kept, and every other event is redacted before it is kept.
// Recordings are encrypted at rest, stay local, are pending review after Stop,
// and can be exported only once approved.
//
// The store key comes from a KeyProvider and is never written into the
// recordings directory, so a copied folder alone cannot be decrypted (T-1013).
// A recorder without a key refuses to write.
package workflowrec

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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
	ErrPaused           = errors.New("workflowrec: capture is paused")
	ErrCapExceeded      = errors.New("workflowrec: recording size cap reached")

	idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

const (
	defaultMaxEvents = 5000
	defaultMaxBytes  = 1 << 20
	defaultRetention = 30 * 24 * time.Hour
	recordingFileExt = ".json"
)

// Consent is the user's explicit decision for a scope.
type Consent struct {
	Scope     string
	Granted   bool
	GrantedAt time.Time
}

// Event is one redacted step of a workflow. Kind carries the record slot:
// observation, intent, action, decision, outcome or correction.
type Event struct {
	At       time.Time `json:"at"`
	Kind     string    `json:"kind"`
	Text     string    `json:"text"`
	Source   string    `json:"source,omitempty"`
	CortexID string    `json:"cortex_id,omitempty"`
}

// Status is the review state of a stored recording.
type Status string

const (
	StatusPendingReview Status = "pending_review"
	StatusApproved      Status = "approved"
	StatusRejected      Status = "rejected"
)

// Recording is the stored form of one session. ID is the session id.
type Recording struct {
	ID               string    `json:"id"`
	Label            string    `json:"label"`
	ConsentGrantedAt time.Time `json:"consent_granted_at"`
	StartedAt        time.Time `json:"started_at"`
	StoppedAt        time.Time `json:"stopped_at"`
	Status           Status    `json:"status"`
	Redactions       int       `json:"redactions"`
	Dropped          int       `json:"dropped"`
	Events           []Event   `json:"events"`
}

// Recorder holds at most one active recording and stores finished ones in dir.
type Recorder struct {
	mu          sync.Mutex
	dir         string
	redactor    *Redactor
	active      *Recording
	activeBytes int
	now         func() time.Time

	paused    bool
	excluded  map[string]bool
	maxEvents int
	maxBytes  int
	retention time.Duration
	removers  []func(id string) error
	keys      KeyProvider
}

// NewRecorder creates a recorder that stores recordings under dir (mode 0700)
// with the default per-user profile key. A nil redactor selects the default
// rules. Nothing is written until a recording is saved, so a refused Start
// leaves the directory untouched.
func NewRecorder(dir string, redactor *Redactor) (*Recorder, error) {
	p, err := DefaultProfileKeyPath()
	if err != nil {
		return nil, err
	}
	return NewRecorderWithKeys(dir, redactor, NewProfileKeyProvider(p))
}

// NewRecorderWithKeys is NewRecorder with an explicit key provider. A nil
// provider fails closed. A profile key file inside dir is refused.
func NewRecorderWithKeys(dir string, redactor *Redactor, keys KeyProvider) (*Recorder, error) {
	if keys == nil {
		return nil, ErrKeyUnavailable
	}
	if pk, ok := keys.(*ProfileKeyProvider); ok && insideDir(dir, pk.path) {
		return nil, errors.New("workflowrec: profile key must live outside the recordings directory")
	}
	if redactor == nil {
		redactor = NewRedactor()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Recorder{
		dir:       dir,
		redactor:  redactor,
		now:       time.Now,
		maxEvents: defaultMaxEvents,
		maxBytes:  defaultMaxBytes,
		retention: defaultRetention,
		excluded:  map[string]bool{},
		keys:      keys,
	}, nil
}

// Active reports whether a recording is in progress.
func (r *Recorder) Active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active != nil
}

// Start begins a recording. It fails unless consent is granted for ConsentScope
// and capture is not paused. The label is redacted before it is kept.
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
	if r.paused {
		return "", ErrPaused
	}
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
	r.activeBytes = 0
	return id, nil
}

// Context describes where an observation came from. Private windows, password
// fields and excluded apps are dropped before their text is looked at.
type Context struct {
	App           string
	Source        string
	CortexID      string
	Private       bool
	PasswordField bool
}

// Observe appends one event to the active recording. Dropped observations
// (paused, private window, password field, excluded app) return nil and are
// counted in Dropped, so the caller cannot learn what was excluded. Kind, text,
// source and cortex id are redacted before they are kept. Over the event or byte
// cap it returns ErrCapExceeded.
func (r *Recorder) Observe(ctx Context, kind, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active == nil {
		return ErrNotRecording
	}
	if r.paused || ctx.Private || ctx.PasswordField || r.isExcluded(ctx.App) {
		r.active.Dropped++
		return nil
	}
	cleanKind, kn := r.redactor.Redact(kind)
	cleanText, tn := r.redactor.Redact(text)
	cleanSource, sn := r.redactor.Redact(ctx.Source)
	cleanCortex, cn := r.redactor.Redact(ctx.CortexID)
	size := len(cleanKind) + len(cleanText) + len(cleanSource) + len(cleanCortex)
	if len(r.active.Events) >= r.maxEvents || r.activeBytes+size > r.maxBytes {
		return ErrCapExceeded
	}
	r.active.Redactions += kn + tn + sn + cn
	r.activeBytes += size
	r.active.Events = append(r.active.Events, Event{
		At:       r.now(),
		Kind:     cleanKind,
		Text:     cleanText,
		Source:   cleanSource,
		CortexID: cleanCortex,
	})
	return nil
}

// Pause stops capture. Observations are dropped and Start is refused until
// Resume. The tray should show Paused().
func (r *Recorder) Pause() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paused = true
}

// Resume lets capture run again.
func (r *Recorder) Resume() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paused = false
}

// Paused reports whether capture is paused.
func (r *Recorder) Paused() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paused
}

// SetExcludedApps replaces the apps whose windows are never captured. Matching
// is case-insensitive on the app name.
func (r *Recorder) SetExcludedApps(apps ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.excluded = map[string]bool{}
	for _, a := range apps {
		if a = normalizeApp(a); a != "" {
			r.excluded[a] = true
		}
	}
}

// isExcluded must be called with r.mu held.
func (r *Recorder) isExcluded(app string) bool {
	a := normalizeApp(app)
	return a != "" && r.excluded[a]
}

func normalizeApp(app string) string {
	return strings.ToLower(strings.TrimSpace(app))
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
	r.activeBytes = 0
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
	return filepath.Join(r.dir, id+recordingFileExt), nil
}

// save encrypts the recording and writes it atomically with owner-only
// permissions.
func (r *Recorder) save(rec *Recording) error {
	p, err := r.path(rec.ID)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	key, err := r.storeKey(true)
	if err != nil {
		return err
	}
	sealed, err := seal(key, data)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, sealed, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
