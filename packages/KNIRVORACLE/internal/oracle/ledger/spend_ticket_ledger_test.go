package ledger

// T-235 K1a: ledger records of the issued spend-ticket index.

import (
	"encoding/json"
	"strings"
	"testing"
)

func ticketHoldState() *State {
	s := fundedState()
	s.SpendHolds["spend:c1"] = SpendState{HoldID: "spend:c1", ConnectionID: "c1", Cap: "100", Spent: "0", Status: SpendStatusPending}
	return s
}

func ticketIndex(id string) SpendTicketIndex {
	return SpendTicketIndex{TicketID: id, HoldID: "spend:c1", ConnectionID: "c1", Resource: "r", Action: "a", MaxSpendBaseUnits: "10", ExpiresAtUnix: 1_900_000_000}
}

// A ticket id is indexed once: a second index record for it is refused and the
// first row is unchanged.
func TestApplyRefusesDuplicateTicketIndex(t *testing.T) {
	s := ticketHoldState()
	if err := applyNoPanic(t, s, KindSpendTicketIndex, ticketIndex("t1")); err != nil {
		t.Fatalf("first index: %v", err)
	}
	second := ticketIndex("t1")
	second.MaxSpendBaseUnits = "99"
	if err := applyNoPanic(t, s, KindSpendTicketIndex, second); err == nil || !strings.Contains(err.Error(), "already indexed") {
		t.Fatalf("duplicate index record: %v, want an already-indexed error", err)
	}
	if got := s.SpendTickets["t1"]; got.MaxSpendBaseUnits != "10" || got.State != SpendTicketStateIssuing {
		t.Fatalf("first row changed by a refused duplicate: %+v", got)
	}
}

// The index record needs a known hold, an id and an expiry.
func TestApplyTicketIndexNeedsKnownHold(t *testing.T) {
	s := ticketHoldState()
	bad := ticketIndex("t1")
	bad.HoldID = "spend:nope"
	if err := applyNoPanic(t, s, KindSpendTicketIndex, bad); err == nil {
		t.Fatal("index record on an unknown hold accepted")
	}
	noExp := ticketIndex("t2")
	noExp.ExpiresAtUnix = 0
	if err := applyNoPanic(t, s, KindSpendTicketIndex, noExp); err == nil {
		t.Fatal("index record without expiry accepted")
	}
	if len(s.SpendTickets) != 0 {
		t.Fatalf("refused index records left rows: %v", s.SpendTickets)
	}
}

// The signed mark applies once, to an issuing row, with a digest.
func TestApplySignedRequiresIssuingRow(t *testing.T) {
	s := ticketHoldState()
	if err := applyNoPanic(t, s, KindSpendTicketSigned, SpendTicketSigned{TicketID: "t-unknown", SignatureSHA256: "ab"}); err == nil {
		t.Fatal("signed mark for an unknown ticket accepted")
	}
	if err := applyNoPanic(t, s, KindSpendTicketIndex, ticketIndex("t1")); err != nil {
		t.Fatalf("index: %v", err)
	}
	if err := applyNoPanic(t, s, KindSpendTicketSigned, SpendTicketSigned{TicketID: "t1"}); err == nil {
		t.Fatal("signed mark without a digest accepted")
	}
	if err := applyNoPanic(t, s, KindSpendTicketSigned, SpendTicketSigned{TicketID: "t1", SignatureSHA256: "ab"}); err != nil {
		t.Fatalf("signed mark: %v", err)
	}
	if got := s.SpendTickets["t1"]; got.State != SpendTicketStateIssued || got.SignatureSHA256 != "ab" {
		t.Fatalf("row after the signed mark: %+v", got)
	}
	if err := applyNoPanic(t, s, KindSpendTicketSigned, SpendTicketSigned{TicketID: "t1", SignatureSHA256: "cd"}); err == nil {
		t.Fatal("second signed mark accepted")
	}
	if got := s.SpendTickets["t1"]; got.SignatureSHA256 != "ab" {
		t.Fatalf("second signed mark changed the digest: %+v", got)
	}
}

// The new map is omitempty (a state without tickets keeps its state root), is
// created on a JSON-decoded state, and is deep-copied by Clone.
func TestSpendTicketsOmittedWhenEmpty(t *testing.T) {
	s := ticketHoldState()
	body, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "spend_tickets") {
		t.Fatalf("empty ticket index is encoded: %s", body)
	}
	withNil := s.Clone()
	withNil.SpendTickets = nil
	r1, err1 := StateRoot(s)
	r2, err2 := StateRoot(withNil)
	if err1 != nil || err2 != nil || r1 != r2 {
		t.Fatalf("state root changed by an empty ticket index: %s vs %s (%v %v)", r1, r2, err1, err2)
	}
	decoded := roundTrip(t, s)
	if decoded.SpendTickets != nil {
		t.Fatalf("precondition: decoded SpendTickets should be nil, got %v", decoded.SpendTickets)
	}
	if err := applyNoPanic(t, decoded, KindSpendTicketIndex, ticketIndex("t1")); err != nil {
		t.Fatalf("index onto a decoded state: %v", err)
	}
	clone := decoded.Clone()
	row := clone.SpendTickets["t1"]
	row.State = SpendTicketStateIssued
	clone.SpendTickets["t1"] = row
	clone.SpendTickets["t2"] = row
	if decoded.SpendTickets["t1"].State != SpendTicketStateIssuing || len(decoded.SpendTickets) != 1 {
		t.Fatalf("Clone aliases the ticket index: %+v", decoded.SpendTickets)
	}
}
