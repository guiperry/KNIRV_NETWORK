package wiring

import (
	"math/big"
	"time"

	"knirv-server/internal/cortex/connection"
	"knirv-server/internal/proctor"
)

// ConnectionCommits implements proctor.CommitStore over the Connection store
// (Q508 X5): the Proctor's committed spend is kept in the Connection row
// (committed_base_units), so it survives a restart with the Connection itself. The
// stored value only grows through SaveCommitted; a write that would lower it is
// refused. The one lowering path is ReleaseCommitted (T-233 S2b), which the
// Proctor's Release uses: keyed by request id, recorded in the Connection's
// release log (the durable audit record) and logged.
type ConnectionCommits struct {
	conns *connection.Service
	logf  func(format string, args ...any)
	now   func() time.Time
}

var (
	_ proctor.CommitStore    = (*ConnectionCommits)(nil)
	_ proctor.CommitReleaser = (*ConnectionCommits)(nil)
)

// NewConnectionCommits stores into conns.
func NewConnectionCommits(conns *connection.Service) (*ConnectionCommits, error) {
	if conns == nil {
		return nil, ErrNoConnections
	}
	return &ConnectionCommits{conns: conns, now: time.Now}, nil
}

// SetAuditLog sets where one line per release is written (nil = no line; the
// Connection's release log is the durable record either way).
func (c *ConnectionCommits) SetAuditLog(logf func(format string, args ...any)) { c.logf = logf }

// LoadCommitted implements proctor.CommitStore.
func (c *ConnectionCommits) LoadCommitted(connectionID string) (*big.Int, error) {
	return c.conns.Committed(connectionID)
}

// SaveCommitted implements proctor.CommitStore.
func (c *ConnectionCommits) SaveCommitted(connectionID string, total *big.Int) error {
	return c.conns.RaiseCommitted(connectionID, total)
}

// ReleaseCommitted implements proctor.CommitReleaser: it lowers the stored
// committed spend by amount for requestID through connection.ReleaseCommitted,
// which refuses unless the result equals total (the Proctor's own new total). The
// Proctor has already refused a ticketed or unknown request. A repeat of a release
// already recorded changes nothing.
func (c *ConnectionCommits) ReleaseCommitted(connectionID, requestID string, amount, total *big.Int) error {
	rec, again, err := c.conns.ReleaseCommitted(connectionID, requestID, amount, total, c.now())
	if err != nil {
		return err
	}
	if c.logf != nil && !again {
		c.logf("cortex commits: connection %s released %s base units for request %s (committed %s -> %s)",
			connectionID, rec.AmountBaseUnits, rec.RequestID, rec.BeforeBaseUnits, rec.AfterBaseUnits)
	}
	return nil
}
