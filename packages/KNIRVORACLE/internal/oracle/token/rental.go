package token

import (
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// EndRental ends a rental on the token side (owner decision Q450 on rental spec
// Q407). It does two things, and only these two:
//
//  1. it returns the renter's deposit (the rental: bond hold holdID) to the renter;
//  2. it closes the rental's spend hold spendHoldID, refunding the uncaptured
//     remainder to the renter. An empty spendHoldID means the rental has no spend
//     hold, and only the deposit is returned.
//
// It collects NO payment. Nothing is captured, burned or split here and no fee is
// charged: every transfer it makes goes from an escrow back to the renter. Payment
// for the rental settles in its own step (the captures already taken against the
// spend hold, and the fee path), never bundled into the end of the rental.
//
// Order and failure: both steps are committed as ONE ledger batch and the in-memory
// state is changed only after that batch is durable. So closing the spend hold
// cannot fail after the deposit was released: either both are durable or neither
// is, and a failed call changes nothing and can simply be retried.
//
// Idempotence and retry: the call does whatever is still left to do. A second call
// after a full end writes nothing and returns nil, so there is no double release.
// If the deposit already left the escrow by another path (the Q408 expiry sweep),
// the call still closes the spend hold, and the deposit is not sent again.
//
// It is the ONLY path that releases a rental deposit before expiry; Release and
// ConsumeHold both reject rental holds. A hold id without the rental prefix is
// rejected, so this cannot release an ordinary bond hold. The spend hold must
// belong to the same operator as the deposit, so ending one rental cannot close
// another renter's spend hold. now is unused: ending a rental has no time gate.
func (n *NRN) EndRental(holdID, spendHoldID string, now time.Time) error {
	if holdID == "" {
		return fmt.Errorf("end rental: hold id is required")
	}
	if !strings.HasPrefix(holdID, rentalHoldPrefix) {
		return fmt.Errorf("end rental: hold %q is not a rental deposit hold", holdID)
	}
	if strings.HasPrefix(spendHoldID, rentalHoldPrefix) {
		return fmt.Errorf("end rental: spend hold %q is a rental deposit hold, not a spend hold", spendHoldID)
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	hold, ok := n.bondHolds[holdID]
	if !ok {
		return fmt.Errorf("end rental: unknown hold %q", holdID)
	}
	if hold.Status == bondStatusConsumed {
		return fmt.Errorf("end rental: hold %q already consumed", holdID)
	}
	var sh *spendHold
	if spendHoldID != "" {
		sh, ok = n.spendHolds[spendHoldID]
		if !ok {
			return fmt.Errorf("end rental: %w (%s)", ErrSpendHoldUnknown, spendHoldID)
		}
		if sh.Operator != hold.Operator {
			return fmt.Errorf("end rental: spend hold %q does not belong to the renter of hold %q", spendHoldID, holdID)
		}
	}

	var entries []ledger.BatchEntry

	// Step 1: the deposit. A released or refunded deposit is left alone.
	releaseDeposit := hold.Status == bondStatusPending
	if releaseDeposit {
		if err := n.checkMoveLocked(hold.EscrowAddr, hold.Operator, hold.Amount); err != nil {
			return fmt.Errorf("end rental: deposit: %w", err)
		}
		entries = append(entries,
			ledger.BatchEntry{Kind: ledger.KindTokenTransfer, Payload: ledger.TokenTransfer{
				From: hold.EscrowAddr.String(), To: hold.Operator.String(), Amount: hold.Amount.String(),
			}},
			ledger.BatchEntry{Kind: ledger.KindBondRelease, Payload: ledger.BondRelease{
				HoldID: holdID, Status: bondStatusReleased,
			}},
		)
	}

	// Step 2: the spend hold. A settled spend hold is left alone.
	// A closing spend hold was already closed (its reservations wait in their
	// dispute window, T-235 K2) and is left alone too.
	closeSpend := sh != nil && !spendHoldDone(sh.Status)
	spendStatus := spendStatusSettled
	if closeSpend && sh.outstandingLocked().Sign() > 0 {
		spendStatus = spendStatusClosing
	}
	remainder := big.NewInt(0)
	var spendBond *bondHold
	// The remainder of a hold funded from a starter allowance goes back to that
	// allowance account, never to the renter's transferable balance (P-14).
	refundTo := hold.Operator
	if closeSpend {
		refundTo = sh.refundAddr()
		// SpendHold escrows through Hold, so the spend hold also has a bond-hold
		// entry. If that entry is no longer pending, the escrow was already paid
		// out by the bond path (an expired, never-captured spend hold is refunded
		// whole by RefundExpiredHolds), so there is no remainder left to send.
		spendBond = n.bondHolds[spendHoldID]
		if spendBond == nil || spendBond.Status == bondStatusPending {
			remainder = new(big.Int).Sub(sh.Cap, sh.Spent)
		}
		if remainder.Sign() > 0 {
			if err := n.checkMoveLocked(sh.EscrowAddr, refundTo, remainder); err != nil {
				return fmt.Errorf("end rental: spend hold: %w", err)
			}
			entries = append(entries, ledger.BatchEntry{Kind: ledger.KindTokenTransfer, Payload: ledger.TokenTransfer{
				From: sh.EscrowAddr.String(), To: refundTo.String(), Amount: remainder.String(),
			}})
		}
		// Finish the bond-hold entry too. Left pending, it would make
		// RefundExpiredHolds try to refund the full cap from an emptied escrow
		// once the spend hold expires, and that error aborts the whole sweep.
		if spendBond != nil && spendBond.Status == bondStatusPending {
			entries = append(entries, ledger.BatchEntry{Kind: ledger.KindBondRelease, Payload: ledger.BondRelease{
				HoldID: spendHoldID, Status: bondStatusRefunded,
			}})
		}
		entries = append(entries, ledger.BatchEntry{Kind: ledger.KindSpendSettle, Payload: ledger.SpendSettle{
			HoldID: spendHoldID, Spent: sh.Spent.String(), Remainder: remainder.String(), Status: spendStatus,
		}})
	}

	if len(entries) == 0 {
		return nil
	}
	if err := n.recordBatch(entries); err != nil {
		return fmt.Errorf("end rental: record batch: %w", err)
	}
	// Mutate the cache only after the batch is durable.
	if releaseDeposit {
		hold.Status = bondStatusReleased
		_ = n.moveLocked(hold.EscrowAddr, hold.Operator, hold.Amount)
	}
	if closeSpend {
		if remainder.Sign() > 0 {
			_ = n.moveLocked(sh.EscrowAddr, refundTo, remainder)
		}
		if spendBond != nil && spendBond.Status == bondStatusPending {
			spendBond.Status = bondStatusRefunded
		}
		sh.Status = spendStatus
	}
	return nil
}
