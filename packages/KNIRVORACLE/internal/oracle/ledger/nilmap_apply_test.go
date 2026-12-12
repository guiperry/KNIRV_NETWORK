package ledger

import (
	"encoding/json"
	"testing"
)

// roundTrip decodes a state from its own JSON, the way a mirror, a snapshot or an
// old follower copy produced it. The omitempty maps (Bonds, SpendHolds, Starters)
// come back nil when they were empty.
func roundTrip(t *testing.T, s *State) *State {
	t.Helper()
	body, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("encode state: %v", err)
	}
	var out State
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	return &out
}

func fundedState() *State {
	s := NewState()
	s.Balances["owner"] = "1000"
	s.TotalSupply = "1000"
	return s
}

// applyNoPanic applies one record and turns a panic into a test failure, so a
// regression names this test instead of killing the whole test binary.
func applyNoPanic(t *testing.T, s *State, kind string, payload any) (err error) {
	t.Helper()
	body, mErr := json.Marshal(payload)
	if mErr != nil {
		t.Fatalf("marshal %s: %v", kind, mErr)
	}
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("Apply(%s) on a JSON-decoded state panicked: %v", kind, p)
		}
	}()
	return Apply(s, Record{Kind: kind, Payload: body})
}

// TestApplyFirstHoldOntoRoundTrippedState is the T-197 standby crash: the first
// bond hold, spend hold or starter allowance replayed onto a JSON-decoded state
// wrote into a nil map and panicked.
func TestApplyFirstHoldOntoRoundTrippedState(t *testing.T) {
	t.Run("bond_hold", func(t *testing.T) {
		s := roundTrip(t, fundedState())
		if s.Bonds != nil {
			t.Fatalf("precondition: decoded Bonds should be nil, got %v", s.Bonds)
		}
		if err := applyNoPanic(t, s, KindBondHold, BondHold{
			HoldID: "b1", Operator: "op", Amount: "10", EscrowAddr: "esc", Status: BondStatusPending,
		}); err != nil {
			t.Fatalf("bond hold: %v", err)
		}
		if got := s.Bonds["b1"]; got.HoldID != "b1" || got.Status != BondStatusPending {
			t.Fatalf("bond = %+v, want pending b1", got)
		}
	})
	t.Run("spend_hold", func(t *testing.T) {
		s := roundTrip(t, fundedState())
		if s.SpendHolds != nil {
			t.Fatalf("precondition: decoded SpendHolds should be nil, got %v", s.SpendHolds)
		}
		if err := applyNoPanic(t, s, KindSpendHold, SpendHold{
			HoldID: "h1", ConnectionID: "c1", Operator: "op", Cap: "100", EscrowAddr: "esc", Status: SpendStatusPending,
		}); err != nil {
			t.Fatalf("spend hold: %v", err)
		}
		if got := s.SpendHolds["h1"]; got.HoldID != "h1" || got.Cap != "100" {
			t.Fatalf("spend hold = %+v, want h1 cap 100", got)
		}
	})
	t.Run("starter_allowance", func(t *testing.T) {
		s := roundTrip(t, fundedState())
		if s.Starters != nil {
			t.Fatalf("precondition: decoded Starters should be nil, got %v", s.Starters)
		}
		if err := applyNoPanic(t, s, KindStarterAllowance, StarterAllowance{
			Developer: "dev-1", Funder: "owner", AllowanceAddr: "allow-1", Amount: "5",
		}); err != nil {
			t.Fatalf("starter allowance: %v", err)
		}
		if _, ok := s.Starters["dev-1"]; !ok {
			t.Fatalf("developer not marked as seeded")
		}
	})
}

// TestLazyMapInitKeepsStateRoot: filling the nil optional maps must not move the
// state root, for an empty and a non-empty state.
func TestLazyMapInitKeepsStateRoot(t *testing.T) {
	nonEmpty := fundedState()
	nonEmpty.Nonces["owner"] = 3
	nonEmpty.Registered["owner"] = true
	for name, src := range map[string]*State{"empty": NewState(), "non_empty": nonEmpty} {
		t.Run(name, func(t *testing.T) {
			want, err := StateRoot(src)
			if err != nil {
				t.Fatal(err)
			}
			decoded := roundTrip(t, src)
			if got, _ := StateRoot(decoded); got != want {
				t.Fatalf("decoded root %s != source root %s", got, want)
			}
			ensureOptionalMaps(decoded)
			if decoded.Bonds == nil || decoded.SpendHolds == nil || decoded.Starters == nil {
				t.Fatalf("ensureOptionalMaps left a nil map")
			}
			if got, _ := StateRoot(decoded); got != want {
				t.Fatalf("root after lazy init %s != %s", got, want)
			}
		})
	}
}
