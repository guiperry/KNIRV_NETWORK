package mining

// Regression tests for tla/FINDINGS.md M8 (phase 2): the skill-proposal
// lifecycle guards.

import (
	"strings"
	"testing"

	"KNIRVCHAIN/internal/graph"
	pb "KNIRVCHAIN/internal/protocol/proto"
	"KNIRVCHAIN/internal/types"
)

func lifecycleProposal(errorNodeID string, status MiningStatus) *MiningProposal {
	return &MiningProposal{ErrorNodeID: errorNodeID, MinerAddress: "m8-miner",
		LoRAAdapter:     &types.LoRAAdapterPointer{AdapterID: "m8-adapter", Rank: 8, Alpha: 0.5},
		ProposedSkillID: "m8-skill", Status: status}
}

// A proposal that is not in the Proposed state is never (re)validated.
func TestPhase2ValidateSkillProposalRequiresProposed(t *testing.T) {
	sm, ns, _ := gateMiner(t)
	if err := ns.StoreErrorNode(&pb.ErrorNode{Id: "m8-open", Status: graph.ErrorNodeStatusOpen}); err != nil {
		t.Fatal(err)
	}
	for _, st := range []MiningStatus{MiningStatusValidated, MiningStatusRejected, MiningStatusValidating, ""} {
		p := lifecycleProposal("m8-open", st)
		skill, err := sm.ValidateSkillProposal(p)
		if err == nil || skill != nil || !strings.Contains(err.Error(), `not "proposed"`) {
			t.Fatalf("status %q: skill=%v err=%v, want refusal", st, skill, err)
		}
		if p.Status != st {
			t.Fatalf("status %q was changed to %q by a refused validation", st, p.Status)
		}
	}
}

// A Proposed proposal is refused once its error node left the eligible states
// (e.g. another skill resolved it meanwhile).
func TestPhase2ValidateSkillProposalRequiresEligibleError(t *testing.T) {
	sm, ns, _ := gateMiner(t)
	for _, st := range []string{graph.ErrorNodeStatusResolved, graph.ErrorNodeStatusValidated, graph.ErrorNodeStatusRejected} {
		id := "m8-" + st
		if err := ns.StoreErrorNode(&pb.ErrorNode{Id: id, Status: st}); err != nil {
			t.Fatal(err)
		}
		p := lifecycleProposal(id, MiningStatusProposed)
		skill, err := sm.ValidateSkillProposal(p)
		if err == nil || skill != nil || !strings.Contains(err.Error(), "no longer available for mining") {
			t.Fatalf("error status %s: skill=%v err=%v, want refusal", st, skill, err)
		}
		if p.Status != MiningStatusProposed {
			t.Fatalf("refused validation changed the proposal to %q", p.Status)
		}
	}
}
