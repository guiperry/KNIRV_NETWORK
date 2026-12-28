package ledger

import (
	"encoding/json"
	"testing"
)

// applySpend records a record of the given kind and payload and applies it,
// failing the test on any error. The Seq is irrelevant to Apply.
func applySpend(t *testing.T, s *State, kind string, payload any) {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal %s: %v", kind, err)
	}
	if err := Apply(s, Record{Kind: kind, Payload: b}); err != nil {
		t.Fatalf("apply %s: %v", kind, err)
	}
}

// TestSpendHoldCreatesPendingHold exercises KindSpendHold: a hold record must
// create a SpendHolds entry carrying the payload fields verbatim and start at
// the status supplied by the operator (spend-pending).
func TestSpendHoldCreatesPendingHold(t *testing.T) {
	s := NewState()
	applySpend(t, s, KindSpendHold, SpendHold{
		HoldID:         "h1",
		ConnectionID:   "conn-7",
		Operator:       "op-1",
		Cap:            "1000",
		RootRegistryID: "rr-9",
		ExpiresAtUnix:  1234567890,
		EscrowAddr:     "escrow-1",
		Status:         SpendStatusPending,
	})

	h, ok := s.SpendHolds["h1"]
	if !ok {
		t.Fatal("spend hold h1 not created")
	}
	if h.ConnectionID != "conn-7" || h.Operator != "op-1" || h.Cap != "1000" {
		t.Errorf("hold fields wrong: %+v", h)
	}
	if h.RootRegistryID != "rr-9" || h.EscrowAddr != "escrow-1" || h.ExpiresAtUnix != 1234567890 {
		t.Errorf("hold fields wrong: %+v", h)
	}
	if h.Status != SpendStatusPending {
		t.Errorf("hold status = %q, want %q", h.Status, SpendStatusPending)
	}
	if h.Spent != "0" {
		t.Errorf("new hold spent = %q, want 0", h.Spent)
	}
	if h.Captures == nil {
		t.Errorf("new hold captures map should be allocated")
	}
}

// TestSpendHoldDoesNotOverwriteAdvancedStatus exercises the M4Vet guard: a later
// spend_hold record must NOT clobber an existing hold whose status has already
// advanced past spend-pending (capture or settle). Here we capture, then replay
// a hold record; the captured status must survive.
func TestSpendHoldDoesNotOverwriteAdvancedStatus(t *testing.T) {
	s := NewState()
	s.Balances["escrow-1"] = "1000000"
	applySpend(t, s, KindSpendHold, SpendHold{
		HoldID:     "h1",
		Operator:   "op-1",
		Cap:        "1000",
		EscrowAddr: "escrow-1",
		Status:     SpendStatusPending,
	})
	applySpend(t, s, KindSpendCapture, SpendCapture{
		HoldID: "h1", CallID: "c1", Cost: "100",
		EscrowAddr: "escrow-1", Burn: "100", BurnAddr: "burn-1",
	})
	if got := s.SpendHolds["h1"].Status; got != SpendStatusCapturedPartial {
		t.Fatalf("after capture status = %q, want %q", got, SpendStatusCapturedPartial)
	}
	// A replayed hold record (e.g. from a fork/restart) must not reset the status.
	applySpend(t, s, KindSpendHold, SpendHold{
		HoldID:   "h1",
		Operator: "op-1",
		Cap:      "1000",
		Status:   SpendStatusPending,
	})
	if got := s.SpendHolds["h1"].Status; got != SpendStatusCapturedPartial {
		t.Errorf("replayed hold reset status to %q, want %q (guard failed)", got, SpendStatusCapturedPartial)
	}
	if got := s.SpendHolds["h1"].Spent; got != "100" {
		t.Errorf("replayed hold clobbered spent = %q, want 100", got)
	}
}

// TestSpendCaptureMovesSplitsAndTracksSpent exercises KindSpendCapture: the
// captured split is moved from the escrow to the four destinations, the running
// Spent total and per-call Captures map are updated, and the burn portion
// reduces the total supply.
func TestSpendCaptureMovesSplitsAndTracksSpent(t *testing.T) {
	s := NewState()
	s.Balances["escrow-1"] = "1000000"
	applySpend(t, s, KindSpendHold, SpendHold{
		HoldID:     "h1",
		Cap:        "1000",
		EscrowAddr: "escrow-1",
		Status:     SpendStatusPending,
	})
	applySpend(t, s, KindSpendCapture, SpendCapture{
		HoldID: "h1", CallID: "c1", Cost: "200",
		EscrowAddr: "escrow-1",
		Burn:       "100", BurnAddr: "burn-1",
		Publisher: "50", PubAddr: "pub-1",
		Host: "30", HostAddr: "host-1",
		ExpertAdvisor: "20", ExpertAdvisorAddr: "proc-1",
	})

	if got := s.Balances["escrow-1"]; got != "999800" {
		t.Errorf("escrow balance = %s, want 999800 (1000000-200)", got)
	}
	if got := s.Balances["burn-1"]; got != "100" {
		t.Errorf("burn addr = %s, want 100", got)
	}
	if got := s.Balances["pub-1"]; got != "50" {
		t.Errorf("pub addr = %s, want 50", got)
	}
	if got := s.Balances["host-1"]; got != "30" {
		t.Errorf("host addr = %s, want 30", got)
	}
	if got := s.Balances["proc-1"]; got != "20" {
		t.Errorf("proc addr = %s, want 20", got)
	}
	h := s.SpendHolds["h1"]
	if h.Spent != "200" {
		t.Errorf("spent = %s, want 200", h.Spent)
	}
	if h.Captures["c1"] != "200" {
		t.Errorf("captures[c1] = %s, want 200", h.Captures["c1"])
	}
	if h.Status != SpendStatusCapturedPartial {
		t.Errorf("status = %q, want %q (partial: 200 < cap 1000)", h.Status, SpendStatusCapturedPartial)
	}
	// Burn (100) leaves the supply; the other splits stay inside the system.
	if s.TotalSupply != "-100" {
		t.Errorf("total supply = %s, want -100 (burn of 100 from empty supply)", s.TotalSupply)
	}
}

// TestSpendCaptureFullStatus exercises the full-capture branch: when Spent
// equals the cap, the hold is marked spend-captured-full.
func TestSpendCaptureFullStatus(t *testing.T) {
	s := NewState()
	s.Balances["escrow-1"] = "1000000"
	applySpend(t, s, KindSpendHold, SpendHold{
		HoldID:     "h1",
		Cap:        "200",
		EscrowAddr: "escrow-1",
		Status:     SpendStatusPending,
	})
	applySpend(t, s, KindSpendCapture, SpendCapture{
		HoldID: "h1", CallID: "c1", Cost: "200",
		EscrowAddr: "escrow-1", Burn: "200", BurnAddr: "burn-1",
	})
	h := s.SpendHolds["h1"]
	if h.Spent != "200" {
		t.Errorf("spent = %s, want 200", h.Spent)
	}
	if h.Status != SpendStatusCapturedFull {
		t.Errorf("status = %q, want %q", h.Status, SpendStatusCapturedFull)
	}
}

// TestSpendCaptureSkipsEmptySplits ensures a capture with empty/zero splits only
// advances the Spent bookkeeping and leaves the escrow untouched for those legs.
func TestSpendCaptureSkipsEmptySplits(t *testing.T) {
	s := NewState()
	s.Balances["escrow-1"] = "500"
	applySpend(t, s, KindSpendHold, SpendHold{
		HoldID:     "h1",
		Cap:        "1000",
		EscrowAddr: "escrow-1",
		Status:     SpendStatusPending,
	})
	// Only a burn leg; publisher/host/expert advisor omitted.
	applySpend(t, s, KindSpendCapture, SpendCapture{
		HoldID: "h1", CallID: "c1", Cost: "40",
		EscrowAddr: "escrow-1", Burn: "40", BurnAddr: "burn-1",
	})
	if got := s.Balances["escrow-1"]; got != "460" {
		t.Errorf("escrow = %s, want 460", got)
	}
	if got := s.Balances["burn-1"]; got != "40" {
		t.Errorf("burn = %s, want 40", got)
	}
	if _, ok := s.Balances["pub-1"]; ok {
		t.Errorf("publisher leg should not have been created: %s", s.Balances["pub-1"])
	}
	if got := s.SpendHolds["h1"].Spent; got != "40" {
		t.Errorf("spent = %s, want 40", got)
	}
}

// TestSpendCaptureUnknownHoldFails exercises the fail-closed path: a capture for
// a hold that was never opened must error rather than invent state.
func TestSpendCaptureUnknownHoldFails(t *testing.T) {
	s := NewState()
	b, _ := json.Marshal(SpendCapture{HoldID: "missing", CallID: "c1", Cost: "1", EscrowAddr: "escrow-1"})
	if err := Apply(s, Record{Kind: KindSpendCapture, Payload: b}); err == nil {
		t.Fatal("capture of unknown hold succeeded (must fail closed)")
	}
}

// TestSpendSettleUpdatesStatus exercises KindSpendSettle: it must set the hold's
// status to the supplied settlement status.
func TestSpendSettleUpdatesStatus(t *testing.T) {
	s := NewState()
	s.Balances["escrow-1"] = "1000000"
	applySpend(t, s, KindSpendHold, SpendHold{
		HoldID:     "h1",
		Cap:        "1000",
		EscrowAddr: "escrow-1",
		Status:     SpendStatusPending,
	})
	applySpend(t, s, KindSpendSettle, SpendSettle{
		HoldID: "h1", Spent: "0", Remainder: "1000", Status: SpendStatusSettled,
	})
	h, ok := s.SpendHolds["h1"]
	if !ok {
		t.Fatal("hold disappeared after settle")
	}
	if h.Status != SpendStatusSettled {
		t.Errorf("status = %q, want %q", h.Status, SpendStatusSettled)
	}
}

// TestSpendSettleUnknownHoldFails exercises the fail-closed path for settle.
func TestSpendSettleUnknownHoldFails(t *testing.T) {
	s := NewState()
	b, _ := json.Marshal(SpendSettle{HoldID: "missing", Status: SpendStatusSettled})
	if err := Apply(s, Record{Kind: KindSpendSettle, Payload: b}); err == nil {
		t.Fatal("settle of unknown hold succeeded (must fail closed)")
	}
}

// TestSpendHoldBadPayloadFails ensures malformed JSON for a spend_hold record is
// rejected with an error instead of panicking or silently dropping.
func TestSpendHoldBadPayloadFails(t *testing.T) {
	s := NewState()
	if err := Apply(s, Record{Kind: KindSpendHold, Payload: json.RawMessage(`{"hold_id":`)}); err == nil {
		t.Fatal("spend_hold accepted malformed payload")
	}
}

// TestSpendHoldCloneDeepCopies verifies State.Clone deep-copies SpendHolds
// (including the per-hold Captures map) so post-clone edits do not alias the
// original state.
func TestSpendHoldCloneDeepCopies(t *testing.T) {
	s := NewState()
	s.Balances["escrow-1"] = "1000000"
	applySpend(t, s, KindSpendHold, SpendHold{
		HoldID: "h1", Cap: "1000", EscrowAddr: "escrow-1", Status: SpendStatusPending,
	})
	applySpend(t, s, KindSpendCapture, SpendCapture{
		HoldID: "h1", CallID: "c1", Cost: "10", EscrowAddr: "escrow-1", Burn: "10", BurnAddr: "burn-1",
	})

	c := s.Clone()
	// Mutate the clone's hold and its captures map. Map values are not
	// addressable, so reassign the whole SpendState.
	h := c.SpendHolds["h1"]
	h.Status = SpendStatusSettled
	h.Captures["c1"] = "999"
	c.SpendHolds["h1"] = h

	if s.SpendHolds["h1"].Status != SpendStatusCapturedPartial {
		t.Errorf("clone mutation leaked into source status: %q", s.SpendHolds["h1"].Status)
	}
	if s.SpendHolds["h1"].Captures["c1"] != "10" {
		t.Errorf("clone capture map aliased source: %q", s.SpendHolds["h1"].Captures["c1"])
	}
	if _, ok := c.SpendHolds["h1"].Captures["c1"]; !ok {
		t.Error("clone captures map missing expected entry")
	}
}

// TestSpendHoldReplayThroughLog exercises the full open/append/replay path so the
// new record kinds survive a crash-restart replay and hydrate identical spend
// state.
func TestSpendHoldReplayThroughLog(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/state_log.json"
	log, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append(KindTokenMint, TokenMint{To: "escrow-1", Amount: "1000000"}); err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append(KindSpendHold, SpendHold{HoldID: "h1", Cap: "1000", EscrowAddr: "escrow-1", Status: SpendStatusPending}); err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append(KindSpendCapture, SpendCapture{HoldID: "h1", CallID: "c1", Cost: "200", EscrowAddr: "escrow-1", Burn: "200", BurnAddr: "burn-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := log.Append(KindSpendSettle, SpendSettle{HoldID: "h1", Status: SpendStatusSettled}); err != nil {
		t.Fatal(err)
	}
	log.Close()

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	state, err := Replay(reopened.Records())
	if err != nil {
		t.Fatal(err)
	}
	h, ok := state.SpendHolds["h1"]
	if !ok {
		t.Fatal("replayed state missing spend hold h1")
	}
	if h.Spent != "200" || h.Captures["c1"] != "200" {
		t.Errorf("replayed capture wrong: spent=%s captures=%v", h.Spent, h.Captures)
	}
	if h.Status != SpendStatusSettled {
		t.Errorf("replayed status = %q, want %q", h.Status, SpendStatusSettled)
	}
}
