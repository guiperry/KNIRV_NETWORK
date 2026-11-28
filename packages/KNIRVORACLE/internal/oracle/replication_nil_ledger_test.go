package oracle

import (
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/zap"
)

// A replication head needs the state ledger for its state-log size. With no
// ledger, producing a head must return an error, not dereference nil.
func TestReplicationProduceHeadWithNilLedgerReturnsError(t *testing.T) {
	o, err := NewOracle(newStartupTestConfig(t, t.TempDir()), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if o.Mode() != ModeActive || o.replication == nil || o.replication.signer == nil {
		t.Fatal("fixture must be an active oracle with a replication signer")
	}
	// Stop first so the periodic loop cannot race with the nil assignment.
	if err := o.Stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	o.ledger = nil

	s := &ReplicationSource{
		oracle:   o,
		logger:   zap.NewNop(),
		signer:   o.replication.signer,
		path:     filepath.Join(t.TempDir(), "heads.json"),
		epoch:    1,
		interval: time.Hour,
	}
	head, produced, err := s.produceHeadLocked(false)
	if err == nil {
		t.Fatal("produceHeadLocked with nil ledger returned no error; want an error")
	}
	if produced {
		t.Fatal("produceHeadLocked with nil ledger reported a produced head")
	}
	_ = head
	if len(s.heads) != 0 {
		t.Fatalf("nil ledger recorded %d head(s); want 0", len(s.heads))
	}
}
