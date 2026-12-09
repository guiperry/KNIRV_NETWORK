package token

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/rental"
)

// The token is the rental store's Ender (rental.Store.End calls EndRental).
var _ rental.Ender = (*NRN)(nil)

// signRentalDepositHold signs a bond hold whose id carries the rentalHoldPrefix.
func (e *bondTestEnv) signRentalDepositHold(t *testing.T, holdID string, amount int64, expiry time.Time) (knirvsigning.BondHold, knirvsigning.SignedMessage) {
	t.Helper()
	if !strings.HasPrefix(holdID, rentalHoldPrefix) {
		t.Fatalf("rental deposit hold id %q must carry the %q prefix", holdID, rentalHoldPrefix)
	}
	return e.signBondHold(t, holdID, amount, expiry)
}

// openRentalDeposit places a rental deposit hold and returns its id.
func (e *bondTestEnv) openRentalDeposit(t *testing.T, name string, amount int64, expiry time.Time) string {
	t.Helper()
	holdID := rentalHoldPrefix + name
	hold, signed := e.signRentalDepositHold(t, holdID, amount, expiry)
	if err := e.nrn.RentalDepositHold(holdID, hold, signed, time.Now()); err != nil {
		t.Fatalf("rental deposit hold: %v", err)
	}
	return holdID
}

// balanceOf returns the escrow balance of the hold with the given id.
func (e *bondTestEnv) balanceOf(holdEscrowID string) int64 {
	return e.nrn.GetBalance(bondEscrowAddress(holdEscrowID)).Int64()
}

func (e *bondTestEnv) operatorBalance() int64 {
	return e.nrn.GetBalance(e.operatorKP.Address).Int64()
}

// --- Q407 clause 1: the owner cannot Release or ConsumeHold a renter's deposit ---

// TestRentalDepositRejectsRelease proves the root owner cannot release a renter's
// deposit: Release on a rental deposit hold is rejected even with a valid owner sig.
func TestRentalDepositRejectsRelease(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openRentalDeposit(t, "dep-1", 5_000, time.Now().Add(time.Hour))
	bootAddr := freshAddr(t)
	rel, relSigned := env.signBondRelease(t, holdID, "boot-chain-9", bootAddr)
	if err := env.nrn.Release(holdID, rel, relSigned, time.Now()); err == nil {
		t.Fatal("expected Release on a rental deposit hold to be rejected")
	}
	if got := env.balanceOf(holdID); got != 5_000 {
		t.Fatalf("escrow balance = %d, want 5000 (untouched)", got)
	}
	if got := env.nrn.GetBalance(bootAddr).Int64(); got != 0 {
		t.Fatalf("boot node balance = %d, want 0", got)
	}
}

// TestRentalDepositRejectsConsumeHold proves ConsumeHold cannot reserve a renter's
// deposit hold for a chain.
func TestRentalDepositRejectsConsumeHold(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openRentalDeposit(t, "dep-2", 5_000, time.Now().Add(time.Hour))
	if err := env.nrn.ConsumeHold(holdID, "chain-1", freshAddr(t)); err == nil {
		t.Fatal("expected ConsumeHold on a rental deposit hold to be rejected")
	}
	if st := env.nrn.bondHolds[holdID].Status; st != bondStatusPending {
		t.Fatalf("hold status = %q, want %q (unchanged)", st, bondStatusPending)
	}
}

// TestRentalDepositHoldRequiresPrefix proves a non-prefixed id is rejected, so a
// rental deposit can never be created without the durable rental mark.
func TestRentalDepositHoldRequiresPrefix(t *testing.T) {
	env := newBondTestEnv(t)
	hold, signed := env.signBondHold(t, "not-rental-1", 5_000, time.Now().Add(time.Hour))
	if err := env.nrn.RentalDepositHold("not-rental-1", hold, signed, time.Now()); err == nil {
		t.Fatal("expected RentalDepositHold with a non-prefixed id to fail")
	}
	if got := env.operatorBalance(); got != 100_000 {
		t.Fatalf("operator balance = %d, want 100000 (nothing escrowed)", got)
	}
}

// TestNonRentalHoldStillReleasable proves the Q407 guards do not change the normal
// bond-hold release path, and that EndRental cannot be used on a normal hold.
func TestNonRentalHoldStillReleasable(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := "hold-normal"
	hold, signed := env.signBondHold(t, holdID, 5_000, time.Now().Add(time.Hour))
	if err := env.nrn.Hold(holdID, hold, signed, time.Now()); err != nil {
		t.Fatalf("hold: %v", err)
	}
	if err := env.nrn.EndRental(holdID, "", time.Now()); err == nil {
		t.Fatal("expected EndRental on a non-rental hold to be rejected")
	}
	if got := env.balanceOf(holdID); got != 5_000 {
		t.Fatalf("escrow balance = %d, want 5000 (EndRental must not release a normal hold)", got)
	}
	bootAddr := freshAddr(t)
	rel, relSigned := env.signBondRelease(t, holdID, "boot-chain-9", bootAddr)
	if err := env.nrn.Release(holdID, rel, relSigned, time.Now()); err != nil {
		t.Fatalf("release: %v", err)
	}
	if got := env.nrn.GetBalance(bootAddr).Int64(); got != 5_000 {
		t.Fatalf("boot node balance = %d, want 5000", got)
	}
}

// --- Q407 clause 2 (owner decision Q450): EndRental releases the deposit AND
// closes the rental's spend hold ---

// TestEndRentalReleasesDepositAndClosesSpendHold proves both halves: the deposit
// goes back to the renter, and the linked spend hold is settled with its
// uncaptured remainder refunded. A capture after the end is rejected.
func TestEndRentalReleasesDepositAndClosesSpendHold(t *testing.T) {
	env := newBondTestEnv(t)
	depositID := env.openRentalDeposit(t, "dep-both", 8_000, time.Now().Add(time.Hour))
	spendID := env.openSpendHold(t, "conn-both", 100, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(spendID, "call-1", big.NewInt(30), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	// 100000 - 8000 (deposit) - 100 (spend cap) = 91900 while the rental runs.
	if got := env.operatorBalance(); got != 91_900 {
		t.Fatalf("operator balance during rental = %d, want 91900", got)
	}

	if err := env.nrn.EndRental(depositID, spendID, time.Now()); err != nil {
		t.Fatalf("end rental: %v", err)
	}

	if got := env.balanceOf(depositID); got != 0 {
		t.Fatalf("deposit escrow = %d, want 0 (deposit released)", got)
	}
	if st := env.nrn.bondHolds[depositID].Status; st != bondStatusReleased {
		t.Fatalf("deposit status = %q, want %q", st, bondStatusReleased)
	}
	sh, err := env.nrn.GetSpendHold(spendID)
	if err != nil {
		t.Fatalf("get spend hold: %v", err)
	}
	if sh.Status != spendStatusSettled {
		t.Fatalf("spend hold status = %q, want %q (closed)", sh.Status, spendStatusSettled)
	}
	if got := env.balanceOf(spendID); got != 0 {
		t.Fatalf("spend escrow = %d, want 0 (remainder refunded)", got)
	}
	if st := env.nrn.bondHolds[spendID].Status; st != bondStatusRefunded {
		t.Fatalf("spend hold's bond entry status = %q, want %q", st, bondStatusRefunded)
	}
	// Deposit 8000 back, remainder 70 back; only the 30 captured earlier is gone.
	if got := env.operatorBalance(); got != 99_970 {
		t.Fatalf("operator balance after end = %d, want 99970", got)
	}
	if err := env.nrn.Capture(spendID, "call-2", big.NewInt(1), time.Now()); !errors.Is(err, ErrSpendHoldClosed) {
		t.Fatalf("capture after end rental: want ErrSpendHoldClosed, got %v", err)
	}
}

// TestEndRentalWithoutSpendHoldReleasesDeposit proves a rental with no spend hold
// (empty link) ends cleanly: the deposit is returned and nothing else happens.
func TestEndRentalWithoutSpendHoldReleasesDeposit(t *testing.T) {
	env := newBondTestEnv(t)
	depositID := env.openRentalDeposit(t, "dep-only", 8_000, time.Now().Add(time.Hour))
	if err := env.nrn.EndRental(depositID, "", time.Now()); err != nil {
		t.Fatalf("end rental: %v", err)
	}
	if got := env.balanceOf(depositID); got != 0 {
		t.Fatalf("deposit escrow = %d, want 0", got)
	}
	if got := env.operatorBalance(); got != 100_000 {
		t.Fatalf("operator balance = %d, want 100000 (deposit returned)", got)
	}
}

// TestEndRentalCollectsNoPayment proves ending a rental takes no payment: no
// capture, no burn, no split and no fee. The total supply and every payment
// destination are unchanged, the renter gets back exactly the deposit plus the
// uncaptured remainder, and the only records written are refunds to the renter
// and the two status changes.
func TestEndRentalCollectsNoPayment(t *testing.T) {
	env := newBondTestEnv(t)
	depositID := env.openRentalDeposit(t, "dep-nopay", 8_000, time.Now().Add(time.Hour))
	spendID := env.openSpendHold(t, "conn-nopay", 1_000, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(spendID, "call-1", big.NewInt(400), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}

	payees := []string{"burn", "publisher", "host", "proctor"}
	before := map[string]int64{}
	for _, role := range payees {
		before[role] = env.nrn.GetBalance(spendSplitAddr(role)).Int64()
	}
	ownerBefore := env.nrn.GetBalance(env.nrn.Owner()).Int64()
	supplyBefore := env.nrn.TotalSupply().Int64()
	operatorBefore := env.operatorBalance()
	recordsBefore := len(env.recorded)

	if err := env.nrn.EndRental(depositID, spendID, time.Now()); err != nil {
		t.Fatalf("end rental: %v", err)
	}

	for _, role := range payees {
		if got := env.nrn.GetBalance(spendSplitAddr(role)).Int64(); got != before[role] {
			t.Fatalf("%s balance changed by end rental: %d -> %d", role, before[role], got)
		}
	}
	if got := env.nrn.GetBalance(env.nrn.Owner()).Int64(); got != ownerBefore {
		t.Fatalf("owner balance changed by end rental: %d -> %d", ownerBefore, got)
	}
	if got := env.nrn.TotalSupply().Int64(); got != supplyBefore {
		t.Fatalf("total supply changed by end rental: %d -> %d (nothing may be burned)", supplyBefore, got)
	}
	// Exactly deposit (8000) + uncaptured remainder (1000 - 400 = 600).
	if got := env.operatorBalance() - operatorBefore; got != 8_600 {
		t.Fatalf("renter received %d, want 8600 (deposit + uncaptured remainder, nothing withheld)", got)
	}
	sh, _ := env.nrn.GetSpendHold(spendID)
	if sh.Spent.Cmp(big.NewInt(400)) != 0 || len(sh.Captures) != 1 {
		t.Fatalf("end rental changed the captures: spent %s, %d captures; want 400 and 1", sh.Spent, len(sh.Captures))
	}

	operator := env.operatorKP.Address.String()
	written := env.recorded[recordsBefore:]
	if len(written) != 5 {
		t.Fatalf("end rental wrote %d records, want 5", len(written))
	}
	for _, r := range written {
		switch r.Kind {
		case ledger.KindTokenTransfer:
			var tr ledger.TokenTransfer
			if err := json.Unmarshal(r.Payload, &tr); err != nil {
				t.Fatalf("decode transfer: %v", err)
			}
			if tr.To != operator {
				t.Fatalf("end rental transferred %s to %s; every transfer must go back to the renter %s", tr.Amount, tr.To, operator)
			}
		case ledger.KindBondRelease, ledger.KindSpendSettle:
		default:
			t.Fatalf("end rental wrote a %q record; it must not capture or charge anything", r.Kind)
		}
	}
}

// TestEndRentalIdempotent proves a second EndRental is a no-op: it returns nil,
// writes no record and releases nothing a second time.
func TestEndRentalIdempotent(t *testing.T) {
	env := newBondTestEnv(t)
	depositID := env.openRentalDeposit(t, "dep-idem", 5_000, time.Now().Add(time.Hour))
	spendID := env.openSpendHold(t, "conn-idem", 100, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(spendID, "call-1", big.NewInt(10), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	if err := env.nrn.EndRental(depositID, spendID, time.Now()); err != nil {
		t.Fatalf("end rental: %v", err)
	}
	balanceAfterFirst := env.operatorBalance()
	recordsAfterFirst := len(env.recorded)
	if balanceAfterFirst != 99_990 {
		t.Fatalf("operator balance after first end = %d, want 99990", balanceAfterFirst)
	}

	for i := 0; i < 2; i++ {
		if err := env.nrn.EndRental(depositID, spendID, time.Now()); err != nil {
			t.Fatalf("repeat end rental %d: %v", i+1, err)
		}
	}
	if got := env.operatorBalance(); got != balanceAfterFirst {
		t.Fatalf("operator balance after repeat = %d, want %d (no double release)", got, balanceAfterFirst)
	}
	if got := len(env.recorded); got != recordsAfterFirst {
		t.Fatalf("repeat end rental wrote %d records, want 0", got-recordsAfterFirst)
	}
	if got := env.balanceOf(depositID) + env.balanceOf(spendID); got != 0 {
		t.Fatalf("escrows hold %d after repeat, want 0", got)
	}
}

// TestEndRentalIsOneAtomicBatch proves the order question cannot arise: the
// deposit release and the spend-hold close are committed as ONE ledger batch, so
// the close cannot fail after the deposit was released.
func TestEndRentalIsOneAtomicBatch(t *testing.T) {
	env := newBondTestEnv(t)
	depositID := env.openRentalDeposit(t, "dep-batch", 5_000, time.Now().Add(time.Hour))
	spendID := env.openSpendHold(t, "conn-batch", 100, time.Now().Add(time.Hour))

	var batches [][]ledger.BatchEntry
	env.nrn.SetRecorder(nil)
	env.nrn.SetRecorderBatch(func(entries []ledger.BatchEntry) error {
		batches = append(batches, entries)
		return nil
	})
	if err := env.nrn.EndRental(depositID, spendID, time.Now()); err != nil {
		t.Fatalf("end rental: %v", err)
	}
	if len(batches) != 1 {
		t.Fatalf("end rental committed %d batches, want exactly 1", len(batches))
	}
	var kinds []string
	for _, e := range batches[0] {
		kinds = append(kinds, e.Kind)
	}
	want := []string{
		ledger.KindTokenTransfer, ledger.KindBondRelease, // deposit back, deposit released
		ledger.KindTokenTransfer, ledger.KindBondRelease, // remainder back, spend escrow entry finished
		ledger.KindSpendSettle, // spend hold settled
	}
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Fatalf("batch kinds = %v, want %v", kinds, want)
	}
}

// TestEndRentalRecorderFailureChangesNothingThenRetrySucceeds is the failure and
// retry rule: when the durable write fails, NEITHER the deposit NOR the spend hold
// changes (no half-ended rental), and a plain retry then ends the rental in full.
func TestEndRentalRecorderFailureChangesNothingThenRetrySucceeds(t *testing.T) {
	env := newBondTestEnv(t)
	depositID := env.openRentalDeposit(t, "dep-fail", 5_000, time.Now().Add(time.Hour))
	spendID := env.openSpendHold(t, "conn-fail", 100, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(spendID, "call-1", big.NewInt(40), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}

	env.setFailingBatchRecorder()
	if err := env.nrn.EndRental(depositID, spendID, time.Now()); err == nil {
		t.Fatal("expected end rental to fail when the batch recorder fails")
	}
	if got := env.balanceOf(depositID); got != 5_000 {
		t.Fatalf("deposit escrow = %d, want 5000 (failed end must not release the deposit)", got)
	}
	if st := env.nrn.bondHolds[depositID].Status; st != bondStatusPending {
		t.Fatalf("deposit status = %q, want %q", st, bondStatusPending)
	}
	if got := env.balanceOf(spendID); got != 60 {
		t.Fatalf("spend escrow = %d, want 60 (failed end must not refund the remainder)", got)
	}
	sh, _ := env.nrn.GetSpendHold(spendID)
	if sh.Status != spendStatusCapturedPartial {
		t.Fatalf("spend hold status = %q, want %q (still open)", sh.Status, spendStatusCapturedPartial)
	}
	if got := env.operatorBalance(); got != 94_900 {
		t.Fatalf("operator balance = %d, want 94900 (unchanged)", got)
	}

	// Retry once the ledger accepts writes again.
	env.nrn.SetRecorderBatch(nil)
	if err := env.nrn.EndRental(depositID, spendID, time.Now()); err != nil {
		t.Fatalf("retry end rental: %v", err)
	}
	if got := env.balanceOf(depositID) + env.balanceOf(spendID); got != 0 {
		t.Fatalf("escrows hold %d after retry, want 0 (nothing stranded)", got)
	}
	sh, _ = env.nrn.GetSpendHold(spendID)
	if sh.Status != spendStatusSettled {
		t.Fatalf("spend hold status after retry = %q, want %q", sh.Status, spendStatusSettled)
	}
	if got := env.operatorBalance(); got != 99_960 {
		t.Fatalf("operator balance after retry = %d, want 99960", got)
	}
}

// TestEndRentalClosesSpendHoldWhenDepositAlreadySwept covers the one state where
// the two halves are apart: the deposit already went back through the Q408 expiry
// sweep while the spend hold is still open. EndRental then closes the spend hold
// and does not send the deposit a second time.
func TestEndRentalClosesSpendHoldWhenDepositAlreadySwept(t *testing.T) {
	env := newBondTestEnv(t)
	depositID := env.openRentalDeposit(t, "dep-swept", 5_000, time.Now().Add(time.Hour))
	spendID := env.openSpendHold(t, "conn-swept", 100, time.Now().Add(3*time.Hour))
	if err := env.nrn.Capture(spendID, "call-1", big.NewInt(25), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	// Past the deposit's expiry, before the spend hold's.
	later := time.Now().Add(2 * time.Hour)
	swept, err := env.nrn.RefundExpiredHolds(later)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if swept != 1 {
		t.Fatalf("swept = %d, want 1 (the deposit only)", swept)
	}
	if got := env.operatorBalance(); got != 99_900 {
		t.Fatalf("operator balance after sweep = %d, want 99900", got)
	}

	if err := env.nrn.EndRental(depositID, spendID, later); err != nil {
		t.Fatalf("end rental after sweep: %v", err)
	}
	sh, _ := env.nrn.GetSpendHold(spendID)
	if sh.Status != spendStatusSettled {
		t.Fatalf("spend hold status = %q, want %q", sh.Status, spendStatusSettled)
	}
	if st := env.nrn.bondHolds[depositID].Status; st != bondStatusRefunded {
		t.Fatalf("deposit status = %q, want %q (left as the sweep set it)", st, bondStatusRefunded)
	}
	// Remainder 75 back; the deposit is not sent twice.
	if got := env.operatorBalance(); got != 99_975 {
		t.Fatalf("operator balance = %d, want 99975", got)
	}
}

// TestEndRentalUnknownSpendHoldReleasesNothing proves a wrong link fails closed:
// the deposit is not released when the named spend hold does not exist, so the
// rental is never half-ended with a spend hold left behind.
func TestEndRentalUnknownSpendHoldReleasesNothing(t *testing.T) {
	env := newBondTestEnv(t)
	depositID := env.openRentalDeposit(t, "dep-unknown", 5_000, time.Now().Add(time.Hour))
	err := env.nrn.EndRental(depositID, "spend:no-such-connection", time.Now())
	if !errors.Is(err, ErrSpendHoldUnknown) {
		t.Fatalf("want ErrSpendHoldUnknown, got %v", err)
	}
	if got := env.balanceOf(depositID); got != 5_000 {
		t.Fatalf("deposit escrow = %d, want 5000 (nothing released)", got)
	}
}

// TestEndRentalRejectsAnotherRentersSpendHold proves ending a rental cannot close
// a spend hold that belongs to a different operator.
func TestEndRentalRejectsAnotherRentersSpendHold(t *testing.T) {
	env := newBondTestEnv(t)
	depositID := env.openRentalDeposit(t, "dep-foreign", 5_000, time.Now().Add(time.Hour))

	otherKP, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	env.nrn.balances[otherKP.Address] = big.NewInt(1_000)
	otherSpendID := spendHoldID("conn-foreign")
	hold, signed := env.signBondHoldWith(t, otherKP, otherSpendID, 100, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHold("conn-foreign", otherSpendID, hold, signed, time.Now()); err != nil {
		t.Fatalf("other operator's spend hold: %v", err)
	}

	if err := env.nrn.EndRental(depositID, otherSpendID, time.Now()); err == nil {
		t.Fatal("expected end rental naming another operator's spend hold to be rejected")
	}
	if got := env.balanceOf(depositID); got != 5_000 {
		t.Fatalf("deposit escrow = %d, want 5000 (nothing released)", got)
	}
	sh, _ := env.nrn.GetSpendHold(otherSpendID)
	if sh.Status != spendStatusPending {
		t.Fatalf("other operator's spend hold status = %q, want %q (untouched)", sh.Status, spendStatusPending)
	}
	if got := env.nrn.GetBalance(otherKP.Address).Int64(); got != 900 {
		t.Fatalf("other operator balance = %d, want 900 (untouched)", got)
	}
}

// TestEndRentalAfterRestartClosesSpendHold proves the end still works on a
// restarted Oracle: the ledger is replayed, the token is hydrated (bond holds and
// spend holds), and EndRental then releases the deposit and closes the spend hold.
// The end itself replays cleanly too.
func TestEndRentalAfterRestartClosesSpendHold(t *testing.T) {
	env := newBondTestEnv(t)
	depositID := env.openRentalDeposit(t, "dep-restart", 5_000, time.Now().Add(time.Hour))
	spendID := env.openSpendHold(t, "conn-restart", 100, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(spendID, "call-1", big.NewInt(20), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}

	opMint, _ := json.Marshal(ledger.TokenMint{To: env.operatorKP.Address.String(), Amount: "100000"})
	mint := ledger.Record{Seq: 0, Kind: ledger.KindTokenMint, Payload: opMint}
	state, err := ledger.Replay(append([]ledger.Record{mint}, env.recorded...))
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	ownerHex := hex.EncodeToString(ethcrypto.FromECDSA(env.ownerKP.PrivateKey))
	restarted, err := NewNRN("NRN", "NRN", big.NewInt(1_000_000_000), big.NewInt(2_000_000_000), ownerHex)
	if err != nil {
		t.Fatal(err)
	}
	restarted.SetRootRegistryID(env.rootRegistryID)
	balances := map[string]*big.Int{}
	for addr, raw := range state.Balances {
		b, ok := new(big.Int).SetString(raw, 10)
		if !ok {
			t.Fatalf("bad balance %q", raw)
		}
		balances[addr] = b
	}
	if err := restarted.Hydrate(env.nrn.ChainID(), env.nrn.Owner().String(), env.nrn.TotalSupply(), balances, state.Nonces, state.Registered, state.Bonds); err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	if err := restarted.HydrateSpendHolds(state.SpendHolds); err != nil {
		t.Fatalf("hydrate spend holds: %v", err)
	}
	sh, err := restarted.GetSpendHold(spendID)
	if err != nil {
		t.Fatalf("restarted token lost the spend hold: %v", err)
	}
	if sh.Spent.Cmp(big.NewInt(20)) != 0 || sh.Cap.Cmp(big.NewInt(100)) != 0 || sh.Status != spendStatusCapturedPartial {
		t.Fatalf("restarted spend hold = spent %s cap %s status %q, want 20/100/%q", sh.Spent, sh.Cap, sh.Status, spendStatusCapturedPartial)
	}

	var endRecords []ledger.Record
	restarted.SetRecorder(func(kind string, payload any) error {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		endRecords = append(endRecords, ledger.Record{Kind: kind, Payload: raw})
		return nil
	})
	if err := restarted.EndRental(depositID, spendID, time.Now()); err != nil {
		t.Fatalf("end rental after restart: %v", err)
	}
	if got := restarted.GetBalance(env.operatorKP.Address).Int64(); got != 99_980 {
		t.Fatalf("operator balance after restart end = %d, want 99980", got)
	}
	if got := restarted.GetBalance(bondEscrowAddress(depositID)).Int64() + restarted.GetBalance(bondEscrowAddress(spendID)).Int64(); got != 0 {
		t.Fatalf("escrows hold %d after restart end, want 0", got)
	}

	// The end replays to the same result.
	all := append(append([]ledger.Record{mint}, env.recorded...), endRecords...)
	final, err := ledger.Replay(all)
	if err != nil {
		t.Fatalf("replay with end rental: %v", err)
	}
	if st := final.Bonds[depositID].Status; st != ledger.BondStatusReleased {
		t.Fatalf("replayed deposit status = %q, want %q", st, ledger.BondStatusReleased)
	}
	if st := final.SpendHolds[spendID].Status; st != ledger.SpendStatusSettled {
		t.Fatalf("replayed spend hold status = %q, want %q", st, ledger.SpendStatusSettled)
	}
	if got := final.Balances[env.operatorKP.Address.String()]; got != "99980" {
		t.Fatalf("replayed operator balance = %q, want 99980", got)
	}
}

// TestSweepAfterEndRentalSkipsClosedHolds proves an ended rental leaves nothing
// for the expiry sweep to trip over: after the deposit and the spend hold have
// both expired, the sweep refunds nothing and returns no error.
func TestSweepAfterEndRentalSkipsClosedHolds(t *testing.T) {
	env := newBondTestEnv(t)
	depositID := env.openRentalDeposit(t, "dep-then-sweep", 5_000, time.Now().Add(time.Hour))
	spendID := env.openSpendHold(t, "conn-then-sweep", 100, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(spendID, "call-1", big.NewInt(30), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	if err := env.nrn.EndRental(depositID, spendID, time.Now()); err != nil {
		t.Fatalf("end rental: %v", err)
	}
	swept, err := env.nrn.RefundExpiredHolds(time.Now().Add(2 * time.Hour))
	if err != nil {
		t.Fatalf("sweep after end rental: %v", err)
	}
	if swept != 0 {
		t.Fatalf("swept = %d, want 0 (ended rental has nothing left to sweep)", swept)
	}
	if got := env.operatorBalance(); got != 99_970 {
		t.Fatalf("operator balance = %d, want 99970 (no double refund)", got)
	}
}

// --- Q408: expiry-driven sweep of unreturned rental deposits ---

// TestRefundExpiredHoldsSweepsRentalDeposit proves an unreturned rental deposit
// past its expiry is swept once back to the renter.
func TestRefundExpiredHoldsSweepsRentalDeposit(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openRentalDeposit(t, "dep-sweep", 6_000, time.Now().Add(time.Hour))
	n, err := env.nrn.RefundExpiredHolds(time.Now().Add(2 * time.Hour))
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if n != 1 {
		t.Fatalf("swept = %d, want 1", n)
	}
	if got := env.balanceOf(holdID); got != 0 {
		t.Fatalf("escrow balance = %d, want 0 (swept)", got)
	}
	if got := env.operatorBalance(); got != 100_000 {
		t.Fatalf("renter balance = %d, want 100000 (deposit returned)", got)
	}
	if st := env.nrn.bondHolds[holdID].Status; st != bondStatusRefunded {
		t.Fatalf("hold status = %q, want %q", st, bondStatusRefunded)
	}
}

// TestRefundExpiredHoldsSkipsActiveRentalDeposit proves an unexpired (active)
// rental deposit is never swept.
func TestRefundExpiredHoldsSkipsActiveRentalDeposit(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openRentalDeposit(t, "dep-active", 5_000, time.Now().Add(time.Hour))
	n, err := env.nrn.RefundExpiredHolds(time.Now())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if n != 0 {
		t.Fatalf("swept = %d, want 0 (active rental not swept)", n)
	}
	if got := env.balanceOf(holdID); got != 5_000 {
		t.Fatalf("escrow balance = %d, want 5000 (untouched)", got)
	}
	if st := env.nrn.bondHolds[holdID].Status; st != bondStatusPending {
		t.Fatalf("hold status = %q, want %q (unchanged)", st, bondStatusPending)
	}
}

// TestRefundExpiredHoldsNoDoubleSweep proves a second sweep does not double-send,
// and that an EndRental after the sweep does not send the deposit again either.
func TestRefundExpiredHoldsNoDoubleSweep(t *testing.T) {
	env := newBondTestEnv(t)
	holdID := env.openRentalDeposit(t, "dep-double", 6_000, time.Now().Add(time.Hour))
	later := time.Now().Add(2 * time.Hour)
	first, err := env.nrn.RefundExpiredHolds(later)
	if err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	if first != 1 {
		t.Fatalf("first sweep = %d, want 1", first)
	}
	second, err := env.nrn.RefundExpiredHolds(later)
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if second != 0 {
		t.Fatalf("second sweep = %d, want 0 (no double send)", second)
	}
	if err := env.nrn.EndRental(holdID, "", later); err != nil {
		t.Fatalf("end rental after sweep: %v", err)
	}
	if got := env.operatorBalance(); got != 100_000 {
		t.Fatalf("renter balance = %d, want 100000 (single return)", got)
	}
}
