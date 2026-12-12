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
)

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
// 15% host, 10% proctor. The proctor receives the rounding remainder so the four
// parts always sum exactly to cost.
func spendSplit(cost *big.Int) (burn, publisher, host, proctor *big.Int) {
	if cost == nil || cost.Sign() <= 0 {
		return big.NewInt(0), big.NewInt(0), big.NewInt(0), big.NewInt(0)
	}
	burn = new(big.Int).Mul(cost, big.NewInt(50))
	burn.Div(burn, big.NewInt(100))
	publisher = new(big.Int).Mul(cost, big.NewInt(25))
	publisher.Div(publisher, big.NewInt(100))
	host = new(big.Int).Mul(cost, big.NewInt(15))
	host.Div(host, big.NewInt(100))
	proctor = new(big.Int).Sub(cost, new(big.Int).Add(burn, new(big.Int).Add(publisher, host)))
	return burn, publisher, host, proctor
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
		if existing.Status == spendStatusSettled {
			return fmt.Errorf("spend hold: %w (%s)", ErrSpendHoldClosed, holdID)
		}
		// Bond Hold already ignored the re-open (no funds moved). Only an exact
		// replay for the same Connection, operator and cap is accepted.
		if existing.ConnectionID != connectionID || existing.Operator != operator || existing.Cap.Cmp(amount) != 0 {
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
	if sh.Status == spendStatusSettled {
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

	burn, publisher, host, proctor := spendSplit(cost)
	burnAddr := spendSplitAddr("burn")
	pubAddr := spendSplitAddr("publisher")
	hostAddr := spendSplitAddr("host")
	procAddr := spendSplitAddr("proctor")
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
			EscrowAddr: sh.EscrowAddr.String(),
			Burn:       burn.String(), Publisher: publisher.String(), Host: host.String(), Proctor: proctor.String(),
			BurnAddr: burnAddr.String(), PubAddr: pubAddr.String(), HostAddr: hostAddr.String(), ProcAddr: procAddr.String(),
		}},
	}); err != nil {
		return fmt.Errorf("spend capture: record: %w", err)
	}
	// Mutate the cache only after the record is durable.
	for _, part := range []struct {
		to     types.Address
		amount *big.Int
	}{{burnAddr, burn}, {pubAddr, publisher}, {hostAddr, host}, {procAddr, proctor}} {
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

// CloseSpendHold settles a spend hold: it refunds the uncaptured remainder from
// the escrow back to the operator (reusing the refund shape of bond.go:225) and
// marks the hold settled. The already-captured portion was distributed to the §7
// split at Capture time, so it is never touched here. A hold funded from a starter
// allowance refunds to that allowance account instead of the operator.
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
	if sh.Status == spendStatusSettled {
		return fmt.Errorf("spend close: %w", ErrSpendHoldClosed)
	}
	remainder := new(big.Int).Sub(sh.Cap, sh.Spent)
	refundTo := sh.refundAddr()
	if remainder.Sign() > 0 {
		if err := n.checkMoveLocked(sh.EscrowAddr, refundTo, remainder); err != nil {
			return fmt.Errorf("spend close: %w", err)
		}
		if err := n.recordBatch([]ledger.BatchEntry{
			{Kind: ledger.KindTokenTransfer, Payload: ledger.TokenTransfer{
				From: sh.EscrowAddr.String(), To: refundTo.String(), Amount: remainder.String(),
			}},
		}); err != nil {
			return fmt.Errorf("spend close: record: %w", err)
		}
		n.moveLocked(sh.EscrowAddr, refundTo, remainder)
	}
	if err := n.record(ledger.KindSpendSettle, ledger.SpendSettle{
		HoldID: holdID, Spent: sh.Spent.String(), Remainder: remainder.String(), Status: spendStatusSettled,
	}); err != nil {
		return fmt.Errorf("spend close: record settle: %w", err)
	}
	sh.Status = spendStatusSettled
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
		restored[holdID] = &spendHold{
			HoldID: holdID, ConnectionID: st.ConnectionID, Operator: operator,
			Cap: capAmount, Spent: spent, RootRegistryID: st.RootRegistryID,
			ExpiresAtUnix: st.ExpiresAtUnix, EscrowAddr: escrow, Status: st.Status,
			Captures: captures, Receipts: receipts, RefundTo: refundTo,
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
	return &SpendHoldView{
		HoldID: sh.HoldID, ConnectionID: sh.ConnectionID, Operator: sh.Operator,
		Cap: new(big.Int).Set(sh.Cap), Spent: new(big.Int).Set(sh.Spent),
		RootRegistryID: sh.RootRegistryID, ExpiresAtUnix: sh.ExpiresAtUnix,
		Status: sh.Status, Captures: caps,
	}, nil
}
