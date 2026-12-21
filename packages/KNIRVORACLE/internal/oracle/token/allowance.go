package token

// Developer starter allowance (pivot §7, P-14: "Developers get 5 NRN").
//
// A developer is seeded once with a starter allowance. The allowance is a credit,
// not a transferable balance:
//
//   - It is held at an account derived from the developer's address
//     (starterAllowanceAddress). No key controls that account, so no signed
//     transfer or burn can ever name it as the sender, and it never shows in the
//     developer's own balance.
//   - It leaves that account only through SpendHoldFromStarterAllowance, which
//     escrows part of it as an ordinary per-Connection spend hold. From there the
//     normal path applies unchanged: Capture pays the §7 split for a metered call,
//     and CloseSpendHold / EndRental return the uncaptured remainder to the
//     allowance account (spendHold.RefundTo), never to the developer.
//
// The seed is real NRN moved from the token owner's balance, so total supply does
// not change and every capture is backed.
//
// The developer authorizes a starter-funded hold with the same SDK canonical
// bond-hold signature as an operator-funded one (signing.VerifyMessagePayload,
// registry domain, bond-hold purpose). No other signing code is used here.

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// Starter-allowance errors.
var (
	// ErrStarterNotConfigured is returned by GrantStarterAllowance while no
	// amount has been set with SetStarterAllowance. No grant is made (fail closed).
	ErrStarterNotConfigured = errors.New("starter allowance: amount is not configured")
	// ErrStarterNotDeveloper is returned by GrantStarterAllowance for any tier
	// other than StarterTierDeveloper. Other tiers are never seeded.
	ErrStarterNotDeveloper = errors.New("starter allowance: only the developer tier is seeded")
	// ErrStarterNotGranted is returned by SpendHoldFromStarterAllowance when the
	// signer was never seeded.
	ErrStarterNotGranted = errors.New("starter allowance: not granted to this address")
)

// StarterTierDeveloper is the only plan tier that is seeded with a starter
// allowance (P-14). It matches the "Developer" plan on the pricing page.
const StarterTierDeveloper = "developer"

// starterAllowanceAddress derives the account that holds a developer's starter
// allowance, mirroring the bond escrow derivation (bondEscrowAddress).
func starterAllowanceAddress(developer types.Address) types.Address {
	sum := sha256.Sum256([]byte("knirv.oracle.starter.allowance:" + developer.String()))
	addr, _ := types.AddressFromBytes(sum[:20])
	return addr
}

// SetStarterAllowance configures the starter allowance in base units. It MUST come
// from configuration, never from a request. The amount must be positive. Changing
// it later affects only developers seeded afterwards.
func (n *NRN) SetStarterAllowance(amount *big.Int) error {
	if amount == nil || amount.Sign() <= 0 {
		return fmt.Errorf("starter allowance: amount must be positive")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.starterAmount = new(big.Int).Set(amount)
	return nil
}

// StarterAllowanceAmount returns the configured starter allowance in base units,
// or nil when none is configured.
func (n *NRN) StarterAllowanceAmount() *big.Int {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if n.starterAmount == nil {
		return nil
	}
	return new(big.Int).Set(n.starterAmount)
}

// GrantStarterAllowance seeds a developer with the configured starter allowance,
// once. It returns true when the allowance was seeded by this call and false when
// the developer was already seeded (an idempotent no-op: nothing moves, so a
// retried Cortex creation is safe).
//
// Only StarterTierDeveloper is seeded; any other tier returns
// ErrStarterNotDeveloper. The amount moves from the token owner's balance to the
// developer's allowance account; a short owner balance returns
// types.ErrInsufficientBalance with nothing recorded and nothing moved.
//
// Like ConsumeHold it takes no signature: the caller has already authenticated the
// Cortex creation and established the tier.
//
// Atomicity: the move and the seeded mark are ONE ledger record, written before
// the in-memory state changes.
func (n *NRN) GrantStarterAllowance(developer types.Address, tier string) (bool, error) {
	if tier != StarterTierDeveloper {
		return false, fmt.Errorf("%w (tier %q)", ErrStarterNotDeveloper, tier)
	}
	if developer.IsZero() {
		return false, fmt.Errorf("starter allowance: developer address is required")
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	if n.starterAmount == nil || n.starterAmount.Sign() <= 0 {
		return false, ErrStarterNotConfigured
	}
	if _, seeded := n.starterGrants[developer]; seeded {
		return false, nil
	}
	funder := n.owner
	if developer == funder {
		return false, fmt.Errorf("starter allowance: the token owner cannot be seeded")
	}
	amount := new(big.Int).Set(n.starterAmount)
	allowance := starterAllowanceAddress(developer)
	// Validate sufficiency before any durable write (same order as Hold).
	if err := n.checkMoveLocked(funder, allowance, amount); err != nil {
		return false, fmt.Errorf("starter allowance: owner balance: %w", err)
	}
	if err := n.record(ledger.KindStarterAllowance, ledger.StarterAllowance{
		Developer: developer.String(), Funder: funder.String(),
		AllowanceAddr: allowance.String(), Amount: amount.String(),
	}); err != nil {
		return false, fmt.Errorf("starter allowance: record: %w", err)
	}
	// Mutate the cache only after the record is durable.
	_ = n.moveLocked(funder, allowance, amount)
	if n.starterGrants == nil {
		n.starterGrants = map[types.Address]*big.Int{}
	}
	n.starterGrants[developer] = amount
	return true, nil
}

// StarterAllowanceGranted reports whether the developer was ever seeded.
func (n *NRN) StarterAllowanceGranted(developer types.Address) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	_, seeded := n.starterGrants[developer]
	return seeded
}

// StarterAllowanceBalance returns the developer's unspent, unheld starter
// allowance. It is zero for an address that was never seeded. The part currently
// escrowed in an open spend hold is not included until that hold closes.
func (n *NRN) StarterAllowanceBalance(developer types.Address) *big.Int {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if _, seeded := n.starterGrants[developer]; !seeded {
		return big.NewInt(0)
	}
	return new(big.Int).Set(valueOrZero(n.balances[starterAllowanceAddress(developer)]))
}

// SpendHoldFromStarterAllowance opens a per-Connection spend hold whose cap is
// escrowed from the developer's starter allowance instead of the developer's own
// balance. It is the only way the allowance leaves its account.
//
// The developer authorizes it exactly as an operator authorizes SpendHold: an SDK
// bond-hold signature over the canonical BondHold, bound to the trusted root
// registry id, with hold.Operator the developer. The hold id MUST be
// SpendHoldIDForConnection(connectionID).
//
// The resulting hold is an ordinary spend hold: Capture, CloseSpendHold, EndRental
// and GetSpendHold work on it unchanged, and the bond-level Release / Refund /
// ConsumeHold and the expiry sweep refuse it as they refuse any spend hold. Its
// uncaptured remainder returns to the allowance account, not to the developer.
//
// A cap above the unheld allowance returns types.ErrInsufficientBalance with
// nothing recorded and nothing moved. Re-opening the same Connection with the same
// developer and cap is an idempotent no-op while the hold is open; a hold that was
// opened by the operator-funded path, or with different values, is rejected with
// ErrSpendHoldMismatch, and a settled hold with ErrSpendHoldClosed.
//
// Atomicity: unlike SpendHold, the escrow move, the bond-hold entry and the
// spend-hold entry are validated and committed under one lock as ONE ledger batch,
// so there is no moment at which the escrow exists without its spend hold.
func (n *NRN) SpendHoldFromStarterAllowance(connectionID, holdID string, hold knirvsigning.BondHold, signed knirvsigning.SignedMessage, now time.Time) error {
	if connectionID == "" {
		return fmt.Errorf("starter spend hold: connection id is required")
	}
	if holdID == "" {
		return fmt.Errorf("starter spend hold: hold id is required")
	}
	if holdID != SpendHoldIDForConnection(connectionID) {
		return fmt.Errorf("starter spend hold: %w (id %q is not the nonce for connection %q)", ErrSpendHoldMismatch, holdID, connectionID)
	}
	rootRegistryID := n.RootRegistryID()
	if rootRegistryID == "" {
		return fmt.Errorf("starter spend hold: root registry id is not configured")
	}
	// The same verification as Hold (bond.go): canonical BondHold payload, registry
	// domain, bond-hold purpose, the Oracle's own chain id.
	payload, err := json.Marshal(hold)
	if err != nil {
		return fmt.Errorf("starter spend hold: encode payload: %w", err)
	}
	if err := knirvsigning.VerifyMessagePayload(signed, knirvsigning.RegistryDomain, knirvsigning.PurposeBondHold, n.ChainID(), payload, now); err != nil {
		return fmt.Errorf("starter spend hold: %w", err)
	}
	if hold.HoldID != holdID {
		return fmt.Errorf("starter spend hold: hold id mismatch")
	}
	if hold.RootRegistryID != rootRegistryID {
		return fmt.Errorf("starter spend hold: root registry id mismatch")
	}
	developer, err := types.AddressFromString(hold.Operator)
	if err != nil {
		return fmt.Errorf("starter spend hold: developer address: %w", err)
	}
	if signed.Address != developer.String() {
		return fmt.Errorf("starter spend hold: signature does not authorize the named developer")
	}
	amount, ok := new(big.Int).SetString(hold.Amount, 10)
	if !ok || amount.Sign() <= 0 {
		return fmt.Errorf("starter spend hold: invalid cap %q", hold.Amount)
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	if _, seeded := n.starterGrants[developer]; !seeded {
		return fmt.Errorf("starter spend hold: %w (%s)", ErrStarterNotGranted, developer)
	}
	allowance := starterAllowanceAddress(developer)
	if existing, exists := n.spendHolds[holdID]; exists {
		if spendHoldDone(existing.Status) {
			return fmt.Errorf("starter spend hold: %w (%s)", ErrSpendHoldClosed, holdID)
		}
		// Only an exact replay of a starter-funded Connection open is accepted.
		if existing.ConnectionID != connectionID || existing.Operator != developer ||
			existing.Cap.Cmp(amount) != 0 || existing.RefundTo != allowance ||
			existing.Class != ledger.SpendClassConnection {
			return fmt.Errorf("starter spend hold: %w (%s)", ErrSpendHoldMismatch, holdID)
		}
		return nil
	}
	// The id must not already back any escrow: this call creates the escrow itself,
	// so it never adopts one that another path funded.
	if _, taken := n.bondHolds[holdID]; taken {
		return fmt.Errorf("starter spend hold: %w (id %s already backs an escrow)", ErrSpendHoldMismatch, holdID)
	}
	escrow := bondEscrowAddress(holdID)
	// Validate sufficiency before any durable write: the cap must fit in the
	// allowance that is not already held.
	if err := n.checkMoveLocked(allowance, escrow, amount); err != nil {
		return fmt.Errorf("starter spend hold: allowance: %w", err)
	}
	if err := n.recordBatch([]ledger.BatchEntry{
		{Kind: ledger.KindTokenTransfer, Payload: ledger.TokenTransfer{
			From: allowance.String(), To: escrow.String(), Amount: amount.String(),
		}},
		{Kind: ledger.KindBondHold, Payload: ledger.BondHold{
			HoldID: holdID, Operator: developer.String(), Amount: amount.String(),
			RootRegistryID: hold.RootRegistryID, ExpiresAtUnix: hold.ExpiresAtUnix,
			EscrowAddr: escrow.String(), Status: bondStatusPending,
		}},
		{Kind: ledger.KindSpendHold, Payload: ledger.SpendHold{
			HoldID: holdID, ConnectionID: connectionID, Operator: developer.String(),
			Cap: amount.String(), RootRegistryID: hold.RootRegistryID,
			ExpiresAtUnix: hold.ExpiresAtUnix, EscrowAddr: escrow.String(), Status: spendStatusPending,
			RefundAddr: allowance.String(), Class: ledger.SpendClassConnection,
		}},
	}); err != nil {
		return fmt.Errorf("starter spend hold: record batch: %w", err)
	}
	// Mutate the cache only after the batch is durable.
	_ = n.moveLocked(allowance, escrow, amount)
	n.bondHolds[holdID] = &bondHold{
		HoldID: holdID, Operator: developer, Amount: new(big.Int).Set(amount),
		RootRegistryID: hold.RootRegistryID, ExpiresAtUnix: hold.ExpiresAtUnix,
		EscrowAddr: escrow, Status: bondStatusPending,
	}
	n.spendHolds[holdID] = &spendHold{
		HoldID:         holdID,
		ConnectionID:   connectionID,
		Operator:       developer,
		Cap:            new(big.Int).Set(amount),
		Spent:          big.NewInt(0),
		RootRegistryID: hold.RootRegistryID,
		ExpiresAtUnix:  hold.ExpiresAtUnix,
		EscrowAddr:     escrow,
		Status:         spendStatusPending,
		Captures:       map[string]*big.Int{},
		RefundTo:       allowance,
		Class:          ledger.SpendClassConnection,
	}
	return nil
}

// HydrateStarterAllowances replaces the in-memory record of seeded developers with
// the state replayed from the ledger. Without it a restarted or promoted Oracle
// would seed an already-seeded developer a second time and would refuse that
// developer's starter-funded holds. Call it right after Hydrate.
func (n *NRN) HydrateStarterAllowances(starters map[string]ledger.StarterState) error {
	restored := make(map[types.Address]*big.Int, len(starters))
	for raw, st := range starters {
		developer, err := types.AddressFromString(raw)
		if err != nil {
			return fmt.Errorf("hydrate starter allowance %q: %w", raw, err)
		}
		amount, ok := new(big.Int).SetString(st.Amount, 10)
		if !ok {
			return fmt.Errorf("hydrate starter allowance %q amount: not a decimal integer", raw)
		}
		restored[developer] = amount
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.starterGrants = restored
	return nil
}
