package wiring

import (
	"errors"
	"math"
	"time"

	"knirv-server/internal/cortex/connection"
	"knirv-server/internal/proctor"
)

var ErrNoConnections = errors.New("wiring: a connection service is required")

// ProctorFacts implements proctor.Facts from the VERIFIED Connection in the store
// (Q508 X1): the Resources, Actions, cap and expiry come from what Bind persisted
// after the grant verified, never from a request. An unknown, disconnected or
// expired Connection, or an unreadable store, gives ok=false (fail closed).
type ProctorFacts struct {
	conns *connection.Service
	now   func() time.Time
}

var _ proctor.Facts = (*ProctorFacts)(nil)

// NewProctorFacts reads from conns. now defaults to time.Now.
func NewProctorFacts(conns *connection.Service, now func() time.Time) (*ProctorFacts, error) {
	if conns == nil {
		return nil, ErrNoConnections
	}
	if now == nil {
		now = time.Now
	}
	return &ProctorFacts{conns: conns, now: now}, nil
}

// GrantRefFor implements proctor.Facts.
func (f *ProctorFacts) GrantRefFor(connectionID string) (proctor.GrantRef, bool) {
	c, ok, err := f.conns.Lookup(connectionID)
	if err != nil || !ok || c.Status != connection.StatusActive {
		return proctor.GrantRef{}, false
	}
	exp := c.GrantExpiresAtUnix
	if exp == 0 || exp > math.MaxInt64 {
		return proctor.GrantRef{}, false
	}
	now := f.now().Unix()
	if now < 0 || exp <= uint64(now) {
		return proctor.GrantRef{}, false
	}
	g := proctor.GrantRef{
		GrantID:      c.GrantID,
		ConnectionID: c.ConnectionID,
		ProctorID:    c.Proctor.ProctorID,
		CortexID:     c.CortexID,
		StemID:       c.StemID,
		HoldID:       c.HoldID,
		ExpiresAt:    time.Unix(int64(exp), 0),
		Resources:    append([]string(nil), c.Resources...),
		Actions:      append([]string(nil), c.Actions...),
	}
	if c.SpendingCapNRN != nil {
		capNRN := *c.SpendingCapNRN
		g.CapNRN = &capNRN
	}
	return g, true
}
