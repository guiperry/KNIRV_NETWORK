package computeruse

import (
	"bytes"
	"encoding/json"
	"os"
	"sync"
	"time"
)

// Event kinds recorded in the audit log.
const (
	EventRefused  = "refused"
	EventStart    = "start"
	EventDone     = "done"
	EventError    = "error"
	EventStop     = "stop"
	EventRevoke   = "revoke"
	EventLocalOff = "local_off"
	EventLocalOn  = "local_on"
)

// EventHotkeyChange records a Stop chord change: applied, rejected, or rolled
// back. Reason holds the old and new chord text only.
const EventHotkeyChange = "hotkey_change"

// Event is one audit record. It never holds payload bytes, only identifiers,
// risk class and a short reason.
type Event struct {
	Time      time.Time `json:"time"`
	Kind      string    `json:"kind"`
	RequestID string    `json:"request_id,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	Requester string    `json:"requester,omitempty"`
	App       string    `json:"app,omitempty"`
	Action    string    `json:"action,omitempty"`
	Risk      Risk      `json:"risk,omitempty"`
	Reason    string    `json:"reason,omitempty"`
}

// AuditSink receives every event. Record must not block for long.
type AuditSink interface {
	Record(e Event)
}

// NopAudit discards events. Tests and embedders without a log use it.
type NopAudit struct{}

// Record discards e.
func (NopAudit) Record(Event) {}

// FileAudit appends JSON lines to a file created with mode 0600.
type FileAudit struct {
	mu   sync.Mutex
	path string
}

// NewFileAudit returns a sink that appends to path.
func NewFileAudit(path string) *FileAudit { return &FileAudit{path: path} }

// Path returns the file this sink appends to. The audit viewer reads it back
// (AuditPath adapter, T-1014).
func (f *FileAudit) Path() string { return f.path }

// Record appends one JSON line. Write errors are dropped so the audit path can
// never change an authorization decision.
func (f *FileAudit) Record(e Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fh, err := os.OpenFile(f.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer fh.Close()
	// SetEscapeHTML(false): keep "->" literal in the audit reason, not "-\u003e".
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(e); err != nil {
		return
	}
	_, _ = fh.Write(buf.Bytes())
}
