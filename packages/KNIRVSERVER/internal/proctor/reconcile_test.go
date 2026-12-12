package proctor

import (
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testWindow = 2 * time.Minute

var t0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func newTestReconciler(t *testing.T, cfg Config) *Reconciler {
	t.Helper()
	if cfg.DisputeWindow == 0 {
		cfg.DisputeWindow = testWindow
	}
	r, err := NewReconciler(cfg)
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}
	return r
}

// ticket is valid from t0 for five minutes, two uses, 10 NRN.
func ticket(id string) IssuedTicket {
	return IssuedTicket{
		TicketID: id, ConnectionID: "conn-1", GrantID: "grant-1",
		Resource: "knirv://skill/lint", Action: "invoke",
		MaxSpendBase: "10", MaxUses: 2,
		IssuedAt: t0, ExpiresAt: t0.Add(5 * time.Minute),
	}
}

func receipt(id, ticketID string, amount uint64) Receipt {
	return Receipt{
		ReceiptID: id, TicketID: ticketID, ConnectionID: "conn-1",
		Resource: "knirv://skill/lint", Action: "invoke",
		AmountBase: strconv.FormatUint(amount, 10), DeliveredAt: t0.Add(time.Minute),
	}
}

func mustIssue(t *testing.T, r *Reconciler, tk IssuedTicket) {
	t.Helper()
	if err := r.RecordIssued(tk); err != nil {
		t.Fatalf("RecordIssued(%s): %v", tk.TicketID, err)
	}
}

func mustState(t *testing.T, r *Reconciler, id string) TicketState {
	t.Helper()
	st, ok := r.State(id)
	if !ok {
		t.Fatalf("State(%s): not found", id)
	}
	return st
}

func wantOneFinding(t *testing.T, got []Finding, kind FindingKind) {
	t.Helper()
	if len(got) != 1 || got[0].Kind != kind {
		t.Fatalf("findings = %+v, want exactly one %s", got, kind)
	}
}

func TestNewReconcilerRequiresDisputeWindow(t *testing.T) {
	for _, w := range []time.Duration{0, -time.Second} {
		if _, err := NewReconciler(Config{DisputeWindow: w}); !errors.Is(err, ErrDisputeWindow) {
			t.Fatalf("window %v: err = %v, want ErrDisputeWindow", w, err)
		}
	}
}

func TestMatchingReceiptReconcilesCleanAndSettles(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-1"))

	matchedAt := t0.Add(time.Minute)
	if got := r.MatchReceipt(receipt("rc-1", "tk-1", 4), matchedAt); len(got) != 0 {
		t.Fatalf("clean receipt raised findings: %+v", got)
	}
	st := mustState(t, r, "tk-1")
	if st.Status != StatusMatched || st.Uses != 1 || st.SpentBase != "4" || len(st.ReceiptIDs) != 1 || st.ReceiptIDs[0] != "rc-1" {
		t.Fatalf("state after match = %+v", st)
	}

	// Still inside the ticket's life: not settled, whatever the receipt's age.
	if got := r.Sweep(t0.Add(4 * time.Minute)); len(got) != 0 {
		t.Fatalf("sweep before expiry raised %+v", got)
	}
	if st := mustState(t, r, "tk-1"); st.Status != StatusMatched {
		t.Fatalf("status before expiry = %s, want matched", st.Status)
	}

	if got := r.Sweep(t0.Add(5*time.Minute + time.Second)); len(got) != 0 {
		t.Fatalf("settling sweep raised %+v", got)
	}
	st = mustState(t, r, "tk-1")
	if st.Status != StatusSettled || st.SpentBase != "4" {
		t.Fatalf("state after settle = %+v", st)
	}
	if kept, dropped := r.Findings(); len(kept) != 0 || dropped != 0 {
		t.Fatalf("clean run kept %d findings, dropped %d", len(kept), dropped)
	}
}

func TestSettleWaitsForTheLastReceiptsDisputeWindow(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-1"))
	rc := receipt("rc-1", "tk-1", 1)
	rc.DeliveredAt = t0.Add(5 * time.Minute)
	matchedAt := t0.Add(5 * time.Minute)
	if got := r.MatchReceipt(rc, matchedAt); len(got) != 0 {
		t.Fatalf("findings: %+v", got)
	}
	r.Sweep(matchedAt.Add(testWindow)) // expired, but the dispute window is on its last instant
	if st := mustState(t, r, "tk-1"); st.Status != StatusMatched {
		t.Fatalf("status at the window edge = %s, want matched", st.Status)
	}
	r.Sweep(matchedAt.Add(testWindow + time.Second))
	if st := mustState(t, r, "tk-1"); st.Status != StatusSettled {
		t.Fatalf("status after the window = %s, want settled", st.Status)
	}
}

func TestNoReceiptWithinWindowIsFlaggedOnce(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-1"))
	deadline := t0.Add(5*time.Minute + testWindow)

	if got := r.Sweep(deadline); len(got) != 0 {
		t.Fatalf("flagged at the deadline itself: %+v", got)
	}
	if st := mustState(t, r, "tk-1"); st.Status != StatusOpen {
		t.Fatalf("status at deadline = %s, want open", st.Status)
	}

	got := r.Sweep(deadline.Add(time.Second))
	wantOneFinding(t, got, FindingMissingReceipt)
	if got[0].TicketID != "tk-1" {
		t.Fatalf("finding names ticket %q", got[0].TicketID)
	}
	st := mustState(t, r, "tk-1")
	if st.Status != StatusMissingReceipt || st.SpentBase != "0" || st.Uses != 0 {
		t.Fatalf("state = %+v", st)
	}

	if again := r.Sweep(deadline.Add(time.Hour)); len(again) != 0 {
		t.Fatalf("second sweep flagged again: %+v", again)
	}
	if kept, _ := r.Findings(); len(kept) != 1 {
		t.Fatalf("kept %d findings, want 1", len(kept))
	}
}

func TestReplayedReceiptIsDetectedAndCountedOnce(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-1"))
	now := t0.Add(time.Minute)
	if got := r.MatchReceipt(receipt("rc-1", "tk-1", 4), now); len(got) != 0 {
		t.Fatalf("first copy raised %+v", got)
	}
	wantOneFinding(t, r.MatchReceipt(receipt("rc-1", "tk-1", 4), now.Add(time.Second)), FindingDuplicateReceipt)
	// Same receipt id with a larger amount is still the same receipt.
	wantOneFinding(t, r.MatchReceipt(receipt("rc-1", "tk-1", 6), now.Add(2*time.Second)), FindingDuplicateReceipt)

	st := mustState(t, r, "tk-1")
	if st.Uses != 1 || st.SpentBase != "4" || st.Status != StatusMatched {
		t.Fatalf("replay changed the state: %+v", st)
	}
}

func TestReplayAfterSettleIsADuplicateNotALateReceipt(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-1"))
	r.MatchReceipt(receipt("rc-1", "tk-1", 4), t0.Add(time.Minute))
	r.Sweep(t0.Add(time.Hour))
	wantOneFinding(t, r.MatchReceipt(receipt("rc-1", "tk-1", 4), t0.Add(2*time.Hour)), FindingDuplicateReceipt)
	if st := mustState(t, r, "tk-1"); st.Status != StatusSettled || st.SpentBase != "4" {
		t.Fatalf("state = %+v", st)
	}
}

func TestUsesBeyondTheTicketAreFlagged(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-1")) // two uses
	now := t0.Add(time.Minute)
	r.MatchReceipt(receipt("rc-1", "tk-1", 1), now)
	r.MatchReceipt(receipt("rc-2", "tk-1", 1), now)
	wantOneFinding(t, r.MatchReceipt(receipt("rc-3", "tk-1", 1), now), FindingOveruse)
	st := mustState(t, r, "tk-1")
	if st.Uses != 2 || st.SpentBase != "2" || st.Status != StatusDisputed {
		t.Fatalf("state = %+v", st)
	}
}

func TestSpendBeyondTheTicketIsFlaggedAndNotCounted(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-1")) // 10 NRN
	now := t0.Add(time.Minute)
	if got := r.MatchReceipt(receipt("rc-1", "tk-1", 10), now); len(got) != 0 {
		t.Fatalf("spend equal to the maximum raised %+v", got)
	}
	wantOneFinding(t, r.MatchReceipt(receipt("rc-2", "tk-1", 1), now), FindingOverspend)
	st := mustState(t, r, "tk-1")
	if st.SpentBase != "10" || st.Uses != 1 || st.Status != StatusDisputed {
		t.Fatalf("state = %+v", st)
	}

	// A huge amount must not wrap around the remaining-spend arithmetic.
	mustIssue(t, r, ticket("tk-2"))
	r.MatchReceipt(receipt("rc-a", "tk-2", 3), now)
	wantOneFinding(t, r.MatchReceipt(receipt("rc-b", "tk-2", ^uint64(0)), now), FindingOverspend)
	if st := mustState(t, r, "tk-2"); st.SpentBase != "3" {
		t.Fatalf("spent = %s, want 3", st.SpentBase)
	}
}

func TestReceiptThatDoesNotMatchTheTicketIsFlagged(t *testing.T) {
	cases := map[string]func(*Receipt){
		"connection": func(rc *Receipt) { rc.ConnectionID = "conn-2" },
		"resource":   func(rc *Receipt) { rc.Resource = "knirv://skill/other" },
		"action":     func(rc *Receipt) { rc.Action = "delete" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			r := newTestReconciler(t, Config{})
			mustIssue(t, r, ticket("tk-1"))
			rc := receipt("rc-1", "tk-1", 1)
			mutate(&rc)
			wantOneFinding(t, r.MatchReceipt(rc, t0.Add(time.Minute)), FindingMismatch)
			st := mustState(t, r, "tk-1")
			if st.Uses != 0 || st.SpentBase != "0" || st.Status != StatusDisputed {
				t.Fatalf("state = %+v", st)
			}
		})
	}
}

func TestDeliveryOutsideTheTicketWindowIsFlagged(t *testing.T) {
	for name, at := range map[string]time.Time{
		"before issue": t0.Add(-time.Second),
		"after expiry": t0.Add(5*time.Minute + time.Second),
	} {
		t.Run(name, func(t *testing.T) {
			r := newTestReconciler(t, Config{})
			mustIssue(t, r, ticket("tk-1"))
			rc := receipt("rc-1", "tk-1", 1)
			rc.DeliveredAt = at
			wantOneFinding(t, r.MatchReceipt(rc, t0.Add(time.Minute)), FindingOutsideWindow)
			if st := mustState(t, r, "tk-1"); st.Uses != 0 || st.Status != StatusDisputed {
				t.Fatalf("state = %+v", st)
			}
		})
	}
	// The two edges of the window are inside it.
	r := newTestReconciler(t, Config{})
	tk := ticket("tk-edge")
	mustIssue(t, r, tk)
	first, last := receipt("rc-first", "tk-edge", 1), receipt("rc-last", "tk-edge", 1)
	first.DeliveredAt, last.DeliveredAt = tk.IssuedAt, tk.ExpiresAt
	for _, rc := range []Receipt{first, last} {
		if got := r.MatchReceipt(rc, t0.Add(time.Minute)); len(got) != 0 {
			t.Fatalf("%s raised %+v", rc.ReceiptID, got)
		}
	}
}

func TestUnknownTicketAndMalformedReceiptAreFlagged(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-1"))
	now := t0.Add(time.Minute)

	wantOneFinding(t, r.MatchReceipt(receipt("rc-1", "tk-never-issued", 1), now), FindingUnknownTicket)

	noID := receipt("", "tk-1", 1)
	wantOneFinding(t, r.MatchReceipt(noID, now), FindingMalformedReceipt)
	noTicket := receipt("rc-2", "", 1)
	wantOneFinding(t, r.MatchReceipt(noTicket, now), FindingMalformedReceipt)
	noTime := receipt("rc-3", "tk-1", 1)
	noTime.DeliveredAt = time.Time{}
	wantOneFinding(t, r.MatchReceipt(noTime, now), FindingMalformedReceipt)

	if st := mustState(t, r, "tk-1"); st.Uses != 0 || st.Status != StatusOpen {
		t.Fatalf("state = %+v", st)
	}
	if _, ok := r.State("tk-never-issued"); ok {
		t.Fatal("an unknown ticket got a state")
	}
}

func TestReceiptAfterTheTicketWasClosedIsLate(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-missing"))
	mustIssue(t, r, ticket("tk-settled"))
	r.MatchReceipt(receipt("rc-1", "tk-settled", 2), t0.Add(time.Minute))
	closed := t0.Add(time.Hour)
	r.Sweep(closed)
	if st := mustState(t, r, "tk-missing"); st.Status != StatusMissingReceipt {
		t.Fatalf("tk-missing status = %s", st.Status)
	}
	if st := mustState(t, r, "tk-settled"); st.Status != StatusSettled {
		t.Fatalf("tk-settled status = %s", st.Status)
	}

	wantOneFinding(t, r.MatchReceipt(receipt("rc-late", "tk-missing", 1), closed.Add(time.Second)), FindingLateReceipt)
	st := mustState(t, r, "tk-missing")
	if st.Status != StatusDisputed || st.Uses != 0 || st.SpentBase != "0" {
		t.Fatalf("tk-missing state = %+v", st)
	}
	wantOneFinding(t, r.MatchReceipt(receipt("rc-late", "tk-settled", 1), closed.Add(time.Second)), FindingLateReceipt)
	st = mustState(t, r, "tk-settled")
	if st.Status != StatusDisputed || st.Uses != 1 || st.SpentBase != "2" {
		t.Fatalf("tk-settled state = %+v", st)
	}
}

func TestMatchReceiptLateWithoutSweep(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-1"))

	// No Sweep has run, so the ticket is still open. The receipt was delivered
	// inside the ticket's validity window, but it is presented only after expiry
	// plus the dispute window. It must be treated as late, not accepted clean.
	rc := receipt("rc-1", "tk-1", 4) // DeliveredAt is t0+1m, inside the window
	late := t0.Add(5*time.Minute + testWindow + time.Second)
	wantOneFinding(t, r.MatchReceipt(rc, late), FindingLateReceipt)

	st := mustState(t, r, "tk-1")
	if st.Status != StatusDisputed || st.Uses != 0 || st.SpentBase != "0" || len(st.ReceiptIDs) != 0 {
		t.Fatalf("late receipt was accepted or counted: %+v", st)
	}
}

func TestDisputeInsideTheWindowBlocksSettlement(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-1"))
	matchedAt := t0.Add(time.Minute)
	r.MatchReceipt(receipt("rc-1", "tk-1", 4), matchedAt)

	if err := r.Dispute("tk-1", "rc-1", "result was empty", matchedAt.Add(testWindow)); err != nil {
		t.Fatalf("dispute at the window edge: %v", err)
	}
	if err := r.Dispute("tk-1", "rc-1", "again", matchedAt.Add(time.Hour)); err != nil {
		t.Fatalf("repeat dispute: %v", err)
	}
	kept, _ := r.Findings()
	if len(kept) != 1 || kept[0].Kind != FindingDispute || kept[0].ReceiptID != "rc-1" || kept[0].Detail != "result was empty" {
		t.Fatalf("findings = %+v", kept)
	}
	r.Sweep(t0.Add(24 * time.Hour))
	if st := mustState(t, r, "tk-1"); st.Status != StatusDisputed {
		t.Fatalf("status = %s, want disputed", st.Status)
	}
}

func TestDisputeAfterTheWindowOrForAnUnknownReceiptIsRefused(t *testing.T) {
	r := newTestReconciler(t, Config{})
	mustIssue(t, r, ticket("tk-1"))
	matchedAt := t0.Add(time.Minute)
	r.MatchReceipt(receipt("rc-1", "tk-1", 4), matchedAt)

	if err := r.Dispute("tk-1", "rc-1", "late", matchedAt.Add(testWindow+time.Second)); !errors.Is(err, ErrDisputeWindowClosed) {
		t.Fatalf("err = %v, want ErrDisputeWindowClosed", err)
	}
	if err := r.Dispute("tk-1", "rc-none", "x", matchedAt); !errors.Is(err, ErrUnknownReceipt) {
		t.Fatalf("err = %v, want ErrUnknownReceipt", err)
	}
	if err := r.Dispute("tk-none", "rc-1", "x", matchedAt); !errors.Is(err, ErrUnknownReceipt) {
		t.Fatalf("err = %v, want ErrUnknownReceipt", err)
	}
	if st := mustState(t, r, "tk-1"); st.Status != StatusMatched {
		t.Fatalf("status = %s, want matched", st.Status)
	}
	if kept, _ := r.Findings(); len(kept) != 0 {
		t.Fatalf("refused disputes left findings: %+v", kept)
	}
}

func TestRecordIssuedRefusesBadConflictingAndOverflowingTickets(t *testing.T) {
	bad := map[string]func(*IssuedTicket){
		"no id":          func(tk *IssuedTicket) { tk.TicketID = "" },
		"no connection":  func(tk *IssuedTicket) { tk.ConnectionID = "" },
		"no resource":    func(tk *IssuedTicket) { tk.Resource = "" },
		"no action":      func(tk *IssuedTicket) { tk.Action = "" },
		"zero uses":      func(tk *IssuedTicket) { tk.MaxUses = 0 },
		"no issue time":  func(tk *IssuedTicket) { tk.IssuedAt = time.Time{} },
		"no expiry":      func(tk *IssuedTicket) { tk.ExpiresAt = time.Time{} },
		"expiry = issue": func(tk *IssuedTicket) { tk.ExpiresAt = tk.IssuedAt },
		"uses over cap":  func(tk *IssuedTicket) { tk.MaxUses = 4 },
	}
	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			r := newTestReconciler(t, Config{MaxUsesPerTicket: 3})
			tk := ticket("tk-1")
			mutate(&tk)
			if err := r.RecordIssued(tk); !errors.Is(err, ErrTicketShape) {
				t.Fatalf("err = %v, want ErrTicketShape", err)
			}
			if _, ok := r.State("tk-1"); ok {
				t.Fatal("a refused ticket was recorded")
			}
		})
	}

	r := newTestReconciler(t, Config{MaxTickets: 2})
	mustIssue(t, r, ticket("tk-1"))
	mustIssue(t, r, ticket("tk-1")) // identical: no-op
	changed := ticket("tk-1")
	changed.MaxSpendBase = "1000"
	if err := r.RecordIssued(changed); !errors.Is(err, ErrTicketConflict) {
		t.Fatalf("err = %v, want ErrTicketConflict", err)
	}
	if st := mustState(t, r, "tk-1"); st.Ticket.MaxSpendBase != "10" {
		t.Fatalf("a conflicting record overwrote the ticket: %+v", st.Ticket)
	}
	mustIssue(t, r, ticket("tk-2"))
	if err := r.RecordIssued(ticket("tk-3")); !errors.Is(err, ErrTableFull) {
		t.Fatalf("err = %v, want ErrTableFull", err)
	}
}

func TestForgetDropsOnlyThatConnectionAndFreesRoom(t *testing.T) {
	r := newTestReconciler(t, Config{MaxTickets: 2})
	mustIssue(t, r, ticket("tk-1"))
	other := ticket("tk-2")
	other.ConnectionID = "conn-2"
	mustIssue(t, r, other)

	if n := r.Forget("conn-1"); n != 1 {
		t.Fatalf("Forget dropped %d, want 1", n)
	}
	if _, ok := r.State("tk-1"); ok {
		t.Fatal("tk-1 survived Forget")
	}
	if _, ok := r.State("tk-2"); !ok {
		t.Fatal("Forget dropped another connection's ticket")
	}
	mustIssue(t, r, ticket("tk-3"))
	wantOneFinding(t, r.MatchReceipt(receipt("rc-1", "tk-1", 1), t0.Add(time.Minute)), FindingUnknownTicket)
}

func TestFindingsAreBoundedAndTheOverflowIsCounted(t *testing.T) {
	r := newTestReconciler(t, Config{MaxFindings: 3})
	now := t0.Add(time.Minute)
	for i := 0; i < 5; i++ {
		got := r.MatchReceipt(receipt("rc-"+strconv.Itoa(i), "tk-unknown", 1), now)
		wantOneFinding(t, got, FindingUnknownTicket) // the caller still sees each one
	}
	kept, dropped := r.Findings()
	if len(kept) != 3 || dropped != 2 {
		t.Fatalf("kept %d, dropped %d; want 3 and 2", len(kept), dropped)
	}
	if kept[0].ReceiptID != "rc-0" || kept[2].ReceiptID != "rc-2" {
		t.Fatalf("kept the wrong findings: %+v", kept)
	}
}

func TestSweepVisitsTicketsInIDOrder(t *testing.T) {
	r := newTestReconciler(t, Config{})
	for _, id := range []string{"tk-c", "tk-a", "tk-b"} {
		mustIssue(t, r, ticket(id))
	}
	got := r.Sweep(t0.Add(time.Hour))
	if len(got) != 3 || got[0].TicketID != "tk-a" || got[1].TicketID != "tk-b" || got[2].TicketID != "tk-c" {
		t.Fatalf("sweep order = %+v", got)
	}
}

// packageImportAllowList is the import allow-list of every non-test file in this
// package. math/big is allowed by EXACT path only (Q506 T2: the cap check is in base units):
// big.Int arithmetic only; signing/crypto/hash packages stay forbidden. There is no wildcard:
// math/rand, crypto/*, golang.org/x/crypto/*, signing and key-holding packages are all refused.
var packageImportAllowList = map[string]bool{"errors": true, "fmt": true, "math/big": true, "sort": true, "sync": true, "time": true}

// Reconciliation is not enforcement (pivot §6.2): checking a ticket's or a
// receipt's signature belongs to the gateway and the resource. This pins the
// package's import list so no signing or crypto code can arrive unnoticed.
func TestPackageImportsNoSigningOrCryptoCode(t *testing.T) {
	allowed := packageImportAllowList
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		checked++
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("%s: import %s: %v", name, imp.Path.Value, err)
			}
			if !allowed[path] {
				t.Errorf("%s imports %q; reconciliation must not verify signatures or hold keys", name, path)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no source file was checked")
	}
}
