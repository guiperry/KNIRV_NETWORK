package token

// T-235 K1a: issued spend-ticket index tests (design v2-R1, v2.1-n1).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

var errSignerDown = errors.New("synthetic root signer failure")

// failingSigner refuses every signature (a remote root signer that is down).
type failingSigner struct {
	knirvsigning.RemoteSigner
}

func (failingSigner) SignMessage(context.Context, knirvsigning.MessageEnvelope) (knirvsigning.SignedMessage, error) {
	return knirvsigning.SignedMessage{}, errSignerDown
}

// blockingSigner signs only after release is closed, and reports entry.
type blockingSigner struct {
	knirvsigning.RemoteSigner
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingSigner) SignMessage(ctx context.Context, env knirvsigning.MessageEnvelope) (knirvsigning.SignedMessage, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return b.RemoteSigner.SignMessage(ctx, env)
}

func ticketReq(id string, maxSpend uint64) knirvsigning.ResourceTicket {
	req := spendTicketRequest(maxSpend)
	req.TicketID = id
	return req
}

// replayRecorded replays the env's recorded ledger records (after the operator's
// initial funding, as TestSpendFailoverReplay does).
func replayRecorded(t *testing.T, env *bondTestEnv) *ledger.State {
	t.Helper()
	opMint, err := json.Marshal(ledger.TokenMint{To: env.operatorKP.Address.String(), Amount: "100000"})
	if err != nil {
		t.Fatal(err)
	}
	records := append([]ledger.Record{{Seq: 0, Kind: ledger.KindTokenMint, Payload: opMint}}, env.recorded...)
	state, err := ledger.Replay(records)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	return state
}

func countKind(env *bondTestEnv, kind string) int {
	n := 0
	for _, r := range env.recorded {
		if r.Kind == kind {
			n++
		}
	}
	return n
}

// The index row and the signed mark are durable: a replay rebuilds the row as
// "issued" with the signature digest, and a root hydrated from it accepts the
// ticket for capture and refuses its id for a new ticket.
func TestIssuedTicketIndexSurvivesReplay(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-idx", 1_000, time.Now().Add(time.Hour))
	signer := spendTicketSigner(t)
	now := time.Now()
	rec, err := env.nrn.IssueSpendTicket(context.Background(), signer, ritChain, spendTicketEpoch, holdID, ticketReq("tkt-idx-1", 600), now, time.Minute)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	state := replayRecorded(t, env)
	row, ok := state.SpendTickets["tkt-idx-1"]
	if !ok {
		t.Fatal("replayed state has no index row for the issued ticket")
	}
	sum := sha256.Sum256(rec.Signed.Signature)
	if row.State != ledger.SpendTicketStateIssued || row.SignatureSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("replayed row state=%q digest=%q, want issued with the signature digest", row.State, row.SignatureSHA256)
	}
	if row.HoldID != holdID || row.ConnectionID != "conn-idx" || row.MaxSpendBaseUnits != "600" ||
		row.Resource != rec.Ticket.Resource || row.Action != rec.Ticket.Action || int64(row.ExpiresAtUnix) != rec.Ticket.ExpiresAtUnix {
		t.Fatalf("replayed row %+v does not match the signed ticket %+v", row, rec.Ticket)
	}

	// A promoted root hydrated from the replayed state.
	env2 := newBondTestEnv(t)
	if err := env2.nrn.HydrateSpendHolds(state.SpendHolds); err != nil {
		t.Fatalf("hydrate holds: %v", err)
	}
	if err := env2.nrn.HydrateSpendTickets(state.SpendTickets); err != nil {
		t.Fatalf("hydrate tickets: %v", err)
	}
	view, err := env2.nrn.SpendTicketForCapture("tkt-idx-1")
	if err != nil {
		t.Fatalf("hydrated root refuses the issued ticket: %v", err)
	}
	if view.MaxSpend.Cmp(big.NewInt(600)) != 0 || view.HoldID != holdID {
		t.Fatalf("hydrated root view %+v, want max spend 600 on %s", view, holdID)
	}
	counting := newCountingSigner(t)
	if _, err := env2.nrn.IssueSpendTicket(context.Background(), counting, ritChain, spendTicketEpoch, holdID, ticketReq("tkt-idx-1", 10), now, time.Minute); !errors.Is(err, ErrSpendTicketIDUsed) {
		t.Fatalf("hydrated root re-issued a used ticket id: %v, want ErrSpendTicketIDUsed", err)
	}
	if counting.signs != 0 {
		t.Fatalf("hydrated root called the signer %d times for a used id", counting.signs)
	}
}

// A failed signature leaves the row "issuing", bound to the ticket window. The
// row never backs a capture and its id cannot be signed later.
func TestSignFailLeavesIssuingRowThatExpires(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-signfail", 1_000, time.Now().Add(time.Hour))
	now := time.Now()
	_, err := env.nrn.IssueSpendTicket(context.Background(), failingSigner{spendTicketSigner(t)}, ritChain, spendTicketEpoch, holdID, ticketReq("tkt-fail-1", 50), now, time.Minute)
	if !errors.Is(err, errSignerDown) {
		t.Fatalf("issue with a failing signer: %v, want the signer error", err)
	}
	view, err := env.nrn.GetSpendTicket("tkt-fail-1")
	if err != nil {
		t.Fatalf("no index row after a failed sign: %v", err)
	}
	if view.State != ledger.SpendTicketStateIssuing {
		t.Fatalf("row state after a failed sign = %q, want %q", view.State, ledger.SpendTicketStateIssuing)
	}
	if view.ExpiresAtUnix != uint64(now.Add(time.Minute).Unix()) {
		t.Fatalf("issuing row expiry = %d, want the ticket window end %d", view.ExpiresAtUnix, now.Add(time.Minute).Unix())
	}
	if _, err := env.nrn.SpendTicketForCapture("tkt-fail-1"); !errors.Is(err, ErrSpendTicketNotIssued) {
		t.Fatalf("issuing row accepted for capture: %v, want ErrSpendTicketNotIssued", err)
	}
	if _, err := env.nrn.SpendTicketForCapture("tkt-never"); !errors.Is(err, ErrSpendTicketUnknown) {
		t.Fatalf("unknown ticket accepted for capture: %v, want ErrSpendTicketUnknown", err)
	}
	counting := newCountingSigner(t)
	if _, err := env.nrn.IssueSpendTicket(context.Background(), counting, ritChain, spendTicketEpoch, holdID, ticketReq("tkt-fail-1", 50), now, time.Minute); !errors.Is(err, ErrSpendTicketIDUsed) || counting.signs != 0 {
		t.Fatalf("retry of a failed id: err=%v signs=%d, want ErrSpendTicketIDUsed and no signature", err, counting.signs)
	}
	state := replayRecorded(t, env)
	if row := state.SpendTickets["tkt-fail-1"]; row.State != ledger.SpendTicketStateIssuing {
		t.Fatalf("replayed row state after a failed sign = %q, want %q", row.State, ledger.SpendTicketStateIssuing)
	}
}

// The signer succeeds but the signed mark cannot be recorded (store error or a
// crash between the two records): the ticket is not returned and never becomes
// capturable, live or after replay.
func TestCrashBetweenIndexAndSignedFailsClosed(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-crash", 1_000, time.Now().Add(time.Hour))
	storeDown := errors.New("synthetic ledger store failure")
	env.nrn.SetRecorder(func(kind string, payload any) error {
		if kind == ledger.KindSpendTicketSigned {
			return storeDown
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		env.recorded = append(env.recorded, ledger.Record{Seq: uint64(len(env.recorded) + 1), Kind: kind, Payload: raw})
		return nil
	})
	rec, err := env.nrn.IssueSpendTicket(context.Background(), spendTicketSigner(t), ritChain, spendTicketEpoch, holdID, ticketReq("tkt-crash-1", 40), time.Now(), time.Minute)
	if !errors.Is(err, storeDown) {
		t.Fatalf("ticket returned although the signed mark was not recorded: err=%v", err)
	}
	if rec.Ticket.TicketID != "" || len(rec.Signed.Signature) != 0 {
		t.Fatalf("ticket returned although the signed mark was not recorded: %+v", rec.Ticket)
	}
	if _, err := env.nrn.SpendTicketForCapture("tkt-crash-1"); !errors.Is(err, ErrSpendTicketNotIssued) {
		t.Fatalf("unmarked ticket accepted for capture: %v, want ErrSpendTicketNotIssued", err)
	}
	state := replayRecorded(t, env)
	if row := state.SpendTickets["tkt-crash-1"]; row.State != ledger.SpendTicketStateIssuing {
		t.Fatalf("replayed unmarked row state = %q, want %q", row.State, ledger.SpendTicketStateIssuing)
	}
}

// v2.1-n1: n.mu is released before the signer call. While one ticket's signer
// blocks, a hold read, a capture and a second ticket on the same hold complete.
func TestSignerCallOutsideLock(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-lock", 1_000, time.Now().Add(time.Hour))
	blocker := &blockingSigner{RemoteSigner: spendTicketSigner(t), entered: make(chan struct{}), release: make(chan struct{})}
	now := time.Now()
	type result struct {
		rec knirvsigning.ResourceTicketRecord
		err error
	}
	first := make(chan result, 1)
	go func() {
		rec, err := env.nrn.IssueSpendTicket(context.Background(), blocker, ritChain, spendTicketEpoch, holdID, ticketReq("tkt-lock-1", 100), now, time.Minute)
		first <- result{rec, err}
	}()
	select {
	case <-blocker.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("signer never called")
	}
	second := spendTicketSigner(t)
	done := make(chan error, 1)
	go func() {
		if _, err := env.nrn.GetSpendHold(holdID); err != nil {
			done <- fmt.Errorf("get hold: %w", err)
			return
		}
		if err := env.nrn.Capture(holdID, "call-lock", big.NewInt(5), time.Now()); err != nil {
			done <- fmt.Errorf("capture: %w", err)
			return
		}
		_, err := env.nrn.IssueSpendTicket(context.Background(), second, ritChain, spendTicketEpoch, holdID, ticketReq("tkt-lock-2", 100), now, time.Minute)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("work on the hold while the signer is blocked: %v", err)
		}
	case <-time.After(5 * time.Second):
		close(blocker.release)
		t.Fatal("hold read, capture and a second ticket were blocked while the signer was running (n.mu held across the signer call)")
	}
	close(blocker.release)
	select {
	case r := <-first:
		if r.err != nil {
			t.Fatalf("blocked ticket after release: %v", r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("blocked ticket never finished")
	}
	for _, id := range []string{"tkt-lock-1", "tkt-lock-2"} {
		if _, err := env.nrn.SpendTicketForCapture(id); err != nil {
			t.Fatalf("%s not issued: %v", id, err)
		}
	}
}

// Ticket ids are single use: a second issue with a used id is refused before
// the signer, whatever its other fields.
func TestTicketIDSingleUse(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-once", 1_000, time.Now().Add(time.Hour))
	signer := newCountingSigner(t)
	ctx := context.Background()
	now := time.Now()
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, ticketReq("tkt-once", 10), now, time.Minute); err != nil {
		t.Fatalf("first issue: %v", err)
	}
	for _, req := range []knirvsigning.ResourceTicket{ticketReq("tkt-once", 10), ticketReq("tkt-once", 20)} {
		if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, req, now, time.Minute); !errors.Is(err, ErrSpendTicketIDUsed) {
			t.Fatalf("second issue with a used id: %v, want ErrSpendTicketIDUsed", err)
		}
	}
	if signer.signs != 1 {
		t.Fatalf("signer calls = %d, want 1 (used ids never reach the signer)", signer.signs)
	}
	if n := countKind(env, ledger.KindSpendTicketIndex); n != 1 {
		t.Fatalf("index records = %d, want 1", n)
	}
}

// Concurrent issues of one ticket id: exactly one wins.
func TestConcurrentSameTicketIDOneWins(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-race", 1_000, time.Now().Add(time.Hour))
	now := time.Now()
	signer := spendTicketSigner(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, used := 0, 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := env.nrn.IssueSpendTicket(context.Background(), signer, ritChain, spendTicketEpoch, holdID, ticketReq("tkt-race", 10), now, time.Minute)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrSpendTicketIDUsed):
				used++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok != 1 || used != 19 {
		t.Fatalf("concurrent same id: %d issued, %d refused, want 1 and 19", ok, used)
	}
}

// The index row carries exactly what the signed ticket is bound to, including
// the expiry clamped to the hold's own expiry.
func TestIndexRowBoundToTicketWindow(t *testing.T) {
	env := newBondTestEnv(t)
	now := time.Now()
	holdExpiry := now.Add(2 * time.Minute)
	holdID := env.openSpendHold(t, "conn-window", 1_000, holdExpiry)
	rec, err := env.nrn.IssueSpendTicket(context.Background(), spendTicketSigner(t), ritChain, spendTicketEpoch, holdID, ticketReq("tkt-window", 70), now, knirvsigning.MaxResourceTicketLifetime)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	view, err := env.nrn.SpendTicketForCapture("tkt-window")
	if err != nil {
		t.Fatalf("issued ticket: %v", err)
	}
	if view.ExpiresAtUnix != uint64(holdExpiry.Unix()) || rec.Ticket.ExpiresAtUnix != holdExpiry.Unix() {
		t.Fatalf("row expiry %d / ticket expiry %d, want both clamped to the hold expiry %d", view.ExpiresAtUnix, rec.Ticket.ExpiresAtUnix, holdExpiry.Unix())
	}
	if view.ConnectionID != rec.Ticket.ConnectionID || view.ConnectionID != "conn-window" || view.Resource != rec.Ticket.Resource || view.Action != rec.Ticket.Action || view.MaxSpend.Uint64() != rec.Ticket.MaxSpendNRN {
		t.Fatalf("row %+v does not match the signed ticket %+v", view, rec.Ticket)
	}
	view.MaxSpend.SetInt64(1)
	again, err := env.nrn.GetSpendTicket("tkt-window")
	if err != nil || again.MaxSpend.Int64() != 70 {
		t.Fatalf("view aliases the index row: %v %v", again, err)
	}
}

// A refused ticket request writes no index row and does not burn the id.
func TestIssueRefusalWritesNoIndexRow(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openSpendHold(t, "conn-refuse", 100, time.Now().Add(time.Hour))
	signer := newCountingSigner(t)
	ctx := context.Background()
	now := time.Now()
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, ticketReq("tkt-refuse", 101), now, time.Minute); !errors.Is(err, ErrSpendTicketOverHold) {
		t.Fatalf("over the hold: %v, want ErrSpendTicketOverHold", err)
	}
	other := ticketReq("tkt-refuse", 10)
	other.ConnectionID = "conn-other"
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, other, now, time.Minute); !errors.Is(err, ErrSpendHoldMismatch) {
		t.Fatalf("other connection: %v, want ErrSpendHoldMismatch", err)
	}
	if n := countKind(env, ledger.KindSpendTicketIndex); n != 0 {
		t.Fatalf("refused requests wrote %d index records, want 0", n)
	}
	if _, err := env.nrn.GetSpendTicket("tkt-refuse"); !errors.Is(err, ErrSpendTicketUnknown) {
		t.Fatalf("refused request left an index row: %v", err)
	}
	if _, err := env.nrn.IssueSpendTicket(ctx, signer, ritChain, spendTicketEpoch, holdID, ticketReq("tkt-refuse", 10), now, time.Minute); err != nil {
		t.Fatalf("id after refusals: %v (a refusal must not burn the id)", err)
	}
}

// Hydrate refuses a malformed row instead of guessing.
func TestHydrateSpendTicketsRefusesBadRows(t *testing.T) {
	env := newBondTestEnv(t)
	good := ledger.SpendTicketState{TicketID: "t1", HoldID: "h", MaxSpendBaseUnits: "5", ExpiresAtUnix: 9, State: ledger.SpendTicketStateIssued}
	cases := map[string]func(*ledger.SpendTicketState){
		"zero max spend": func(s *ledger.SpendTicketState) { s.MaxSpendBaseUnits = "0" },
		"bad max spend":  func(s *ledger.SpendTicketState) { s.MaxSpendBaseUnits = "1e3" },
		"unknown state":  func(s *ledger.SpendTicketState) { s.State = "spent" },
		"id mismatch":    func(s *ledger.SpendTicketState) { s.TicketID = "t2" },
	}
	for name, mutate := range cases {
		row := good
		mutate(&row)
		if err := env.nrn.HydrateSpendTickets(map[string]ledger.SpendTicketState{"t1": row}); err == nil {
			t.Errorf("%s: hydrate accepted a bad row", name)
		}
	}
	if err := env.nrn.HydrateSpendTickets(map[string]ledger.SpendTicketState{"t1": good}); err != nil {
		t.Fatalf("good row: %v", err)
	}
}
