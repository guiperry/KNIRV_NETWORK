package ledger

import (
	"encoding/json"
	"strings"
	"testing"
)

// applyRaw applies one record and returns the error instead of failing the test.
func applyRaw(t *testing.T, s *State, kind string, payload any) error {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal %s: %v", kind, err)
	}
	return Apply(s, Record{Kind: kind, Payload: b})
}

// TestStarterAllowanceMovesFundsAndMarksDeveloper exercises KindStarterAllowance:
// the amount moves from the funder to the allowance account, total supply is
// unchanged, and the developer is marked as seeded.
func TestStarterAllowanceMovesFundsAndMarksDeveloper(t *testing.T) {
	s := NewState()
	s.Balances["owner"] = "1000"
	s.TotalSupply = "1000"
	applySpend(t, s, KindStarterAllowance, StarterAllowance{
		Developer: "dev-1", Funder: "owner", AllowanceAddr: "allow-1", Amount: "5",
	})

	if got := s.Balances["owner"]; got != "995" {
		t.Errorf("funder balance = %q, want 995", got)
	}
	if got := s.Balances["allow-1"]; got != "5" {
		t.Errorf("allowance balance = %q, want 5", got)
	}
	if got := s.Balances["dev-1"]; got != "" {
		t.Errorf("developer balance = %q, want none (the allowance is not the developer's balance)", got)
	}
	if s.TotalSupply != "1000" {
		t.Errorf("total supply = %q, want 1000", s.TotalSupply)
	}
	st, ok := s.Starters["dev-1"]
	if !ok {
		t.Fatal("developer not marked as seeded")
	}
	if st.AllowanceAddr != "allow-1" || st.Funder != "owner" || st.Amount != "5" {
		t.Errorf("starter state = %+v", st)
	}
}

// TestStarterAllowanceSecondRecordRejected: a developer is seeded once; a second
// record fails closed and moves nothing.
func TestStarterAllowanceSecondRecordRejected(t *testing.T) {
	s := NewState()
	s.Balances["owner"] = "1000"
	rec := StarterAllowance{Developer: "dev-1", Funder: "owner", AllowanceAddr: "allow-1", Amount: "5"}
	applySpend(t, s, KindStarterAllowance, rec)
	if err := applyRaw(t, s, KindStarterAllowance, rec); err == nil {
		t.Fatal("a second starter_allowance record for the same developer was applied")
	}
	if s.Balances["owner"] != "995" || s.Balances["allow-1"] != "5" {
		t.Errorf("balances moved by the rejected record: owner %q, allowance %q", s.Balances["owner"], s.Balances["allow-1"])
	}
}

// TestStarterAllowanceShortFunderChangesNothing: a funder that cannot cover the
// amount is rejected with no balance change and no mark.
func TestStarterAllowanceShortFunderChangesNothing(t *testing.T) {
	s := NewState()
	s.Balances["owner"] = "4"
	err := applyRaw(t, s, KindStarterAllowance, StarterAllowance{
		Developer: "dev-1", Funder: "owner", AllowanceAddr: "allow-1", Amount: "5",
	})
	if err == nil {
		t.Fatal("an underfunded starter_allowance record was applied")
	}
	if s.Balances["owner"] != "4" || s.Balances["allow-1"] != "" {
		t.Errorf("balances changed: owner %q, allowance %q", s.Balances["owner"], s.Balances["allow-1"])
	}
	if _, ok := s.Starters["dev-1"]; ok {
		t.Error("developer marked as seeded by a rejected record")
	}
}

// TestStarterAllowanceRequiresAllFields: a record missing the developer, funder
// or allowance address is refused.
func TestStarterAllowanceRequiresAllFields(t *testing.T) {
	for name, rec := range map[string]StarterAllowance{
		"no developer": {Funder: "owner", AllowanceAddr: "allow-1", Amount: "5"},
		"no funder":    {Developer: "dev-1", AllowanceAddr: "allow-1", Amount: "5"},
		"no allowance": {Developer: "dev-1", Funder: "owner", Amount: "5"},
	} {
		s := NewState()
		s.Balances["owner"] = "1000"
		if err := applyRaw(t, s, KindStarterAllowance, rec); err == nil {
			t.Errorf("%s: record was applied", name)
		}
		if len(s.Starters) != 0 || s.Balances["owner"] != "1000" {
			t.Errorf("%s: state changed", name)
		}
	}
}

// TestSpendHoldCarriesRefundAddr: a spend hold funded from a starter allowance
// keeps its refund address through Apply; an operator-funded one has none.
func TestSpendHoldCarriesRefundAddr(t *testing.T) {
	s := NewState()
	applySpend(t, s, KindSpendHold, SpendHold{
		HoldID: "h-starter", ConnectionID: "c1", Operator: "dev-1", Cap: "3",
		EscrowAddr: "escrow-1", Status: SpendStatusPending, RefundAddr: "allow-1",
	})
	applySpend(t, s, KindSpendHold, SpendHold{
		HoldID: "h-own", ConnectionID: "c2", Operator: "op-1", Cap: "3",
		EscrowAddr: "escrow-2", Status: SpendStatusPending,
	})
	if got := s.SpendHolds["h-starter"].RefundAddr; got != "allow-1" {
		t.Errorf("starter-funded refund address = %q, want allow-1", got)
	}
	if got := s.SpendHolds["h-own"].RefundAddr; got != "" {
		t.Errorf("operator-funded refund address = %q, want empty", got)
	}
}

// TestStarterStateEncodingAndClone: a state with no seeded developer encodes
// exactly as before (so existing state roots do not change), and Clone copies the
// seeded marks without aliasing.
func TestStarterStateEncodingAndClone(t *testing.T) {
	empty, err := json.Marshal(NewState())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(empty), "starter_allowances") || strings.Contains(string(empty), "refund_addr") {
		t.Fatalf("an empty state encodes the new fields: %s", empty)
	}

	s := NewState()
	s.Balances["owner"] = "1000"
	applySpend(t, s, KindStarterAllowance, StarterAllowance{
		Developer: "dev-1", Funder: "owner", AllowanceAddr: "allow-1", Amount: "5",
	})
	c := s.Clone()
	if c.Starters["dev-1"] != s.Starters["dev-1"] {
		t.Fatalf("clone starter state = %+v, want %+v", c.Starters["dev-1"], s.Starters["dev-1"])
	}
	c.Starters["dev-2"] = StarterState{Amount: "1"}
	if _, ok := s.Starters["dev-2"]; ok {
		t.Fatal("clone shares the starter map with the original")
	}
	a, _ := StateRoot(s)
	b, _ := StateRoot(c)
	if a == b {
		t.Fatal("state root ignores the seeded developers")
	}
}
