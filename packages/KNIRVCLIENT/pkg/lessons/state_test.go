package lessons

import (
	"errors"
	"testing"
)

// T-953 (PM3.4): verification states. Tests come first. Each legal move must
// audit itself; each illegal move must be refused with the state unchanged.

func TestBronzeToSilverOnAutomaticChecks(t *testing.T) {
	to, tr, err := Apply(StateBronze, EventAutoChecksPassed, false, "checks ok")
	if err != nil {
		t.Fatalf("bronze->silver refused: %v", err)
	}
	if to != StateSilver {
		t.Fatalf("to = %s, want silver", to)
	}
	if tr.From != StateBronze || tr.To != StateSilver || tr.Event != EventAutoChecksPassed || tr.Reason != "checks ok" {
		t.Fatalf("audit record = %+v", tr)
	}
}

func TestSilverToGoldNeedsVerifiedOwnerConfirmation(t *testing.T) {
	if _, _, err := Apply(StateSilver, EventOwnerConfirmed, false, "chat said yes"); !errors.Is(err, ErrUnverifiedOwnerAct) {
		t.Fatalf("unverified confirmation: err = %v, want ErrUnverifiedOwnerAct", err)
	}
	to, tr, err := Apply(StateSilver, EventOwnerConfirmed, true, "signed by owner")
	if err != nil {
		t.Fatalf("verified silver->gold refused: %v", err)
	}
	if to != StateGold || tr.From != StateSilver || tr.To != StateGold {
		t.Fatalf("to = %s, audit = %+v, want gold", to, tr)
	}
}

func TestIllegalMovesRefusedAndStateUnchanged(t *testing.T) {
	cases := []struct {
		name     string
		from     State
		ev       Event
		verified bool
	}{
		{"bronze to gold by owner", StateBronze, EventOwnerConfirmed, true},
		{"bronze confirmation unverified", StateBronze, EventOwnerConfirmed, false},
		{"silver re-run of checks", StateSilver, EventAutoChecksPassed, false},
		{"gold by automatic checks", StateGold, EventAutoChecksPassed, false},
		{"excluded by automatic checks", StateExcluded, EventAutoChecksPassed, false},
		{"excluded by failed check again", StateExcluded, EventCheckFailed, false},
		{"excluded by owner reject again", StateExcluded, EventOwnerRejected, false},
		{"excluded to gold by owner", StateExcluded, EventOwnerConfirmed, true},
		{"unknown state", State("bogus"), EventAutoChecksPassed, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			to, _, err := Apply(tc.from, tc.ev, tc.verified, "reason")
			if !errors.Is(err, ErrIllegalTransition) {
				t.Fatalf("err = %v, want ErrIllegalTransition", err)
			}
			if to != tc.from {
				t.Fatalf("state changed to %s on refused move", to)
			}
		})
	}
}

func TestFailedCheckOrRejectExcludesFromAnyLiveState(t *testing.T) {
	for _, from := range []State{StateBronze, StateSilver, StateGold} {
		for _, ev := range []Event{EventCheckFailed, EventOwnerRejected} {
			to, tr, err := Apply(from, ev, false, "failed")
			if err != nil {
				t.Fatalf("%s on %s refused: %v", ev, from, err)
			}
			if to != StateExcluded || tr.To != StateExcluded || tr.Reason != "failed" {
				t.Fatalf("%s on %s: to = %s, audit = %+v", ev, from, to, tr)
			}
		}
	}
}

func TestExcludeRequiresReason(t *testing.T) {
	to, _, err := Apply(StateBronze, EventCheckFailed, false, "   ")
	if !errors.Is(err, ErrReasonRequired) {
		t.Fatalf("err = %v, want ErrReasonRequired", err)
	}
	if to != StateBronze {
		t.Fatalf("state changed to %s without a reason", to)
	}
}

func TestExcludedReturnsOnlyByOwnerAct(t *testing.T) {
	if _, _, err := Apply(StateExcluded, EventOwnerReinstated, false, "by chat"); !errors.Is(err, ErrUnverifiedOwnerAct) {
		t.Fatalf("unverified reinstate: err = %v, want ErrUnverifiedOwnerAct", err)
	}
	if _, _, err := Apply(StateSilver, EventOwnerReinstated, true, "not excluded"); !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("reinstate from silver: err = %v, want ErrIllegalTransition", err)
	}
	to, tr, err := Apply(StateExcluded, EventOwnerReinstated, true, "owner reinstated")
	if err != nil {
		t.Fatalf("verified reinstate refused: %v", err)
	}
	if to != StateBronze || tr.From != StateExcluded {
		t.Fatalf("to = %s, audit = %+v, want bronze", to, tr)
	}
	// A reinstated lesson is bronze again: it must pass the automatic checks
	// before it can reach silver, and it cannot skip to gold.
	if _, _, err := Apply(to, EventOwnerConfirmed, true, "skip"); !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("bronze skip to gold: err = %v, want ErrIllegalTransition", err)
	}
}

func TestDatasetEligibility(t *testing.T) {
	cases := []struct {
		state     State
		inDataset bool
		mayGrade  bool
	}{
		{StateBronze, false, false},
		{StateSilver, true, false},
		{StateGold, true, true},
		{StateExcluded, false, false},
	}
	for _, tc := range cases {
		if got := tc.state.InDataset(); got != tc.inDataset {
			t.Fatalf("%s.InDataset() = %v, want %v", tc.state, got, tc.inDataset)
		}
		if got := tc.state.MayGrade(); got != tc.mayGrade {
			t.Fatalf("%s.MayGrade() = %v, want %v", tc.state, got, tc.mayGrade)
		}
	}
}
