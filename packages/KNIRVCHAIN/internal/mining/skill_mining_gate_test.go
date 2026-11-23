package mining

import (
	"strings"
	"testing"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/storage"

	"KNIRVCHAIN/internal/blockchain"
	"KNIRVCHAIN/internal/database"
	"KNIRVCHAIN/internal/graph"
	pb "KNIRVCHAIN/internal/protocol/proto"
	"KNIRVCHAIN/internal/types"
)

// gateMiner returns a SkillMiner over a real NodeStore on an in-memory LevelDB adapter.
// The blockchain is a zero-value *BlockchainStruct, not nil: an eligible proposal gets past
// the gate and then fails at the submit step, instead of panicking on a nil receiver.
func gateMiner(t *testing.T) (*SkillMiner, *graph.NodeStore, *database.LevelDBAdapter) {
	t.Helper()
	ldb, err := leveldb.Open(storage.NewMemStorage(), nil)
	if err != nil {
		t.Fatalf("open mem leveldb: %v", err)
	}
	a, err := database.NewLevelDBAdapter(ldb)
	if err != nil {
		t.Fatalf("NewLevelDBAdapter: %v", err)
	}
	t.Cleanup(func() { _ = a.Close() })
	ns := graph.NewNodeStore(a, nil)
	sm := NewSkillMiner(nil, ns, nil, &blockchain.BlockchainStruct{})
	return sm, ns, a
}

func gateSubmit(sm *SkillMiner, errorNodeID string) (*MiningProposal, error) {
	return sm.SubmitMiningProposal(errorNodeID, "gate-test-miner", &types.LoRAAdapterPointer{AdapterID: "gate-adapter", Rank: 8})
}

// Only Open and InProgress rows pass the gate. Resolved, Validated and Rejected are refused.
func TestSkillMiningGateStoredStatuses(t *testing.T) {
	cases := []struct {
		status   string
		eligible bool
	}{
		{graph.ErrorNodeStatusOpen, true},
		{graph.ErrorNodeStatusInProgress, true},
		{graph.ErrorNodeStatusResolved, false},
		{graph.ErrorNodeStatusValidated, false},
		{graph.ErrorNodeStatusRejected, false},
	}
	for _, c := range cases {
		t.Run(c.status, func(t *testing.T) {
			sm, ns, _ := gateMiner(t)
			id := "gate-" + c.status
			if err := ns.StoreErrorNode(&pb.ErrorNode{Id: id, Status: c.status}); err != nil {
				t.Fatalf("seed error node: %v", err)
			}
			proposal, err := gateSubmit(sm, id)
			if c.eligible {
				// Past the gate, the proposal reaches the submit step. Any error must come from there.
				if err != nil && !strings.Contains(err.Error(), "failed to submit mining proposal transaction") {
					t.Fatalf("eligible status %s stopped before the submit step: %v", c.status, err)
				}
				return
			}
			if err == nil || proposal != nil {
				t.Fatalf("status %s passed the gate: proposal=%v err=%v", c.status, proposal, err)
			}
			if !strings.Contains(err.Error(), "error node is not available for mining") {
				t.Fatalf("status %s refused with the wrong error: %v", c.status, err)
			}
		})
	}
}

// A row stored without a status is decoded as Open by GetErrorNode. The gate reads the raw
// status, so the row must still be refused.
func TestSkillMiningGateRefusesUnmigratedEmptyStatus(t *testing.T) {
	sm, _, a := gateMiner(t)
	// Key prefix matches errorNodeKeyPrefix in internal/graph/error_node_store.go.
	if err := a.Put([]byte("error_node:gate-unmigrated"), []byte(`{"id":"gate-unmigrated"}`)); err != nil {
		t.Fatalf("seed raw row: %v", err)
	}
	proposal, err := gateSubmit(sm, "gate-unmigrated")
	if err == nil || proposal != nil {
		t.Fatalf("unmigrated empty-status row passed the gate: proposal=%v err=%v", proposal, err)
	}
	if !strings.Contains(err.Error(), "error node is not available for mining (status: )") {
		t.Fatalf("unmigrated row refused with the wrong error: %v", err)
	}
}

// Rows that do not decode strictly are an error before the gate, never an eligible proposal.
func TestSkillMiningGateMalformedRowsError(t *testing.T) {
	cases := map[string]string{
		"gate-bogus-status": `{"id":"gate-bogus-status","status":"Bogus"}`,
		"gate-lowercase":    `{"id":"gate-lowercase","status":"open"}`,
		"gate-malformed":    `{not json`,
	}
	for id, raw := range cases {
		t.Run(id, func(t *testing.T) {
			sm, _, a := gateMiner(t)
			if err := a.Put([]byte("error_node:"+id), []byte(raw)); err != nil {
				t.Fatalf("seed raw row: %v", err)
			}
			proposal, err := gateSubmit(sm, id)
			if err == nil || proposal != nil {
				t.Fatalf("malformed row %s was accepted: proposal=%v err=%v", id, proposal, err)
			}
			if !strings.Contains(err.Error(), "error node not found") {
				t.Fatalf("malformed row %s refused with the wrong error: %v", id, err)
			}
		})
	}
}
