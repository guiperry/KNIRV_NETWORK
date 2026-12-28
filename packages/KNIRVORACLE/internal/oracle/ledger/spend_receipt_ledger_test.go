package ledger

// T-235 K1: a spend_capture against a signed delivery receipt carries its
// ticket and the resource's directory record seq; replay checks and restores both.

import (
	"strings"
	"testing"
)

func issuedTicketState(t *testing.T) *State {
	t.Helper()
	s := ticketHoldState()
	if err := applyNoPanic(t, s, KindSpendTicketIndex, ticketIndex("t1")); err != nil {
		t.Fatal(err)
	}
	if err := applyNoPanic(t, s, KindSpendTicketSigned, SpendTicketSigned{TicketID: "t1", SignatureSHA256: "ab"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func signedCapture(call, cost string, seq uint64, sha string) SpendCapture {
	return SpendCapture{
		HoldID: "spend:c1", CallID: call, Cost: cost, ReceiptID: "rcpt-" + call,
		TicketID: "t1", ResourceID: "r", ResourceSeq: seq, RecordSHA256: sha,
		Burn: "0", Publisher: "0", Host: "0", ExpertAdvisor: "0",
	}
}

// A signed capture raises the ticket's captured total and the resource seq.
func TestApplySignedCaptureRaisesTicketAndSeq(t *testing.T) {
	s := issuedTicketState(t)
	if err := applyNoPanic(t, s, KindSpendCapture, signedCapture("c1", "4", 3, "sha3")); err != nil {
		t.Fatalf("signed capture: %v", err)
	}
	if err := applyNoPanic(t, s, KindSpendCapture, signedCapture("c2", "6", 3, "sha3")); err != nil {
		t.Fatalf("second signed capture at the same seq and digest: %v", err)
	}
	if got := s.SpendTickets["t1"].CapturedBaseUnits; got != "10" {
		t.Fatalf("ticket captured = %q, want 10", got)
	}
	if got := s.ResourceSeqs["r"]; got.Seq != 3 || got.RecordSHA256 != "sha3" {
		t.Fatalf("resource seq = %+v, want 3/sha3", got)
	}
	clone := s.Clone()
	if got := clone.ResourceSeqs["r"]; got.Seq != 3 || got.RecordSHA256 != "sha3" {
		t.Fatalf("Clone dropped the resource seq: %+v", got)
	}
	clone.ResourceSeqs["r"] = ResourceSeqState{Seq: 99}
	if s.ResourceSeqs["r"].Seq != 3 {
		t.Fatal("Clone aliases the resource seq map")
	}
}

// Replay refuses what the live path refuses: an unissued or foreign ticket, an
// amount over the ticket's max spend, a seq rollback, an incomplete binding.
func TestApplySignedCaptureRefusals(t *testing.T) {
	s := issuedTicketState(t)
	if err := applyNoPanic(t, s, KindSpendCapture, signedCapture("c1", "4", 5, "sha5")); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		c    SpendCapture
		want string
	}{
		"over max spend":   {signedCapture("c2", "7", 5, "sha5"), "above max spend"},
		"seq rollback":     {signedCapture("c2", "1", 4, "sha4"), "rolls back"},
		"same seq other":   {signedCapture("c2", "1", 5, "other"), "rolls back"},
		"no record digest": {signedCapture("c2", "1", 5, ""), "binding is incomplete"},
	}
	foreign := signedCapture("c2", "1", 5, "sha5")
	foreign.ResourceID = "other-resource"
	cases["other resource"] = struct {
		c    SpendCapture
		want string
	}{foreign, "binding is incomplete"}
	unknown := signedCapture("c2", "1", 5, "sha5")
	unknown.TicketID = "t-nope"
	cases["unknown ticket"] = struct {
		c    SpendCapture
		want string
	}{unknown, "is not issued"}
	for name, tc := range cases {
		err := applyNoPanic(t, s, KindSpendCapture, tc.c)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v, want an error containing %q", name, err, tc.want)
		}
	}
	if got := s.SpendTickets["t1"].CapturedBaseUnits; got != "4" {
		t.Fatalf("refused captures changed the ticket total: %q", got)
	}
}

// An issuing (never signed) ticket cannot back a replayed capture.
func TestApplySignedCaptureNeedsIssuedTicket(t *testing.T) {
	s := ticketHoldState()
	if err := applyNoPanic(t, s, KindSpendTicketIndex, ticketIndex("t1")); err != nil {
		t.Fatal(err)
	}
	if err := applyNoPanic(t, s, KindSpendCapture, signedCapture("c1", "4", 1, "sha1")); err == nil || !strings.Contains(err.Error(), "is not issued") {
		t.Fatalf("capture on an issuing ticket: %v, want a not-issued error", err)
	}
}
