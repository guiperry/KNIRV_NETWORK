package heartexam

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var ErrAuditWrite = errors.New("heartexam: promotion audit write failed")

// AuditEvent is one append-only record in the promotion audit trail
// (§3.6.7 "Demotion is automatic and logged"; §3.6.5 "a promotion attempt
// uses a new exam version"). Seq is assigned by the trail (deterministic,
// no wall clock). Evidence is the canonical GradeReport hash, when present.
type AuditEvent struct {
	Seq         int             `json:"seq"`
	Stage       Stage           `json:"stage"`
	Kind        string          `json:"kind"`
	FromState   State           `json:"from_state,omitempty"`
	ToState     State           `json:"to_state,omitempty"`
	ExamVersion string          `json:"exam_version,omitempty"`
	Trigger     DemotionTrigger `json:"trigger,omitempty"`
	Evidence    string          `json:"evidence,omitempty"`
	Reason      string          `json:"reason,omitempty"`
}

// AuditTrail is the append-only promotion/demotion audit trail behind an
// interface. Implementations are deterministic and never invent events.
type AuditTrail interface {
	Append(ev AuditEvent) error
	Events() ([]AuditEvent, error)
}

// MemoryAuditTrail is an in-memory, deterministic AuditTrail for tests.
type MemoryAuditTrail struct {
	events []AuditEvent
}

func NewMemoryAuditTrail() *MemoryAuditTrail {
	return &MemoryAuditTrail{}
}

func (m *MemoryAuditTrail) Append(ev AuditEvent) error {
	ev.Seq = len(m.events) + 1
	m.events = append(m.events, ev)
	return nil
}

func (m *MemoryAuditTrail) Events() ([]AuditEvent, error) {
	return append([]AuditEvent(nil), m.events...), nil
}

// JSONLAuditTrail is an append-only JSONL file audit trail.
type JSONLAuditTrail struct {
	Path string
}

func NewJSONLAuditTrail(path string) *JSONLAuditTrail {
	return &JSONLAuditTrail{Path: path}
}

func (j *JSONLAuditTrail) Append(ev AuditEvent) error {
	if err := os.MkdirAll(filepath.Dir(j.Path), 0o755); err != nil {
		return fmt.Errorf("%w: %v", ErrAuditWrite, err)
	}
	existing, err := j.Events()
	if err != nil {
		return err
	}
	ev.Seq = len(existing) + 1
	line, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrAuditWrite, err)
	}
	f, err := os.OpenFile(j.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrAuditWrite, err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("%w: %v", ErrAuditWrite, err)
	}
	return nil
}

func (j *JSONLAuditTrail) Events() ([]AuditEvent, error) {
	b, err := os.ReadFile(j.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return []AuditEvent{}, nil
		}
		return nil, fmt.Errorf("%w: %v", ErrAuditWrite, err)
	}
	out := []AuditEvent{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var ev AuditEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrAuditWrite, err)
		}
		out = append(out, ev)
	}
	return out, nil
}
