package token

// Receipt-gated spend capture (M4-1, OR side; Q487 Option B). A capture is
// accepted only against a delivery receipt id that the platform service attests
// (the route has already verified the internal service token, in constant time,
// before this code runs). The receipt id is persisted with the capture record and
// bound to exactly one call id, so a replay is idempotent and a reuse for another
// capture is refused: a receipt can never charge twice. There is no signing code
// here; a signed receipt (Option A) can replace the id check later without
// changing the route shape.

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"time"
)

var (
	// ErrSpendReceiptRequired is returned when a receipt-gated capture has no receipt id.
	ErrSpendReceiptRequired = errors.New("spend capture: a delivery receipt id is required")
	// ErrSpendReceiptMalformed is returned when the receipt id does not have the accepted shape.
	ErrSpendReceiptMalformed = errors.New("spend capture: the delivery receipt id is malformed")
	// ErrSpendReceiptReused is returned when a receipt id is already bound to a
	// different capture. The message names neither the other hold nor the other call.
	ErrSpendReceiptReused = errors.New("spend capture: receipt id is already bound to a different capture")
)

// receiptIDPattern is the accepted receipt id shape: 1 to 128 characters from
// letters, digits and "_.:-", starting with a letter or digit. It keeps control
// characters, whitespace, separators and wildcards out of the ledger.
var receiptIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

// ValidateReceiptID reports whether id may be used as a delivery receipt id.
func ValidateReceiptID(id string) error {
	if id == "" {
		return ErrSpendReceiptRequired
	}
	if !receiptIDPattern.MatchString(id) {
		return ErrSpendReceiptMalformed
	}
	return nil
}

// CaptureWithReceipt captures cost for callID against the open hold, only with a
// well-formed receipt id. Fail closed: an empty or malformed receipt id is
// refused before any state is read; a store (recorder) error leaves the hold, the
// balances and the receipt table unchanged, so the same receipt can be retried.
//
//   - Same hold, same call, same receipt, same cost: an idempotent no-op (nil).
//   - Same receipt for a different call or hold: ErrSpendReceiptReused, nothing changes.
//   - Same receipt and call at a different cost: ErrSpendCaptureConflict.
//   - A new receipt for a call id that is already captured: ErrSpendCaptureConflict.
//
// The no-overspend gate, the §7 split and the durable record are the ones Capture
// uses; the receipt id rides in the same capture record.
func (n *NRN) CaptureWithReceipt(holdID, callID, receiptID string, cost *big.Int, now time.Time) error {
	// RequireSigned closes the bare receipt-id path (T-235 K1) before anything is read.
	if n.signedReceiptsRequired() {
		return ErrSpendReceiptsSignedRequired
	}
	if err := ValidateReceiptID(receiptID); err != nil {
		return err
	}
	return n.capture(holdID, callID, receiptID, cost, now)
}

// receiptReplayLocked decides whether a receipt-gated capture is a replay, a
// conflict or new. It returns done=true when the caller must return err as is.
// Callers hold n.mu. The scan covers every hold, so a receipt id cannot be reused
// on another Connection's hold either.
func (n *NRN) receiptReplayLocked(sh *spendHold, callID, receiptID string, cost *big.Int) (bool, error) {
	for holdID, h := range n.spendHolds {
		boundCall, bound := h.Receipts[receiptID]
		if !bound {
			continue
		}
		if holdID != sh.HoldID || boundCall != callID {
			return true, ErrSpendReceiptReused
		}
		if prev, ok := sh.Captures[callID]; ok && prev.Cmp(cost) == 0 {
			return true, nil
		}
		return true, fmt.Errorf("spend capture: %w (call %q)", ErrSpendCaptureConflict, callID)
	}
	if _, exists := sh.Captures[callID]; exists {
		// The call was captured with a different receipt (or none): a new receipt
		// does not re-open it.
		return true, fmt.Errorf("spend capture: %w (call %q)", ErrSpendCaptureConflict, callID)
	}
	return false, nil
}

// AllowanceReleaser returns the unspent part of a spend hold to where it came
// from: the operator for an operator-funded hold, the starter allowance account for
// an allowance-funded hold (P-14). It is the one hook the release, disconnect and
// teardown paths call; *NRN is the production implementation.
type AllowanceReleaser interface {
	ReleaseUnspent(holdID string, now time.Time) error
}

var _ AllowanceReleaser = (*NRN)(nil)

// ReleaseUnspent settles the hold and refunds Cap - Spent. It is CloseSpendHold, so
// there is exactly one settle path; closing twice returns ErrSpendHoldClosed.
func (n *NRN) ReleaseUnspent(holdID string, now time.Time) error {
	return n.CloseSpendHold(holdID, now)
}
