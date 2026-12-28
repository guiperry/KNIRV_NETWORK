package token

import (
	"errors"
	"fmt"
	"math/big"
	"sort"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

// T-235 K3: batch settlement of matured two-phase captures. A reservation
// (spend_reserve, K2) pays nothing until it matures; SettleMatured pays every
// matured, undisputed, unpaid reservation in ONE ledger batch of
// spend_settle_capture entries, with the same split as a one-phase capture. It
// runs on the Oracle's bond-supervisor tick; CloseSpendHold pays its own hold's
// matured reservations in its close batch.

// ErrSettleMaxInvalid is returned when SettleMatured is asked for a batch of no
// reservations.
var ErrSettleMaxInvalid = errors.New("spend settle: max must be positive")

// SpendSettleSkip names a hold whose escrow did not cover its matured
// reservations. The hold was left untouched (no record, no move). With the K2
// rules this cannot happen (escrow = Cap at open, payouts only at settle, the
// close refund leaves reservations in the escrow), so a skip is an invariant
// alarm: the caller logs it as spend_settle_skipped.
type SpendSettleSkip struct {
	HoldID string
	Need   *big.Int
	Have   *big.Int
}

// SpendSettleReport is the outcome of one settle pass.
type SpendSettleReport struct {
	// Settled is the number of reservations paid out.
	Settled int
	// Skipped lists the holds left alone because their escrow was short.
	Skipped []SpendSettleSkip
}

// SettleMatured pays up to max matured reservations across all spend holds in
// one ledger batch and returns how many it paid. See SettleMaturedReport.
func (n *NRN) SettleMatured(now time.Time, max int) (int, error) {
	rep, err := n.SettleMaturedReport(now, max)
	return rep.Settled, err
}

// SpendSettleSkippedTotal is the number of holds a settle pass has skipped for
// a short escrow since the token started (the spend_settle_skipped metric).
func (n *NRN) SpendSettleSkippedTotal() uint64 {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.spendSettleSkipped
}

// SettleMaturedReport pays up to max reservations whose dispute window has
// closed (matures_at < now), that are not disputed and not yet paid. Holds are
// visited in hold-id order and reservations in call-id order, so the batch is
// deterministic. Hold expiry is ignored: a capture is refused after expiry, but
// a reservation made before it still settles (design v2 N1).
//
// Escrow coverage is checked per hold before anything is recorded. A hold whose
// escrow does not cover its matured reservations is skipped and reported; the
// other holds still settle (design v2-R5). The covered holds are written as ONE
// recordBatch; if it fails nothing moves. A closing hold with nothing left
// outstanding becomes settled in the same batch.
func (n *NRN) SettleMaturedReport(now time.Time, max int) (SpendSettleReport, error) {
	var rep SpendSettleReport
	if max <= 0 {
		return rep, ErrSettleMaxInvalid
	}
	n.mu.Lock()
	defer n.mu.Unlock()

	nowUnix := uint64(now.Unix())
	holdIDs := make([]string, 0, len(n.spendHolds))
	for id := range n.spendHolds {
		holdIDs = append(holdIDs, id)
	}
	sort.Strings(holdIDs)

	type holdPlan struct {
		sh     *spendHold
		calls  []string
		settle bool
	}
	var plans []holdPlan
	var entries []ledger.BatchEntry
	budget := max
	for _, id := range holdIDs {
		if budget == 0 {
			break
		}
		sh := n.spendHolds[id]
		calls := sh.maturedLocked(nowUnix, budget)
		if len(calls) == 0 {
			continue
		}
		need := sh.costOfLocked(calls)
		if err := n.checkMoveLocked(sh.EscrowAddr, sh.EscrowAddr, need); err != nil {
			rep.Skipped = append(rep.Skipped, SpendSettleSkip{
				HoldID: id, Need: need, Have: new(big.Int).Set(valueOrZero(n.balances[sh.EscrowAddr])),
			})
			n.spendSettleSkipped++
			continue
		}
		plan := holdPlan{sh: sh, calls: calls}
		entries = append(entries, settleEntriesLocked(sh, calls)...)
		if sh.Status == spendStatusClosing && new(big.Int).Sub(sh.outstandingLocked(), need).Sign() == 0 {
			plan.settle = true
			entries = append(entries, ledger.BatchEntry{Kind: ledger.KindSpendSettle, Payload: ledger.SpendSettle{
				HoldID: id, Spent: sh.Spent.String(), Remainder: "0", Status: spendStatusSettled,
			}})
		}
		plans = append(plans, plan)
		budget -= len(calls)
	}
	if len(entries) == 0 {
		return rep, nil
	}
	if err := n.recordBatch(entries); err != nil {
		return rep, fmt.Errorf("spend settle: record: %w", err)
	}
	// Mutate the cache only after the batch is durable. Coverage was checked per
	// hold above and the parts sum to each cost, so no move below can fail.
	for _, p := range plans {
		n.payReservationsLocked(p.sh, p.calls)
		if p.settle {
			p.sh.Status = spendStatusSettled
		}
		rep.Settled += len(p.calls)
	}
	return rep, nil
}

// maturedLocked returns, in call-id order, the reservations of sh whose window
// has closed (matures_at < now) and that are neither disputed nor paid. A
// positive limit bounds the result; 0 means no bound. Callers hold n.mu.
func (sh *spendHold) maturedLocked(nowUnix uint64, limit int) []string {
	var calls []string
	for callID, r := range sh.Reserved {
		if r.Disputed || r.Paid || r.MaturesAtUnix >= nowUnix {
			continue
		}
		calls = append(calls, callID)
	}
	sort.Strings(calls)
	if limit > 0 && len(calls) > limit {
		calls = calls[:limit]
	}
	return calls
}

// costOfLocked sums the cost of the named reservations. Callers hold n.mu.
func (sh *spendHold) costOfLocked(calls []string) *big.Int {
	sum := big.NewInt(0)
	for _, c := range calls {
		sum.Add(sum, sh.Reserved[c].Cost)
	}
	return sum
}

// settleEntriesLocked builds one spend_settle_capture entry per reservation,
// carrying the same split parts and destinations a one-phase capture records.
func settleEntriesLocked(sh *spendHold, calls []string) []ledger.BatchEntry {
	entries := make([]ledger.BatchEntry, 0, len(calls))
	for _, c := range calls {
		r := sh.Reserved[c]
		burn, publisher, host, expertAdvisor := spendSplit(r.Cost)
		entries = append(entries, ledger.BatchEntry{Kind: ledger.KindSpendSettleCapture, Payload: ledger.SpendSettleCapture{
			HoldID: sh.HoldID, CallID: c, ReceiptID: r.ReceiptID, Cost: r.Cost.String(),
			EscrowAddr: sh.EscrowAddr.String(),
			Burn:       burn.String(), Publisher: publisher.String(), Host: host.String(), ExpertAdvisor: expertAdvisor.String(),
			BurnAddr: spendSplitAddr("burn").String(), PubAddr: spendSplitAddr("publisher").String(),
			HostAddr: spendSplitAddr("host").String(), ExpertAdvisorAddr: spendSplitAddr("proctor").String(),
		}})
	}
	return entries
}

// payReservationsLocked applies the moves and the burn of recorded
// spend_settle_capture entries and marks the reservations paid. Spent is not
// changed: a reservation was counted in Spent when it was made. Call it only
// after the batch is durable and the escrow coverage was checked.
func (n *NRN) payReservationsLocked(sh *spendHold, calls []string) {
	for _, c := range calls {
		r := sh.Reserved[c]
		burn, publisher, host, expertAdvisor := spendSplit(r.Cost)
		for _, part := range []struct {
			role   string
			amount *big.Int
		}{{"burn", burn}, {"publisher", publisher}, {"host", host}, {"proctor", expertAdvisor}} {
			if part.amount.Sign() <= 0 {
				continue
			}
			_ = n.moveLocked(sh.EscrowAddr, spendSplitAddr(part.role), part.amount)
		}
		if burn.Sign() > 0 {
			n.totalSupply.Sub(n.totalSupply, burn)
		}
		r.Paid = true
	}
}
