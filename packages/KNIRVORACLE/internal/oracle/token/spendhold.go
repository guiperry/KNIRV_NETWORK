package token

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// Spend-hold errors.
var (
	// ErrSpendHoldUnknown is returned by Capture/Close when the named hold is not known.
	ErrSpendHoldUnknown = errors.New("spend hold unknown")
	// ErrSpendHoldExhausted is returned by Capture when the capture would push the
	// captured total above the Connection's cap — the no-overspend guarantee.
	ErrSpendHoldExhausted = errors.New("spend hold exhausted: capture would exceed the connection cap")
	// ErrSpendCaptureConflict is returned by Capture when the same call id is captured
	// a second time at a different cost (mirrors the ConsumeHold chain binding).
	ErrSpendCaptureConflict = errors.New("spend capture conflict: call id already captured at a different cost")
	// ErrSpendHoldClosed is returned when an operation targets an already-settled hold.
	ErrSpendHoldClosed = errors.New("spend hold already settled")
	// ErrSpendHoldMismatch is returned by SpendHold when the hold id is not the
	// Connection's derived nonce, when a re-open names a different Connection,
	// operator or cap, or when the bond escrow behind the id does not match the request.
	ErrSpendHoldMismatch = errors.New("spend hold mismatch: id, connection, operator or cap does not match the open hold")
)

// spendHoldIDPrefix marks a bond escrow id as owned by the spend-hold lifecycle.
const spendHoldIDPrefix = "spend:"

// SpendHoldIDForConnection derives the per-Connection spend-hold nonce. Each
// Connection owns exactly one hold id, so two Connections can never share a hold
// (and therefore never share a cap). SpendHold rejects any other id.
func SpendHoldIDForConnection(connectionID string) string {
	return spendHoldIDPrefix + connectionID
}

// isSpendHoldID reports whether a bond escrow id is in the spend-hold namespace.
func isSpendHoldID(holdID string) bool {
	return strings.HasPrefix(holdID, spendHoldIDPrefix)
}

// spendOwnedLocked reports whether the bond escrow id backs a known spend hold.
// Callers hold n.mu. The bond-level Release/Refund/ConsumeHold refuse such ids:
// that escrow leaves only through Capture and CloseSpendHold.
func (n *NRN) spendOwnedLocked(holdID string) bool {
	_, ok := n.spendHolds[holdID]
	return ok
}

// spend-hold statuses. They mirror ledger.SpendStatus* so the in-memory and
// on-disk views stay identical.
const (
	spendStatusPending         = ledger.SpendStatusPending
	spendStatusCapturedPartial = ledger.SpendStatusCapturedPartial
	spendStatusCapturedFull    = ledger.SpendStatusCapturedFull
	spendStatusSettled         = ledger.SpendStatusSettled
	spendStatusClosing         = ledger.SpendStatusClosing
)

// spendHoldDone reports whether a hold refuses captures, tickets and a close:
// settled, or closing with reservations still in their dispute window.
func spendHoldDone(status string) bool {
	return status == spendStatusSettled || status == spendStatusClosing
}

// reservation is one two-phase capture (T-235 K2): the cost is counted in Spent
// and stays in the escrow until it matures (paid by the K3 batch settle) or is
// disputed inside its window (released).
type reservation struct {
	Cost          *big.Int
	ReceiptID     string
	MaturesAtUnix uint64
	Disputed      bool
	// Paid marks a reservation paid out by the batch settle (T-235 K3).
	Paid bool
}

// spendHold is the in-memory per-Connection spend-hold state. It generalises the
// bond escrow (bond.go) to a *partial* capture reservoir: the operator escrows the
// Connection's full allowance (Cap) and each successful call Captures part of it.
// A failed call simply never calls Capture, so it costs nothing (structural, not a
// refund). The `Spent` reservoir is the no-overspend gate, exactly like
// checkMoveLocked but against the hold instead of an operator balance.
type spendHold struct {
	HoldID         string
	ConnectionID   string
	Operator       types.Address
	Cap            *big.Int
	Spent          *big.Int
	RootRegistryID string
	ExpiresAtUnix  uint64
	EscrowAddr     types.Address
	Status         string
	// Captures binds a call id to the cost it captured, giving idempotent retries
	// (a replay with the same cost is a no-op; a different cost is rejected).
	Captures map[string]*big.Int
	// Receipts binds an accepted delivery receipt id to the one call id it
	// captured (receipt-gated captures only). A receipt id is never reused.
	Receipts map[string]string
	// RefundTo is where the uncaptured remainder goes when the hold closes. The
	// zero address means the operator (an operator-funded hold). A hold funded
	// from a starter allowance names that allowance account here, so closing it
	// can never turn the allowance into a transferable balance (P-14).
	RefundTo types.Address
	// Class is the hold's purpose (ledger.SpendClass*). It is part of the replay
	// identity: a re-open under another class is refused (T-235 v2.1-R6).
	Class string
	// Reserved holds the two-phase captures by call id (T-235 K2).
	Reserved map[string]*reservation
}

// outstandingLocked sums the reservations that are neither disputed nor paid.
// Callers hold n.mu.
func (sh *spendHold) outstandingLocked() *big.Int {
	sum := big.NewInt(0)
	for _, r := range sh.Reserved {
		if !r.Disputed && !r.Paid {
			sum.Add(sum, r.Cost)
		}
	}
	return sum
}

// refundAddr returns the account the uncaptured remainder is returned to.
func (sh *spendHold) refundAddr() types.Address {
	if sh.RefundTo.IsZero() {
		return sh.Operator
	}
	return sh.RefundTo
}

// spendSplitAddr derives a deterministic split destination for one §7 share.
func spendSplitAddr(role string) types.Address {
	sum := sha256.Sum256([]byte("knirv.oracle.spend.split:" + role))
	addr, _ := types.AddressFromBytes(sum[:20])
	return addr
}

// spendSplit divides a captured cost per pivot §7: 50% burn, 25% publisher,
// 15% host, 10% expert advisor. The expert advisor receives the rounding remainder so the four
// parts always sum exactly to cost.
func spendSplit(cost *big.Int) (burn, publisher, host, expertAdvisor *big.Int) {
	if cost == nil || cost.Sign() <= 0 {
		return big.NewInt(0), big.NewInt(0), big.NewInt(0), big.NewInt(0)
	}
	burn = new(big.Int).Mul(cost, big.NewInt(50))
	burn.Div(burn, big.NewInt(100))
	publisher = new(big.Int).Mul(cost, big.NewInt(25))
	publisher.Div(publisher, big.NewInt(100))
	host = new(big.Int).Mul(cost, big.NewInt(15))
	host.Div(host, big.NewInt(100))
	expertAdvisor = new(big.Int).Sub(cost, new(big.Int).Add(burn, new(big.Int).Add(publisher, host)))
	return burn, publisher, host, expertAdvisor
}

// SpendHold opens a per-Connection spend hold. It reuses the bond Hold to escrow
// the Connection's full allowance (the same signing/atomicity/idempotence
// invariants as bond.go:71), then records a spend_hold view that tracks the
// running captured total.
//
// The hold id MUST be SpendHoldIDForConnection(connectionID); any other id is
// rejected with ErrSpendHoldMismatch. Re-opening the same Connection with the same
// operator and cap is an idempotent no-op while the hold is open. Re-opening with
// a different Connection, operator or cap is rejected with ErrSpendHoldMismatch,
// and re-opening a settled hold is rejected with ErrSpendHoldClosed: a nonce is
// used once.
//
// Atomicity: the bond Hold and the spend-hold registration take n.mu separately,
// and the bond Hold ignores a re-open of a pending id without comparing amounts.
// So the registration re-checks, under n.mu, that the pending escrow behind the id
// has exactly this operator and this amount. Of two concurrent opens with
// different caps, only the one whose amount was really escrowed can register; the
// registered Cap therefore never exceeds the escrow.
func (n *NRN) SpendHold(connectionID, holdID string, hold knirvsigning.BondHold, signed knirvsigning.SignedMessage, now time.Time) error {
	return n.SpendHoldForClass(connectionID, holdID, ledger.SpendClassConnection, hold, signed, now)
}

// SpendHoldForClass is SpendHold with the hold's class named by the caller's
// route, never by a request body: /spend/hold passes SpendClassConnection and
// the rental route SpendClassDVERental. A re-open of an existing hold under
// another class is refused with ErrSpendHoldMismatch (T-235 v2.1-R6).
func (n *NRN) SpendHoldForClass(connectionID, holdID, class string, hold knirvsigning.BondHold, signed knirvsigning.SignedMessage, now time.Time) error {
	if class != ledger.SpendClassConnection && class != ledger.SpendClassDVERental && class != ledger.SpendClassPaidSkill {
		return fmt.Errorf("spend hold: %w (class %q)", ErrSpendClassInvalid, class)
	}
	if connectionID == "" {
		return fmt.Errorf("spend hold: connection id is required")
	}
	if holdID == "" {
		return fmt.Errorf("spend hold: hold id is required")
	}
	if holdID != SpendHoldIDForConnection(connectionID) {
		return fmt.Errorf("spend hold: %w (id %q is not the nonce for connection %q)", ErrSpendHoldMismatch, holdID, connectionID)
	}
	// Reuse the bond Hold to escrow the cap and to verify the operator signature
	// and root registry binding (bond.go:71-141).
	if err := n.Hold(holdID, hold, signed, now); err != nil {
		return fmt.Errorf("spend hold: bond hold: %w", err)
	}
	amount, ok := new(big.Int).SetString(hold.Amount, 10)
	if !ok || amount.Sign() <= 0 {
		return fmt.Errorf("spend hold: invalid cap %q", hold.Amount)
	}
	operator, err := types.AddressFromString(hold.Operator)
	if err != nil {
		return fmt.Errorf("spend hold: operator: %w", err)
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	if existing, exists := n.spendHolds[holdID]; exists {
		if spendHoldDone(existing.Status) {
			return fmt.Errorf("spend hold: %w (%s)", ErrSpendHoldClosed, holdID)
		}
		// Bond Hold already ignored the re-open (no funds moved). Only an exact
		// replay for the same Connection, operator, cap and class is accepted.
		if existing.ConnectionID != connectionID || existing.Operator != operator || existing.Cap.Cmp(amount) != 0 ||
			existing.Class != class {
			return fmt.Errorf("spend hold: %w (%s)", ErrSpendHoldMismatch, holdID)
		}
		// The open hold was funded from a starter allowance, not by this path.
		if !existing.RefundTo.IsZero() {
			return fmt.Errorf("spend hold: %w (%s is funded from a starter allowance)", ErrSpendHoldMismatch, holdID)
		}
		return nil
	}
	// The escrow behind the id must be pending and must be exactly this request's
	// operator and amount (see Atomicity above).
	bond, ok := n.bondHolds[holdID]
	if !ok || bond.Status != bondStatusPending || bond.Operator != operator || bond.Amount.Cmp(amount) != 0 {
		return fmt.Errorf("spend hold: %w (escrow for %s does not match the request)", ErrSpendHoldMismatch, holdID)
	}
	escrow := bondEscrowAddress(holdID)
	// Record first; the cache is mutated only after the record is durable.
	if err := n.record(ledger.KindSpendHold, ledger.SpendHold{
		HoldID: holdID, ConnectionID: connectionID, Operator: operator.String(),
		Cap: amount.String(), RootRegistryID: hold.RootRegistryID,
		ExpiresAtUnix: hold.ExpiresAtUnix, EscrowAddr: escrow.String(), Status: spendStatusPending,
		Class: class,
	}); err != nil {
		return fmt.Errorf("spend hold: record: %w", err)
	}
	n.spendHolds[holdID] = &spendHold{
		HoldID:         holdID,
		ConnectionID:   connectionID,
		Operator:       operator,
		Cap:            new(big.Int).Set(amount),
		Spent:          big.NewInt(0),
		RootRegistryID: hold.RootRegistryID,
		ExpiresAtUnix:  hold.ExpiresAtUnix,
		EscrowAddr:     escrow,
		Status:         spendStatusPending,
		Captures:       map[string]*big.Int{},
		Class:          class,
	}
	return nil
}

// capture records a capture of `cost` from a spend hold. It MUST be called only
// after the call succeeds: a failed call never captures, so it costs the operator
// nothing (pivot §11). It is the no-overspend gate: under the token lock it checks
// Spent+cost <= Cap before claiming, so two concurrent calls cannot both pass the
// precheck and overdraw (bond.go:313-316). It is idempotent on call id: a retried
// capture with the same cost is a no-op; a different cost for the same call id is
// rejected (bond.go:333-346).
//
// It never credits more than the escrow holds: the escrow balance is checked
// before any durable write, and a short escrow fails with
// types.ErrInsufficientBalance with nothing recorded and nothing moved. The record
// is written before the cache is mutated (the same order as bond.go Hold).
//
// UNEXPORTED ON PURPOSE (Q509): there is no exported receipt-less Capture. The only
// exported capture is CaptureWithReceipt (spendreceipt.go), which validates the
// delivery receipt id first; the route calls only that (routes/spend_hold.go,
// handleSpendCapture). receiptID is empty only for a caller inside this package.
func (n *NRN) capture(holdID, callID, receiptID string, cost *big.Int, now time.Time) error {
	return n.captureBound(holdID, callID, receiptID, cost, now, nil)
}

// captureBound is capture with an optional signed-receipt binding (T-235 K1).
// With a binding, the ticket and resource-seq checks run in the same critical
// section as the no-overspend gate, and one durable record carries both.
func (n *NRN) captureBound(holdID, callID, receiptID string, cost *big.Int, now time.Time, bind *signedCaptureBinding) error {
	if holdID == "" {
		return fmt.Errorf("spend capture: hold id is required")
	}
	if callID == "" {
		return fmt.Errorf("spend capture: call id is required")
	}
	if cost == nil || cost.Sign() < 0 {
		return fmt.Errorf("spend capture: invalid cost")
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	sh, ok := n.spendHolds[holdID]
	if !ok {
		return fmt.Errorf("spend capture: %w (%s)", ErrSpendHoldUnknown, holdID)
	}
	if spendHoldDone(sh.Status) {
		return fmt.Errorf("spend capture: %w", ErrSpendHoldClosed)
	}
	if sh.ExpiresAtUnix != 0 && uint64(now.Unix()) > sh.ExpiresAtUnix {
		return fmt.Errorf("spend capture: hold %q expired", holdID)
	}
	// A receipt-gated capture is first checked against the receipts already bound.
	if receiptID != "" {
		if done, err := n.receiptReplayLocked(sh, callID, receiptID, cost); done {
			return err
		}
	}
	// A signed receipt is checked against its issued ticket and the resource's
	// record seq before the hold gate; both gates are under this same lock.
	if bind != nil {
		if err := bind.checkLocked(n, sh, cost); err != nil {
			return err
		}
	}
	// No-overspend guard: the whole check + claim is under the lock so it is atomic.
	if new(big.Int).Add(sh.Spent, cost).Cmp(sh.Cap) > 0 {
		return fmt.Errorf("spend capture: %w (hold %q)", ErrSpendHoldExhausted, holdID)
	}
	// Idempotence on callID (mirrors ConsumeHold).
	if prev, exists := sh.Captures[callID]; exists {
		if prev.Cmp(cost) == 0 {
			return nil
		}
		return fmt.Errorf("spend capture: %w (call %q)", ErrSpendCaptureConflict, callID)
	}

	// Two-phase capture (T-235 K2): reserve inside the hold and pay nothing.
	if len(n.spendDisputeWindows) != 0 {
		return n.reserveLocked(sh, callID, receiptID, cost, now)
	}

	burn, publisher, host, expertAdvisor := spendSplit(cost)
	burnAddr := spendSplitAddr("burn")
	pubAddr := spendSplitAddr("publisher")
	hostAddr := spendSplitAddr("host")
	expertAdvisorAddr := spendSplitAddr("proctor")
	// The escrow must cover the whole cost before anything is recorded or moved.
	// The four parts sum exactly to cost, so once this passes no move below can fail.
	if cost.Sign() > 0 {
		if err := n.checkMoveLocked(sh.EscrowAddr, burnAddr, cost); err != nil {
			return fmt.Errorf("spend capture: escrow for hold %q: %w", holdID, err)
		}
	}
	// One durable record carries the full split so a replay applies the same moves.
	if err := n.recordBatch([]ledger.BatchEntry{
		{Kind: ledger.KindSpendCapture, Payload: ledger.SpendCapture{
			HoldID: holdID, CallID: callID, Cost: cost.String(), ReceiptID: receiptID,
			TicketID: bind.ticketIDOrEmpty(), ResourceID: bind.resourceIDOrEmpty(),
			ResourceSeq: bind.seqOrZero(), RecordSHA256: bind.digestOrEmpty(),
			EscrowAddr: sh.EscrowAddr.String(),
			Burn:       burn.String(), Publisher: publisher.String(), Host: host.String(), ExpertAdvisor: expertAdvisor.String(),
			BurnAddr: burnAddr.String(), PubAddr: pubAddr.String(), HostAddr: hostAddr.String(), ExpertAdvisorAddr: expertAdvisorAddr.String(),
		}},
	}); err != nil {
		return fmt.Errorf("spend capture: record: %w", err)
	}
	// Mutate the cache only after the record is durable.
	for _, part := range []struct {
		to     types.Address
		amount *big.Int
	}{{burnAddr, burn}, {pubAddr, publisher}, {hostAddr, host}, {expertAdvisorAddr, expertAdvisor}} {
		if part.amount.Sign() <= 0 {
			continue
		}
		if err := n.moveLocked(sh.EscrowAddr, part.to, part.amount); err != nil {
			return fmt.Errorf("spend capture: move: %w", err)
		}
	}
	if burn.Sign() > 0 {
		n.totalSupply.Sub(n.totalSupply, burn)
	}
	bind.applyLocked(n, cost)
	sh.Spent = new(big.Int).Add(sh.Spent, cost)
	sh.Captures[callID] = new(big.Int).Set(cost)
	if receiptID != "" {
		if sh.Receipts == nil {
			sh.Receipts = map[string]string{}
		}
		sh.Receipts[receiptID] = callID
	}
	if sh.Spent.Cmp(sh.Cap) == 0 {
		sh.Status = spendStatusCapturedFull
	} else {
		sh.Status = spendStatusCapturedPartial
	}
	return nil
}

// CloseSpendHold closes a spend hold: it refunds the uncaptured remainder
// (Cap - Spent) from the escrow to the operator, or to the starter allowance that
// funded it (P-14). One-phase captures were paid out at capture time and are not
// touched. Two-phase reservations (T-235 K2) count in Spent, so they stay in the
// escrow: a hold with any outstanding reservation becomes spend-closing, not
// settled, until each one is disputed (refunded then) or paid by the batch settle
// (K3). Reservations already matured at close are paid out in the same batch
// (T-235 K3 close integration). The payouts, the refund transfer and the status
// change are ONE ledger batch, so a crash cannot leave the money moved without
// the status or the reverse.
func (n *NRN) CloseSpendHold(holdID string, now time.Time) error {
	if holdID == "" {
		return fmt.Errorf("spend close: hold id is required")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	sh, ok := n.spendHolds[holdID]
	if !ok {
		return fmt.Errorf("spend close: %w (%s)", ErrSpendHoldUnknown, holdID)
	}
	if spendHoldDone(sh.Status) {
		return fmt.Errorf("spend close: %w", ErrSpendHoldClosed)
	}
	remainder := new(big.Int).Sub(sh.Cap, sh.Spent)
	refundTo := sh.refundAddr()
	matured := sh.maturedLocked(uint64(now.Unix()), 0)
	paying := sh.costOfLocked(matured)
	status := spendStatusSettled
	if new(big.Int).Sub(sh.outstandingLocked(), paying).Sign() > 0 {
		status = spendStatusClosing
	}
	// The escrow must cover the matured payouts and the refund together before
	// anything is recorded (fail closed: a short escrow closes nothing).
	if need := new(big.Int).Add(remainder, paying); need.Sign() > 0 {
		if err := n.checkMoveLocked(sh.EscrowAddr, refundTo, need); err != nil {
			return fmt.Errorf("spend close: %w", err)
		}
	}
	entries := settleEntriesLocked(sh, matured)
	if remainder.Sign() > 0 {
		entries = append(entries, ledger.BatchEntry{Kind: ledger.KindTokenTransfer, Payload: ledger.TokenTransfer{
			From: sh.EscrowAddr.String(), To: refundTo.String(), Amount: remainder.String(),
		}})
	}
	entries = append(entries, ledger.BatchEntry{Kind: ledger.KindSpendSettle, Payload: ledger.SpendSettle{
		HoldID: holdID, Spent: sh.Spent.String(), Remainder: remainder.String(), Status: status,
	}})
	if err := n.recordBatch(entries); err != nil {
		return fmt.Errorf("spend close: record: %w", err)
	}
	n.payReservationsLocked(sh, matured)
	if remainder.Sign() > 0 {
		_ = n.moveLocked(sh.EscrowAddr, refundTo, remainder)
	}
	sh.Status = status
	return nil
}

// HydrateSpendHolds replaces the in-memory spend-hold read model with the state
// replayed from the ledger. Hydrate resets the spend holds and restores only the
// bond holds, so without this call a restarted Oracle knows no spend hold and can
// neither capture against one nor close one (which EndRental must do, Q407). Call
// it right after Hydrate.
func (n *NRN) HydrateSpendHolds(spends map[string]ledger.SpendState) error {
	restored := make(map[string]*spendHold, len(spends))
	for holdID, st := range spends {
		operator, err := types.AddressFromString(st.Operator)
		if err != nil {
			return fmt.Errorf("hydrate spend hold %q operator: %w", holdID, err)
		}
		escrow, err := types.AddressFromString(st.EscrowAddr)
		if err != nil {
			return fmt.Errorf("hydrate spend hold %q escrow: %w", holdID, err)
		}
		capAmount, ok := new(big.Int).SetString(st.Cap, 10)
		if !ok {
			return fmt.Errorf("hydrate spend hold %q cap: not a decimal integer", holdID)
		}
		spent := big.NewInt(0)
		if st.Spent != "" {
			if spent, ok = new(big.Int).SetString(st.Spent, 10); !ok {
				return fmt.Errorf("hydrate spend hold %q spent: not a decimal integer", holdID)
			}
		}
		captures := make(map[string]*big.Int, len(st.Captures))
		for callID, raw := range st.Captures {
			cost, ok := new(big.Int).SetString(raw, 10)
			if !ok {
				return fmt.Errorf("hydrate spend hold %q capture %q: not a decimal integer", holdID, callID)
			}
			captures[callID] = cost
		}
		receipts := make(map[string]string, len(st.Receipts))
		for receiptID, callID := range st.Receipts {
			receipts[receiptID] = callID
		}
		var refundTo types.Address
		if st.RefundAddr != "" {
			if refundTo, err = types.AddressFromString(st.RefundAddr); err != nil {
				return fmt.Errorf("hydrate spend hold %q refund address: %w", holdID, err)
			}
		}
		class := st.Class
		if class == "" {
			// Written before T-235 K2: every such hold was opened as a Connection hold.
			class = ledger.SpendClassConnection
		}
		var reserved map[string]*reservation
		if len(st.Reserved) > 0 {
			reserved = make(map[string]*reservation, len(st.Reserved))
			for callID, rs := range st.Reserved {
				cost, ok := new(big.Int).SetString(rs.Cost, 10)
				if !ok {
					return fmt.Errorf("hydrate spend hold %q reservation %q: not a decimal integer", holdID, callID)
				}
				reserved[callID] = &reservation{Cost: cost, ReceiptID: rs.ReceiptID, MaturesAtUnix: rs.MaturesAtUnix, Disputed: rs.Disputed, Paid: rs.Paid}
			}
		}
		restored[holdID] = &spendHold{
			HoldID: holdID, ConnectionID: st.ConnectionID, Operator: operator,
			Cap: capAmount, Spent: spent, RootRegistryID: st.RootRegistryID,
			ExpiresAtUnix: st.ExpiresAtUnix, EscrowAddr: escrow, Status: st.Status,
			Captures: captures, Receipts: receipts, RefundTo: refundTo,
			Class: class, Reserved: reserved,
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.spendHolds = restored
	return nil
}

// SpendHoldView is a read-only projection of a spend hold.
type SpendHoldView struct {
	HoldID         string
	ConnectionID   string
	Operator       types.Address
	Cap            *big.Int
	Spent          *big.Int
	RootRegistryID string
	ExpiresAtUnix  uint64
	Status         string
	Captures       map[string]*big.Int
	// Class is the hold's purpose (ledger.SpendClass*).
	Class string
	// Reserved is a copy of the two-phase captures by call id (T-235 K2).
	Reserved map[string]ReservationView
}

// ReservationView is a read-only copy of one two-phase capture.
type ReservationView struct {
	Cost          *big.Int
	ReceiptID     string
	MaturesAtUnix uint64
	Disputed      bool
	Paid          bool
}

// GetSpendHold returns a read-only view of a spend hold by id.
func (n *NRN) GetSpendHold(holdID string) (*SpendHoldView, error) {
	if holdID == "" {
		return nil, fmt.Errorf("get spend hold: hold id is required")
	}
	n.mu.RLock()
	defer n.mu.RUnlock()
	sh, ok := n.spendHolds[holdID]
	if !ok {
		return nil, fmt.Errorf("get spend hold: %w (%s)", ErrSpendHoldUnknown, holdID)
	}
	caps := make(map[string]*big.Int, len(sh.Captures))
	for k, v := range sh.Captures {
		caps[k] = new(big.Int).Set(v)
	}
	var reserved map[string]ReservationView
	if len(sh.Reserved) > 0 {
		reserved = make(map[string]ReservationView, len(sh.Reserved))
		for k, r := range sh.Reserved {
			reserved[k] = ReservationView{Cost: new(big.Int).Set(r.Cost), ReceiptID: r.ReceiptID, MaturesAtUnix: r.MaturesAtUnix, Disputed: r.Disputed, Paid: r.Paid}
		}
	}
	return &SpendHoldView{
		HoldID: sh.HoldID, ConnectionID: sh.ConnectionID, Operator: sh.Operator,
		Cap: new(big.Int).Set(sh.Cap), Spent: new(big.Int).Set(sh.Spent),
		RootRegistryID: sh.RootRegistryID, ExpiresAtUnix: sh.ExpiresAtUnix,
		Status: sh.Status, Captures: caps, Class: sh.Class, Reserved: reserved,
	}, nil
}
