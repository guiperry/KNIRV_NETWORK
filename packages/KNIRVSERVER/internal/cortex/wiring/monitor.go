package wiring

import (
	"errors"
	"sync"

	"knirv-server/internal/cortex/connection"
)

var ErrNoReleaser = errors.New("wiring: a releaser to watch is required")

// ReleaseStatus is the operator signal for hold releases (Q508): how many holds
// failed to close and are still pending, how many failures happened, and the last
// error text (already scrubbed by the releaser). There is no sweeper: a pending
// hold is retried only when Disconnect is called for its Connection again.
type ReleaseStatus struct {
	PendingHolds  int    `json:"pending_holds"`
	FailuresTotal uint64 `json:"failures_total"`
	LastError     string `json:"last_error,omitempty"`
}

// ReleaseMonitor wraps a releaser and records its failures: one log line per new
// failing connection+hold, a counter, and a status snapshot. It starts no goroutine
// and adds no retry.
type ReleaseMonitor struct {
	inner connection.AllowanceReleaser
	logf  func(format string, args ...any)

	mu       sync.Mutex
	pending  map[string]struct{}
	failures uint64
	lastErr  string
}

var (
	_ connection.AllowanceReleaser = (*ReleaseMonitor)(nil)
	_ connection.HoldReleaser      = (*ReleaseMonitor)(nil)
)

// NewReleaseMonitor watches inner. logf may be nil (no log line).
func NewReleaseMonitor(inner connection.AllowanceReleaser, logf func(format string, args ...any)) (*ReleaseMonitor, error) {
	if inner == nil {
		return nil, ErrNoReleaser
	}
	return &ReleaseMonitor{inner: inner, logf: logf, pending: map[string]struct{}{}}, nil
}

const maxLastError = 300

// ReleaseAllowance implements connection.AllowanceReleaser.
func (m *ReleaseMonitor) ReleaseAllowance(connectionID string) error {
	return m.record(connectionID, "", m.inner.ReleaseAllowance(connectionID))
}

// ReleaseHold implements connection.HoldReleaser. When the wrapped releaser cannot
// name a hold it falls back to its ReleaseAllowance.
func (m *ReleaseMonitor) ReleaseHold(connectionID, holdID string) error {
	if hr, ok := m.inner.(connection.HoldReleaser); ok {
		return m.record(connectionID, holdID, hr.ReleaseHold(connectionID, holdID))
	}
	return m.record(connectionID, holdID, m.inner.ReleaseAllowance(connectionID))
}

func (m *ReleaseMonitor) record(connectionID, holdID string, err error) error {
	key := connectionID + "\x00" + holdID
	m.mu.Lock()
	if err == nil {
		delete(m.pending, key)
		m.mu.Unlock()
		return nil
	}
	m.failures++
	msg := err.Error()
	if len(msg) > maxLastError {
		msg = msg[:maxLastError]
	}
	m.lastErr = msg
	_, known := m.pending[key]
	m.pending[key] = struct{}{}
	m.mu.Unlock()
	if !known && m.logf != nil {
		m.logf("hold release pending: connection %s hold %q: %s", connectionID, holdID, msg)
	}
	return err
}

// Status returns the current operator signal.
func (m *ReleaseMonitor) Status() ReleaseStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return ReleaseStatus{PendingHolds: len(m.pending), FailuresTotal: m.failures, LastError: m.lastErr}
}
