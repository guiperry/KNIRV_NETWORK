package token

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// Two-phase capture and dispute window (T-235 K2; design
// DESIGN_T235_RECEIPTS_SETTLEMENT_t2j.md §3, v2-R4, v2-R5).
//
// While a dispute window is configured (SetDisputeWindow), a receipt-backed
// capture RESERVES its cost inside the hold: the cost counts in Spent, so the
// Spent+cost <= Cap gate is unchanged and parallel calls still cannot overspend,
// but nothing is paid out and nothing is burned. The reservation matures at
// now+window. Inside the window the hold's payer (or the Expert Advisor's reconciler)
// may dispute it, which releases the cost back to the hold. Paying matured
// reservations is the batch settle (K3).

// PurposeSpendDispute is the SDK message purpose of a payer's signed dispute,
// under knirvsigning.RegistryDomain (the domain the payer already signs its
// BondHold in). The SDK core's reserved table lists purposes but does not gate
// verification on them (resource-ticket is likewise unlisted), so no SDK
// rebuild is needed; the label itself still needs owner confirmation before it
// is added to that table (OQ-28 A: Go-only SDK rows, then one rebuild).
const PurposeSpendDispute = "spend-dispute"

// Dispute kinds recorded in ledger.SpendDispute.Kind.
const (
	SpendDisputeKindPayer      = "payer"
	SpendDisputeKindReconciler = "reconciler"
)

// Two-phase and dispute errors.
var (
	// ErrDisputeWindowInvalid is returned by SetDisputeWindow for a window that is
	// not positive: the window has no default and 0 is refused.
	ErrDisputeWindowInvalid = errors.New("spend dispute window must be positive (no default)")
	// ErrDisputeWindowClosed is returned for a dispute after the reservation matured.
	ErrDisputeWindowClosed = errors.New("spend dispute: dispute window for that receipt has closed")
	// ErrSpendDisputeUnknown is returned when the hold has no reservation that
	// binds the named call id to the named receipt id.
	ErrSpendDisputeUnknown = errors.New("spend dispute: no reservation for that receipt on that hold")
	// ErrSpendDisputeUnauthorized is returned when a payer dispute is not signed
	// by the hold's operator.
	ErrSpendDisputeUnauthorized = errors.New("spend dispute: not signed by the hold's payer")
	// ErrSpendDisputeMalformed is returned for a dispute with a missing field or a
	// malformed reason code.
	ErrSpendDisputeMalformed = errors.New("spend dispute: malformed request")
	// ErrSpendClassInvalid is returned for an unknown spend-hold class.
	ErrSpendClassInvalid = errors.New("spend hold: unknown class")
)

var disputeReasonPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// SetDisputeWindow switches the token to two-phase capture with the given
// dispute window for every hold class. It refuses a window that is not a
// positive whole number of seconds. Call it once at startup, before any capture.
func (n *NRN) SetDisputeWindow(window time.Duration) error {
	for _, class := range []string{ledger.SpendClassConnection, ledger.SpendClassDVERental, ledger.SpendClassPaidSkill} {
		if err := n.SetDisputeWindowForClass(class, window); err != nil {
			return err
		}
	}
	return nil
}

// SetDisputeWindowForClass sets the dispute window for one hold class (T-235 K2;
// SUP 09:00: 1 h for routing = connection, 24 h for skills and rentals =
// stem_rental). The values are configuration: nothing here has a default. It
// refuses a non-positive or sub-second window and an unknown class.
func (n *NRN) SetDisputeWindowForClass(class string, window time.Duration) error {
	if class != ledger.SpendClassConnection && class != ledger.SpendClassDVERental && class != ledger.SpendClassPaidSkill {
		return fmt.Errorf("%w (class %q)", ErrSpendClassInvalid, class)
	}
	if window <= 0 || window%time.Second != 0 {
		return fmt.Errorf("%w (got %s)", ErrDisputeWindowInvalid, window)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.spendDisputeWindows == nil {
		n.spendDisputeWindows = map[string]uint64{}
	}
	n.spendDisputeWindows[class] = uint64(window / time.Second)
	return nil
}

// reserveLocked records a two-phase capture. The caller holds n.mu and has
// already passed the status, expiry, receipt-replay, Spent+cost <= Cap and
// call-id checks in capture. The record is written before the cache changes.
func (n *NRN) reserveLocked(sh *spendHold, callID, receiptID string, cost *big.Int, now time.Time) error {
	if receiptID == "" {
		// A reservation is disputed by its receipt id, so it must have one.
		return fmt.Errorf("spend capture: %w", ErrSpendReceiptRequired)
	}
	windowSecs := n.spendDisputeWindows[sh.Class]
	if windowSecs == 0 {
		// No window for this class: refuse rather than pick a default.
		return fmt.Errorf("spend capture: %w (no dispute window for class %q)", ErrDisputeWindowInvalid, sh.Class)
	}
	matures := uint64(now.Unix()) + windowSecs
	if err := n.record(ledger.KindSpendReserve, ledger.SpendReserve{
		HoldID: sh.HoldID, CallID: callID, ReceiptID: receiptID,
		Cost: cost.String(), MaturesAtUnix: matures,
	}); err != nil {
		return fmt.Errorf("spend capture: record: %w", err)
	}
	sh.Spent = new(big.Int).Add(sh.Spent, cost)
	sh.Captures[callID] = new(big.Int).Set(cost)
	if sh.Receipts == nil {
		sh.Receipts = map[string]string{}
	}
	sh.Receipts[receiptID] = callID
	if sh.Reserved == nil {
		sh.Reserved = map[string]*reservation{}
	}
	sh.Reserved[callID] = &reservation{Cost: new(big.Int).Set(cost), ReceiptID: receiptID, MaturesAtUnix: matures}
	if sh.Spent.Cmp(sh.Cap) == 0 {
		sh.Status = spendStatusCapturedFull
	} else {
		sh.Status = spendStatusCapturedPartial
	}
	return nil
}

// SpendDisputeRequest is the payload a payer signs (purpose PurposeSpendDispute).
// Its canonical bytes are json.Marshal of this fixed struct (no maps), so the
// signer and the Oracle derive the same bytes. The payload binds the hold, the
// receipt and the call, so a signed dispute cannot be moved to another receipt.
type SpendDisputeRequest struct {
	HoldID     string `json:"hold_id"`
	ReceiptID  string `json:"receipt_id"`
	CallID     string `json:"call_id"`
	ReasonCode string `json:"reason_code"`
}

// CanonicalSpendDispute returns the bytes a payer signs.
func CanonicalSpendDispute(req SpendDisputeRequest) ([]byte, error) {
	return json.Marshal(req)
}

func (req SpendDisputeRequest) validate() error {
	if req.HoldID == "" || req.CallID == "" {
		return fmt.Errorf("%w: hold id and call id are required", ErrSpendDisputeMalformed)
	}
	if err := ValidateReceiptID(req.ReceiptID); err != nil {
		return fmt.Errorf("%w: %v", ErrSpendDisputeMalformed, err)
	}
	if !disputeReasonPattern.MatchString(req.ReasonCode) {
		return fmt.Errorf("%w: reason code", ErrSpendDisputeMalformed)
	}
	return nil
}

// DisputeByPayer releases a reservation on the payer's signed request
// (v2-R4). The Oracle verifies it itself: the SDK envelope on the Oracle chain
// id with purpose PurposeSpendDispute and exactly the canonical payload, and
// the signer must be the hold's operator (the account that signed the hold's
// BondHold). KNIRVSERVER only carries the envelope.
func (n *NRN) DisputeByPayer(req SpendDisputeRequest, signed knirvsigning.SignedMessage, now time.Time) error {
	if err := req.validate(); err != nil {
		return err
	}
	payload, err := CanonicalSpendDispute(req)
	if err != nil {
		return fmt.Errorf("spend dispute: encode: %w", err)
	}
	if err := knirvsigning.VerifyMessagePayload(signed, knirvsigning.RegistryDomain, PurposeSpendDispute, n.ChainID(), payload, now); err != nil {
		return fmt.Errorf("%w: %v", ErrSpendDisputeUnauthorized, err)
	}
	return n.dispute(req, SpendDisputeKindPayer, signed.Address, now)
}

// DisputeByReconciler releases a reservation on a Expert Advisor reconciler finding
// (mismatch, overuse, overspend, late receipt). It is reachable only on the
// internal-service-token route; it can only lower what the Expert Advisor is paid.
func (n *NRN) DisputeByReconciler(req SpendDisputeRequest, now time.Time) error {
	if err := req.validate(); err != nil {
		return err
	}
	return n.dispute(req, SpendDisputeKindReconciler, "", now)
}

// dispute releases one reservation. payer is the verified signer address for a
// payer dispute and empty for a reconciler dispute.
func (n *NRN) dispute(req SpendDisputeRequest, kind, payer string, now time.Time) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	sh, ok := n.spendHolds[req.HoldID]
	if !ok {
		return fmt.Errorf("spend dispute: %w (%s)", ErrSpendHoldUnknown, req.HoldID)
	}
	if kind == SpendDisputeKindPayer && payer != sh.Operator.String() {
		return ErrSpendDisputeUnauthorized
	}
	res, ok := sh.Reserved[req.CallID]
	if !ok || res.ReceiptID != req.ReceiptID || sh.Receipts[req.ReceiptID] != req.CallID {
		return ErrSpendDisputeUnknown
	}
	if res.Disputed {
		// Repeating a dispute is a no-op.
		return nil
	}
	if res.Paid {
		// Paid by the batch settle (T-235 K3): its window is over.
		return ErrDisputeWindowClosed
	}
	if sh.Status == spendStatusSettled {
		return fmt.Errorf("spend dispute: %w", ErrSpendHoldClosed)
	}
	if uint64(now.Unix()) > res.MaturesAtUnix {
		return ErrDisputeWindowClosed
	}

	entries := []ledger.BatchEntry{{Kind: ledger.KindSpendDispute, Payload: ledger.SpendDispute{
		HoldID: req.HoldID, CallID: req.CallID, ReceiptID: req.ReceiptID,
		ReasonCode: req.ReasonCode, Kind: kind,
	}}}
	// On an open hold the cost simply returns to the hold's free allowance. On a
	// closing hold the remainder was already refunded at close, so the disputed
	// cost is refunded now, and the hold settles once nothing is outstanding.
	closing := sh.Status == spendStatusClosing
	refundTo := sh.refundAddr()
	settle := false
	if closing {
		if res.Cost.Sign() > 0 {
			if err := n.checkMoveLocked(sh.EscrowAddr, refundTo, res.Cost); err != nil {
				return fmt.Errorf("spend dispute: %w", err)
			}
			entries = append(entries, ledger.BatchEntry{Kind: ledger.KindTokenTransfer, Payload: ledger.TokenTransfer{
				From: sh.EscrowAddr.String(), To: refundTo.String(), Amount: res.Cost.String(),
			}})
		}
		left := new(big.Int).Sub(sh.outstandingLocked(), res.Cost)
		if left.Sign() == 0 {
			settle = true
			spent := new(big.Int).Sub(sh.Spent, res.Cost)
			entries = append(entries, ledger.BatchEntry{Kind: ledger.KindSpendSettle, Payload: ledger.SpendSettle{
				HoldID: req.HoldID, Spent: spent.String(), Remainder: "0", Status: spendStatusSettled,
			}})
		}
	}
	if err := n.recordBatch(entries); err != nil {
		return fmt.Errorf("spend dispute: record: %w", err)
	}
	// Mutate the cache only after the batch is durable.
	res.Disputed = true
	sh.Spent = new(big.Int).Sub(sh.Spent, res.Cost)
	switch {
	case settle:
		sh.Status = spendStatusSettled
	case closing:
	case sh.Spent.Cmp(sh.Cap) == 0:
		sh.Status = spendStatusCapturedFull
	default:
		sh.Status = spendStatusCapturedPartial
	}
	if closing && res.Cost.Sign() > 0 {
		_ = n.moveLocked(sh.EscrowAddr, refundTo, res.Cost)
	}
	return nil
}
