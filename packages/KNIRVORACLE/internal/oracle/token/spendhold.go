package token

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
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
)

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
// running captured total. The per-Connection nonce is the hold id ("spend:"+connID)
// chosen by the caller (the Stem Broker), so two Connections never share a hold.
//
// holdID uniqueness is a CALLER-SIDE CONTRACT: the broker must derive a distinct
// holdID per Connection. This method does not check that the holdID is unused by
// another Connection: a repeated holdID is an idempotent no-op that returns nil
// without comparing ConnectionID or Cap, so a second Connection reusing an id would
// silently share the first hold's cap.
func (n *NRN) SpendHold(connectionID, holdID string, hold knirvsigning.BondHold, signed knirvsigning.SignedMessage, now time.Time) error {
	if connectionID == "" {
		return fmt.Errorf("spend hold: connection id is required")
	}
	if holdID == "" {
		return fmt.Errorf("spend hold: hold id is required")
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
	if _, exists := n.spendHolds[holdID]; exists {
		return nil
	}
	escrow := bondEscrowAddress(holdID)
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
	if err := n.record(ledger.KindSpendHold, ledger.SpendHold{
		HoldID: holdID, ConnectionID: connectionID, Operator: operator.String(),
		Cap: amount.String(), RootRegistryID: hold.RootRegistryID,
		ExpiresAtUnix: hold.ExpiresAtUnix, EscrowAddr: escrow.String(), Status: spendStatusPending,
	}); err != nil {
		return fmt.Errorf("spend hold: record: %w", err)
	}
	return nil
}

// Capture records a partial capture of `cost` from a spend hold. It MUST be called
// only after the call succeeds — a failed call never calls Capture, so it costs
// the operator nothing (pivot §11). Capture is the no-overspend gate: under the
// token lock it checks Spent+cost <= Cap before claiming, so two concurrent calls
// cannot both pass the precheck and overdraw (bond.go:313-316). It is idempotent
// on call id: a retried capture with the same cost is a no-op; a different cost
// for the same call id is rejected (bond.go:333-346).
func (n *NRN) Capture(holdID, callID string, cost *big.Int, now time.Time) error {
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
	// Move the captured split out of the escrow. Sufficiency is already guaranteed
	// by the Spent+cost<=Cap guard above (the escrow holds at least the cap).
	if burn.Sign() > 0 {
		n.moveLocked(sh.EscrowAddr, burnAddr, burn)
		n.totalSupply.Sub(n.totalSupply, burn)
	}
	if publisher.Sign() > 0 {
		n.moveLocked(sh.EscrowAddr, pubAddr, publisher)
	}
	if host.Sign() > 0 {
		n.moveLocked(sh.EscrowAddr, hostAddr, host)
	}
	if proctor.Sign() > 0 {
		n.moveLocked(sh.EscrowAddr, procAddr, proctor)
	}
	// One durable record carries the full split so a replay applies the same moves.
	if err := n.recordBatch([]ledger.BatchEntry{
		{Kind: ledger.KindSpendCapture, Payload: ledger.SpendCapture{
			HoldID: holdID, CallID: callID, Cost: cost.String(),
			EscrowAddr: sh.EscrowAddr.String(),
			Burn:       burn.String(), Publisher: publisher.String(), Host: host.String(), Proctor: proctor.String(),
			BurnAddr: burnAddr.String(), PubAddr: pubAddr.String(), HostAddr: hostAddr.String(), ProcAddr: procAddr.String(),
		}},
	}); err != nil {
		return fmt.Errorf("spend capture: record: %w", err)
	}
	sh.Spent = new(big.Int).Add(sh.Spent, cost)
	sh.Captures[callID] = new(big.Int).Set(cost)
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
// split at Capture time, so it is never touched here.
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
	if remainder.Sign() > 0 {
		if err := n.checkMoveLocked(sh.EscrowAddr, sh.Operator, remainder); err != nil {
			return fmt.Errorf("spend close: %w", err)
		}
		if err := n.recordBatch([]ledger.BatchEntry{
			{Kind: ledger.KindTokenTransfer, Payload: ledger.TokenTransfer{
				From: sh.EscrowAddr.String(), To: sh.Operator.String(), Amount: remainder.String(),
			}},
		}); err != nil {
			return fmt.Errorf("spend close: record: %w", err)
		}
		n.moveLocked(sh.EscrowAddr, sh.Operator, remainder)
	}
	if err := n.record(ledger.KindSpendSettle, ledger.SpendSettle{
		HoldID: holdID, Spent: sh.Spent.String(), Remainder: remainder.String(), Status: spendStatusSettled,
	}); err != nil {
		return fmt.Errorf("spend close: record settle: %w", err)
	}
	sh.Status = spendStatusSettled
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
