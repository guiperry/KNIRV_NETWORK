// Package feedwire connects the Proctor to the Cortex release feed.
//
// RecordingProctor decorates a Proctor's Check: every accepted ask becomes one
// skill-call line in the release feed, and only then does the Decision leave.
// It is a decorator on purpose: internal/proctor/service.go is owner-era and
// must not be edited (design T-233 V2.2), so the wiring hands the decorator to
// the Broker-facing route instead of the inner Proctor.
//
// HARD RULE: this package must NOT be wired into any running path (Broker,
// route, launcher) until T-259 (Proctor Release) is live. Today an accepted ask
// whose append fails stays charged, and only the Proctor can release it.
package feedwire

import (
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"

	"knirv-server/internal/cortex/releasefeed"
	"knirv-server/internal/proctor"
)

// ErrRefCollision marks an accepted ask whose request ID already names a
// different ask's line in the same Cortex. The ask is refused, not recorded.
var ErrRefCollision = errors.New("feedwire: the request id is already recorded for another ask in this Cortex")

// Checker is the decision the decorator wraps. *proctor.Proctor is the real
// one; a test can substitute another.
type Checker interface {
	Check(g proctor.GrantRef, req proctor.Request, now time.Time) (proctor.Decision, error)
}

// Recorder is the feed the decorator writes to. *releasefeed.Store is the real
// one. FindRef is what makes a retried request write one line, not two.
type Recorder interface {
	Append(r releasefeed.Release) (releasefeed.Entry, error)
	FindRef(cortexID string, kind releasefeed.Kind, refID string) (releasefeed.Entry, bool)
}

// RecordingProctor records every accepted Check in the release feed.
type RecordingProctor struct {
	inner Checker
	feed  Recorder

	appendFailures atomic.Uint64
}

// NewRecordingProctor wraps inner so that every accepted ask is recorded in feed.
func NewRecordingProctor(inner Checker, feed Recorder) *RecordingProctor {
	return &RecordingProctor{inner: inner, feed: feed}
}

// AppendFailures is how many accepted asks this decorator failed to record (an
// Append error). It is the counted half of the fail-closed contract: the caller
// gets the error, and this counter can be logged or exported as a metric.
func (p *RecordingProctor) AppendFailures() uint64 { return p.appendFailures.Load() }

// sameAsk reports whether a feed line is the line of this release.
func sameAsk(e releasefeed.Entry, r releasefeed.Release) bool {
	return e.ConnectionID == r.ConnectionID && e.GrantID == r.GrantID && e.StemID == r.StemID &&
		e.ResourceID == r.ResourceID && e.AmountNRN == r.AmountNRN
}

// Check calls the inner Check and records an accepted ask.
//
//   - A refusal is returned as it is and writes no line.
//   - An accepted ask is appended as one skill-call line (ref_id = the request
//     ID, amount = the held max spend in whole NRN, "0" for a zero spend), and
//     the Decision is returned only after the append succeeds.
//   - If the append fails, Check fails closed: it returns the error and no
//     Decision, so no ticket leaves the server, but the ask stays charged. The
//     inner Proctor has already saved and recorded the commit when Append runs
//     (service.go:362-371), and its exported API (service.go:278-432) has no
//     release or rollback, so the decorator cannot return the cap to its
//     pre-call state. That gap is reported to SUP (hard line: nothing is
//     charged on an append failure); do not add a second ledger to work around it.
//   - A retried request ID finds its own line with FindRef and is not appended
//     twice. The find is only trusted when the line is this ask (the same
//     connection, grant, stem, resource and amount): the Proctor's request table
//     is per Connection while the feed's ref key is per Cortex, so two
//     Connections on one Cortex can present the same request ID. A line from
//     another ask is ErrRefCollision, failed closed with no Decision; the second
//     ask's cap is charged for the same reason (the same reported gap).
//
// Check itself holds no state and is safe for concurrent use: two racing
// retries cannot write two lines because the store refuses a duplicate ref,
// and the loser fails closed.
func (p *RecordingProctor) Check(g proctor.GrantRef, req proctor.Request, now time.Time) (proctor.Decision, error) {
	dec, err := p.inner.Check(g, req, now)
	if err != nil {
		return dec, err
	}
	rel := releasefeed.Release{
		CortexID:     dec.Ticket.CortexID,
		GrantID:      dec.Ticket.GrantID,
		StemID:       dec.Ticket.StemID,
		ConnectionID: dec.Ticket.ConnectionID,
		Kind:         releasefeed.KindSkillCall,
		ResourceID:   dec.Ticket.Resource,
		RefID:        req.RequestID,
		AmountNRN:    strconv.FormatUint(req.MaxSpendNRN, 10),
	}
	if e, ok := p.feed.FindRef(rel.CortexID, rel.Kind, rel.RefID); ok {
		if !sameAsk(e, rel) {
			return proctor.Decision{}, fmt.Errorf("%w: %s", ErrRefCollision, req.RequestID)
		}
		return dec, nil
	}
	if _, err := p.feed.Append(rel); err != nil {
		p.appendFailures.Add(1)
		return proctor.Decision{}, fmt.Errorf("feedwire: record %s: %w", req.RequestID, err)
	}
	return dec, nil
}
