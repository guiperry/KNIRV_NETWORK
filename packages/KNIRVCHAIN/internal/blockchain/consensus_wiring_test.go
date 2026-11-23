package blockchain

import (
	"testing"
	"time"

	"KNIRVCHAIN/internal/p2p"
)

// The production path wires the P2P consensus manager through
// SetP2PConsensusManager. These tests pin that wiring and the typed-nil rule:
// a nil *p2p.P2PConsensusManager stored in the ConsensusManager interface is
// not a usable manager and must be treated as absent.

// (A) Construction wiring: setting a real manager makes it the miners' manager.
func TestConsensusWiring_SetP2PAttachesManager(t *testing.T) {
	bc := &BlockchainStruct{}
	pm := &p2p.P2PConsensusManager{}

	bc.SetP2PConsensusManager(pm)

	if bc.ConsensusManager == nil {
		t.Fatal("SetP2PConsensusManager left ConsensusManager nil; miners would run without the P2P lock")
	}
	got := usableMiningConsensus(bc.ConsensusManager)
	if got == nil {
		t.Fatal("usableMiningConsensus rejected the wired manager")
	}
	if got != MiningConsensus(pm) {
		t.Fatal("miners are not using the manager that was set")
	}
}

// (B) A nil setter argument leaves a true nil interface, not a typed nil.
func TestConsensusWiring_NilSetterLeavesTrueNil(t *testing.T) {
	bc := &BlockchainStruct{}
	bc.SetP2PConsensusManager(nil)
	if bc.ConsensusManager != nil {
		t.Fatalf("nil setter argument produced a non-nil ConsensusManager: %#v", bc.ConsensusManager)
	}
}

// (C) Typed nil is absent, both through the wiring helper and the lock helpers.
func TestConsensusWiring_TypedNilTreatedAbsent(t *testing.T) {
	var typedNil *p2p.P2PConsensusManager
	var cm MiningConsensus = typedNil
	if cm == nil {
		t.Fatal("precondition failed: a typed nil must be a non-nil interface")
	}
	if usableMiningConsensus(cm) != nil {
		t.Fatal("typed nil ConsensusManager treated as present by usableMiningConsensus")
	}

	var mc MiningConsensus = typedNil
	if consLocked(mc) {
		t.Fatal("typed nil reported a mining lock")
	}
	if consUpdateRequired(mc) {
		t.Fatal("typed nil reported update required")
	}
}

// (D) Miner with a typed nil manager keeps running (PoW and PoAu-D paths) and
// does not panic into recoverMiner.
func TestConsensusWiring_TypedNilMinerRuns(t *testing.T) {
	for _, poaud := range []bool{false, true} {
		name := "pow"
		if poaud {
			name = "hybrid"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv(internalAuthTokenEnv, "")
			bc, _ := nilCMServer(t, poaud)
			var typedNil *p2p.P2PConsensusManager
			bc.ConsensusManager = typedNil

			bc.StartMining()
			time.Sleep(1500 * time.Millisecond)
			if !minerRunning(bc) {
				t.Fatal("miner with a typed nil ConsensusManager is not running after 1.5s (panicked and exited?)")
			}
		})
	}
}
