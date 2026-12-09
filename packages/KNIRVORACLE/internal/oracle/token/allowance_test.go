package token

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// testStarterAmount is the starter allowance the tests configure. The production
// value comes from configuration (SetStarterAllowance); see the report's question
// on the base-unit value of 5 NRN.
const testStarterAmount = 5_000_000

// testOwnerSupply is the owner balance newBondTestEnv starts with.
const testOwnerSupply = 1_000_000_000

// newStarterEnv returns a bond test env whose hold signer is a fresh developer
// that owns no NRN, with the starter allowance configured.
func newStarterEnv(t *testing.T) *bondTestEnv {
	t.Helper()
	env := newBondTestEnv(t)
	dev, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	env.operatorKP = dev
	if err := env.nrn.SetStarterAllowance(big.NewInt(testStarterAmount)); err != nil {
		t.Fatalf("set starter allowance: %v", err)
	}
	return env
}

// dev is the developer address (the env's hold signer).
func (e *bondTestEnv) dev() types.Address { return e.operatorKP.Address }

// seedDeveloper grants the developer its starter allowance.
func (e *bondTestEnv) seedDeveloper(t *testing.T) {
	t.Helper()
	granted, err := e.nrn.GrantStarterAllowance(e.dev(), StarterTierDeveloper)
	if err != nil {
		t.Fatalf("grant starter allowance: %v", err)
	}
	if !granted {
		t.Fatal("grant starter allowance: developer was already seeded")
	}
}

// openStarterHold opens a starter-funded spend hold signed by the developer.
func (e *bondTestEnv) openStarterHold(t *testing.T, conn string, capAmount int64, expiry time.Time) string {
	t.Helper()
	holdID := spendHoldID(conn)
	hold, signed := e.signBondHold(t, holdID, capAmount, expiry)
	if err := e.nrn.SpendHoldFromStarterAllowance(conn, holdID, hold, signed, time.Now()); err != nil {
		t.Fatalf("starter spend hold: %v", err)
	}
	return holdID
}

// allowance is the developer's unheld starter allowance.
func (e *bondTestEnv) allowance() int64 {
	return e.nrn.StarterAllowanceBalance(e.dev()).Int64()
}

// devBalance is the developer's own, transferable balance.
func (e *bondTestEnv) devBalance() int64 { return e.nrn.GetBalance(e.dev()).Int64() }

// signTransferAs signs an oracle-transfer envelope for the given from/to with kp.
func (e *bondTestEnv) signTransferAs(t *testing.T, kp *crypto.KeyPair, from, to types.Address, amount int64, nonce uint64) knirvsigning.SignedMessage {
	t.Helper()
	txData := fmt.Sprintf("transfer:%s:%s:%s:%d", from.String(), to.String(), big.NewInt(amount).String(), nonce)
	signed, err := knirvsigning.SignMessage(ethcrypto.FromECDSA(kp.PrivateKey), knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        "knirv.oracle",
		Purpose:       "oracle-transfer",
		ChainID:       e.nrn.ChainID(),
		Nonce:         fmt.Sprint(nonce),
		IssuedAtUnix:  time.Now().Unix(),
		ExpiresAtUnix: time.Now().Add(time.Hour).Unix(),
		Payload:       []byte(txData),
	})
	if err != nil {
		t.Fatalf("sign transfer: %v", err)
	}
	return signed
}

// TestStarterGrantSeedsDeveloperOnce: a new developer shows the configured
// allowance, funded from the owner with total supply unchanged, and its own
// transferable balance stays zero. A second grant is a no-op.
func TestStarterGrantSeedsDeveloperOnce(t *testing.T) {
	env := newStarterEnv(t)
	if env.nrn.StarterAllowanceGranted(env.dev()) || env.allowance() != 0 {
		t.Fatal("developer must not be seeded before the grant")
	}
	env.seedDeveloper(t)

	if got := env.allowance(); got != testStarterAmount {
		t.Fatalf("allowance = %d, want %d", got, testStarterAmount)
	}
	if !env.nrn.StarterAllowanceGranted(env.dev()) {
		t.Fatal("developer not marked as seeded")
	}
	if got := env.devBalance(); got != 0 {
		t.Fatalf("developer transferable balance = %d, want 0 (the allowance is a credit)", got)
	}
	if got := env.nrn.GetBalance(env.nrn.Owner()).Int64(); got != testOwnerSupply-testStarterAmount {
		t.Fatalf("owner balance = %d, want %d", got, testOwnerSupply-testStarterAmount)
	}
	if got := env.nrn.TotalSupply().Int64(); got != testOwnerSupply {
		t.Fatalf("total supply = %d, want %d (a grant mints nothing)", got, testOwnerSupply)
	}
	if len(env.recorded) != 1 || env.recorded[0].Kind != ledger.KindStarterAllowance {
		t.Fatalf("recorded = %+v, want exactly one %s record", env.recorded, ledger.KindStarterAllowance)
	}

	granted, err := env.nrn.GrantStarterAllowance(env.dev(), StarterTierDeveloper)
	if err != nil || granted {
		t.Fatalf("second grant = (%v, %v), want (false, nil)", granted, err)
	}
	if got := env.allowance(); got != testStarterAmount {
		t.Fatalf("allowance after second grant = %d, want %d", got, testStarterAmount)
	}
	if got := env.nrn.GetBalance(env.nrn.Owner()).Int64(); got != testOwnerSupply-testStarterAmount {
		t.Fatalf("owner balance after second grant = %d, want %d", got, testOwnerSupply-testStarterAmount)
	}
	if len(env.recorded) != 1 {
		t.Fatalf("second grant wrote %d more records, want 0", len(env.recorded)-1)
	}
}

// TestStarterGrantRefusesNonDeveloperTier: no other tier is seeded.
func TestStarterGrantRefusesNonDeveloperTier(t *testing.T) {
	for _, tier := range []string{"professional", "enterprise", "investor", "", "Developer"} {
		t.Run("tier="+tier, func(t *testing.T) {
			env := newStarterEnv(t)
			granted, err := env.nrn.GrantStarterAllowance(env.dev(), tier)
			if !errors.Is(err, ErrStarterNotDeveloper) || granted {
				t.Fatalf("grant = (%v, %v), want (false, ErrStarterNotDeveloper)", granted, err)
			}
			if env.nrn.StarterAllowanceGranted(env.dev()) || env.allowance() != 0 {
				t.Fatal("a non-developer tier was seeded")
			}
			if got := env.nrn.GetBalance(env.nrn.Owner()).Int64(); got != testOwnerSupply {
				t.Fatalf("owner balance = %d, want %d", got, testOwnerSupply)
			}
			if len(env.recorded) != 0 {
				t.Fatalf("recorded %d records, want 0", len(env.recorded))
			}
		})
	}
}

// TestStarterGrantRequiresConfiguredAmount: with no configured amount nothing is
// granted, and a non-positive amount cannot be configured.
func TestStarterGrantRequiresConfiguredAmount(t *testing.T) {
	env := newBondTestEnv(t)
	if env.nrn.StarterAllowanceAmount() != nil {
		t.Fatal("starter amount must be unset by default")
	}
	granted, err := env.nrn.GrantStarterAllowance(freshAddr(t), StarterTierDeveloper)
	if !errors.Is(err, ErrStarterNotConfigured) || granted {
		t.Fatalf("grant = (%v, %v), want (false, ErrStarterNotConfigured)", granted, err)
	}
	if len(env.recorded) != 0 {
		t.Fatalf("recorded %d records, want 0", len(env.recorded))
	}
	for _, bad := range []*big.Int{nil, big.NewInt(0), big.NewInt(-1)} {
		if err := env.nrn.SetStarterAllowance(bad); err == nil {
			t.Fatalf("SetStarterAllowance(%v) accepted a non-positive amount", bad)
		}
	}
	if err := env.nrn.SetStarterAllowance(big.NewInt(testStarterAmount)); err != nil {
		t.Fatal(err)
	}
	if got := env.nrn.StarterAllowanceAmount(); got == nil || got.Int64() != testStarterAmount {
		t.Fatalf("configured amount = %v, want %d", got, testStarterAmount)
	}
}

// TestStarterGrantRefusesZeroAndOwner: the zero address and the token owner (the
// funder) are never seeded.
func TestStarterGrantRefusesZeroAndOwner(t *testing.T) {
	env := newStarterEnv(t)
	if granted, err := env.nrn.GrantStarterAllowance(types.Address{}, StarterTierDeveloper); err == nil || granted {
		t.Fatalf("zero address grant = (%v, %v), want an error", granted, err)
	}
	if granted, err := env.nrn.GrantStarterAllowance(env.nrn.Owner(), StarterTierDeveloper); err == nil || granted {
		t.Fatalf("owner grant = (%v, %v), want an error", granted, err)
	}
	if len(env.recorded) != 0 {
		t.Fatalf("recorded %d records, want 0", len(env.recorded))
	}
}

// TestStarterGrantShortOwnerBalanceGrantsNothing: when the owner cannot fund the
// allowance nothing is recorded and the developer is not marked.
func TestStarterGrantShortOwnerBalanceGrantsNothing(t *testing.T) {
	env := newStarterEnv(t)
	env.nrn.balances[env.nrn.Owner()] = big.NewInt(testStarterAmount - 1)
	granted, err := env.nrn.GrantStarterAllowance(env.dev(), StarterTierDeveloper)
	if !errors.Is(err, types.ErrInsufficientBalance) || granted {
		t.Fatalf("grant = (%v, %v), want (false, ErrInsufficientBalance)", granted, err)
	}
	if env.nrn.StarterAllowanceGranted(env.dev()) || len(env.recorded) != 0 {
		t.Fatal("a short owner balance still seeded or recorded")
	}
}

// TestStarterAllowanceSpendsThroughHoldAndCapture: the allowance is usable through
// the normal hold / capture / close path. A capture pays the §7 split; the
// uncaptured remainder returns to the allowance, not to the developer.
func TestStarterAllowanceSpendsThroughHoldAndCapture(t *testing.T) {
	env := newStarterEnv(t)
	env.seedDeveloper(t)
	holdID := env.openStarterHold(t, "conn-a", 3_000_000, time.Now().Add(time.Hour))

	if got := env.allowance(); got != 2_000_000 {
		t.Fatalf("allowance after hold = %d, want 2000000", got)
	}
	if got := env.balanceOf(holdID); got != 3_000_000 {
		t.Fatalf("escrow after hold = %d, want 3000000", got)
	}
	sh, err := env.nrn.GetSpendHold(holdID)
	if err != nil {
		t.Fatal(err)
	}
	if sh.Operator != env.dev() || sh.Cap.Int64() != 3_000_000 || sh.Status != spendStatusPending {
		t.Fatalf("spend hold = operator %s cap %s status %q", sh.Operator, sh.Cap, sh.Status)
	}

	if err := env.nrn.Capture(holdID, "call-1", big.NewInt(1_000_000), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	for role, want := range map[string]int64{"burn": 500_000, "publisher": 250_000, "host": 150_000, "proctor": 100_000} {
		if got := env.nrn.GetBalance(spendSplitAddr(role)).Int64(); got != want {
			t.Fatalf("%s share = %d, want %d", role, got, want)
		}
	}
	if got := env.nrn.TotalSupply().Int64(); got != testOwnerSupply-500_000 {
		t.Fatalf("total supply = %d, want %d (the burn share)", got, testOwnerSupply-500_000)
	}
	// The cap still bounds captures.
	if err := env.nrn.Capture(holdID, "call-2", big.NewInt(2_000_001), time.Now()); !errors.Is(err, ErrSpendHoldExhausted) {
		t.Fatalf("over-cap capture = %v, want ErrSpendHoldExhausted", err)
	}

	if err := env.nrn.CloseSpendHold(holdID, time.Now()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if got := env.allowance(); got != 4_000_000 {
		t.Fatalf("allowance after close = %d, want 4000000 (2000000 unheld + 2000000 remainder)", got)
	}
	if got := env.devBalance(); got != 0 {
		t.Fatalf("developer transferable balance after close = %d, want 0", got)
	}
	if got := env.balanceOf(holdID); got != 0 {
		t.Fatalf("escrow after close = %d, want 0", got)
	}

	// What is left can back another Connection, and no more than what is left.
	hold, signed := env.signBondHold(t, spendHoldID("conn-b"), 4_000_001, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHoldFromStarterAllowance("conn-b", spendHoldID("conn-b"), hold, signed, time.Now()); !errors.Is(err, types.ErrInsufficientBalance) {
		t.Fatalf("hold above the remaining allowance = %v, want ErrInsufficientBalance", err)
	}
	env.openStarterHold(t, "conn-c", 4_000_000, time.Now().Add(time.Hour))
	if got := env.allowance(); got != 0 {
		t.Fatalf("allowance after second hold = %d, want 0", got)
	}
}

// TestStarterAllowanceCannotBeTransferredOut: the developer cannot move the
// allowance with a signed transfer, cannot use it to fund an operator-funded hold,
// and no bond-level path or expiry sweep moves a starter-funded escrow.
func TestStarterAllowanceCannotBeTransferredOut(t *testing.T) {
	env := newStarterEnv(t)
	env.seedDeveloper(t)
	devKP := env.operatorKP
	other := freshAddr(t)
	allowanceAddr := starterAllowanceAddress(env.dev())

	// A signed transfer from the developer's own address finds no balance.
	signed := env.signTransferAs(t, devKP, env.dev(), other, 1, 0)
	if _, err := env.nrn.TransferSigned(env.dev(), other, big.NewInt(1), 0, signed); !errors.Is(err, types.ErrInsufficientBalance) {
		t.Fatalf("transfer from the developer = %v, want ErrInsufficientBalance", err)
	}
	// A transfer that names the allowance account as sender is not authorized by
	// the developer's key (no key controls that account).
	signed = env.signTransferAs(t, devKP, allowanceAddr, other, 1, 0)
	_, err := env.nrn.TransferSigned(allowanceAddr, other, big.NewInt(1), 0, signed)
	if err == nil || !strings.Contains(err.Error(), "signature does not match from address") {
		t.Fatalf("transfer from the allowance account = %v, want a signer mismatch", err)
	}
	// The operator-funded hold path draws on the developer's own balance, not the
	// allowance.
	hold, holdSigned := env.signBondHold(t, spendHoldID("conn-own"), 1_000, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHold("conn-own", spendHoldID("conn-own"), hold, holdSigned, time.Now()); !errors.Is(err, types.ErrInsufficientBalance) {
		t.Fatalf("operator-funded hold by a developer with no balance = %v, want ErrInsufficientBalance", err)
	}
	if got := env.allowance(); got != testStarterAmount {
		t.Fatalf("allowance = %d, want %d (untouched)", got, testStarterAmount)
	}

	// A starter-funded escrow leaves only through Capture and Close.
	expiry := time.Now().Add(time.Hour)
	holdID := env.openStarterHold(t, "conn-x", 2_000_000, expiry)
	rel, relSigned := env.signBondRelease(t, holdID, "boot-chain", env.dev())
	if err := env.nrn.Release(holdID, rel, relSigned, time.Now()); err == nil {
		t.Fatal("bond Release moved a starter-funded escrow")
	}
	if err := env.nrn.ConsumeHold(holdID, "boot-chain", env.dev()); err == nil {
		t.Fatal("ConsumeHold bound a starter-funded escrow")
	}
	after := expiry.Add(time.Hour)
	if err := env.nrn.Refund(holdID, after); err == nil {
		t.Fatal("bond Refund moved a starter-funded escrow")
	}
	if swept, err := env.nrn.RefundExpiredHolds(after); err != nil || swept != 0 {
		t.Fatalf("expiry sweep = (%d, %v), want (0, nil)", swept, err)
	}
	if got := env.devBalance(); got != 0 {
		t.Fatalf("developer transferable balance = %d, want 0", got)
	}
	if got := env.nrn.GetBalance(other).Int64(); got != 0 {
		t.Fatalf("third party balance = %d, want 0", got)
	}
	if got := env.allowance() + env.balanceOf(holdID); got != testStarterAmount {
		t.Fatalf("allowance + escrow = %d, want %d", got, testStarterAmount)
	}

	// Closing after expiry still returns the remainder to the allowance.
	if err := env.nrn.CloseSpendHold(holdID, after); err != nil {
		t.Fatalf("close after expiry: %v", err)
	}
	if env.allowance() != testStarterAmount || env.devBalance() != 0 {
		t.Fatalf("after close: allowance %d (want %d), developer balance %d (want 0)", env.allowance(), testStarterAmount, env.devBalance())
	}
}

// TestStarterHoldsCannotOverdrawAcrossConnections: two Connections cannot both
// hold the same allowance, and a refused hold records nothing.
func TestStarterHoldsCannotOverdrawAcrossConnections(t *testing.T) {
	env := newStarterEnv(t)
	env.seedDeveloper(t)
	env.openStarterHold(t, "conn-1", 3_000_000, time.Now().Add(time.Hour))
	before := len(env.recorded)

	id2 := spendHoldID("conn-2")
	hold, signed := env.signBondHold(t, id2, 3_000_000, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHoldFromStarterAllowance("conn-2", id2, hold, signed, time.Now()); !errors.Is(err, types.ErrInsufficientBalance) {
		t.Fatalf("second hold = %v, want ErrInsufficientBalance", err)
	}
	if len(env.recorded) != before {
		t.Fatalf("refused hold wrote %d records, want 0", len(env.recorded)-before)
	}
	if _, err := env.nrn.GetSpendHold(id2); !errors.Is(err, ErrSpendHoldUnknown) {
		t.Fatalf("refused hold left a spend hold: %v", err)
	}
	if _, err := env.nrn.GetHold(id2); err == nil {
		t.Fatal("refused hold left a bond escrow entry")
	}
	if got := env.allowance(); got != 2_000_000 {
		t.Fatalf("allowance = %d, want 2000000", got)
	}
}

// TestStarterHoldRequiresGrantAndDerivedID: an address that was never seeded has
// no allowance to hold, even if it owns NRN, and the hold id must be the
// Connection's nonce.
func TestStarterHoldRequiresGrantAndDerivedID(t *testing.T) {
	env := newBondTestEnv(t) // the env operator owns 100000 NRN and is not seeded
	if err := env.nrn.SetStarterAllowance(big.NewInt(testStarterAmount)); err != nil {
		t.Fatal(err)
	}
	id := spendHoldID("conn-n")
	hold, signed := env.signBondHold(t, id, 1_000, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHoldFromStarterAllowance("conn-n", id, hold, signed, time.Now()); !errors.Is(err, ErrStarterNotGranted) {
		t.Fatalf("unseeded hold = %v, want ErrStarterNotGranted", err)
	}
	if got := env.operatorBalance(); got != 100_000 {
		t.Fatalf("operator balance = %d, want 100000 (untouched)", got)
	}

	env.seedDeveloper(t)
	hold, signed = env.signBondHold(t, "not-the-nonce", 1_000, time.Now().Add(time.Hour))
	if err := env.nrn.SpendHoldFromStarterAllowance("conn-n", "not-the-nonce", hold, signed, time.Now()); !errors.Is(err, ErrSpendHoldMismatch) {
		t.Fatalf("non-derived id = %v, want ErrSpendHoldMismatch", err)
	}
	// A hold signed by someone else for this developer is refused.
	stranger, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	forged := knirvsigning.BondHold{
		HoldID: id, Operator: env.dev().String(), Amount: "1000",
		RootRegistryID: env.rootRegistryID, ExpiresAtUnix: uint64(time.Now().Add(time.Hour).Unix()),
	}
	payload, _ := json.Marshal(forged)
	forgedSigned, err := knirvsigning.SignMessage(ethcrypto.FromECDSA(stranger.PrivateKey), knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        knirvsigning.RegistryDomain,
		Purpose:       knirvsigning.PurposeBondHold,
		ChainID:       env.nrn.ChainID(),
		Nonce:         "bond-hold:" + id,
		IssuedAtUnix:  time.Now().Unix(),
		ExpiresAtUnix: time.Now().Add(time.Hour).Unix(),
		Payload:       payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.nrn.SpendHoldFromStarterAllowance("conn-n", id, forged, forgedSigned, time.Now()); err == nil {
		t.Fatal("a hold not signed by the developer was accepted")
	}
	if got := env.allowance(); got != testStarterAmount {
		t.Fatalf("allowance = %d, want %d (untouched)", got, testStarterAmount)
	}
}

// TestStarterHoldReopenAndPathMixing: an exact replay is a no-op; a different cap,
// or the operator-funded path on a starter-funded hold (and the reverse), is
// refused; a closed hold cannot be reopened.
func TestStarterHoldReopenAndPathMixing(t *testing.T) {
	env := newStarterEnv(t)
	env.seedDeveloper(t)
	expiry := time.Now().Add(time.Hour)
	id := spendHoldID("conn-r")
	hold, signed := env.signBondHold(t, id, 3_000_000, expiry)
	if err := env.nrn.SpendHoldFromStarterAllowance("conn-r", id, hold, signed, time.Now()); err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := env.nrn.SpendHoldFromStarterAllowance("conn-r", id, hold, signed, time.Now()); err != nil {
		t.Fatalf("exact replay: %v", err)
	}
	if got := env.allowance(); got != 2_000_000 {
		t.Fatalf("allowance after replay = %d, want 2000000 (held once)", got)
	}
	other, otherSigned := env.signBondHold(t, id, 1_000_000, expiry)
	if err := env.nrn.SpendHoldFromStarterAllowance("conn-r", id, other, otherSigned, time.Now()); !errors.Is(err, ErrSpendHoldMismatch) {
		t.Fatalf("different cap = %v, want ErrSpendHoldMismatch", err)
	}
	// The same signed hold through the operator-funded path must not be reported
	// as an open operator-funded hold.
	if err := env.nrn.SpendHold("conn-r", id, hold, signed, time.Now()); !errors.Is(err, ErrSpendHoldMismatch) {
		t.Fatalf("operator-funded open of a starter-funded hold = %v, want ErrSpendHoldMismatch", err)
	}
	if err := env.nrn.CloseSpendHold(id, time.Now()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := env.nrn.SpendHoldFromStarterAllowance("conn-r", id, hold, signed, time.Now()); !errors.Is(err, ErrSpendHoldClosed) {
		t.Fatalf("reopen after close = %v, want ErrSpendHoldClosed", err)
	}
	if got := env.allowance(); got != testStarterAmount {
		t.Fatalf("allowance after close = %d, want %d", got, testStarterAmount)
	}

	// The reverse: an operator-funded hold is never adopted by the starter path.
	env.nrn.balances[env.dev()] = big.NewInt(10_000)
	ownID := env.openSpendHold(t, "conn-own", 1_000, expiry)
	ownHold, ownSigned := env.signBondHold(t, ownID, 1_000, expiry)
	if err := env.nrn.SpendHoldFromStarterAllowance("conn-own", ownID, ownHold, ownSigned, time.Now()); !errors.Is(err, ErrSpendHoldMismatch) {
		t.Fatalf("starter open of an operator-funded hold = %v, want ErrSpendHoldMismatch", err)
	}
	if err := env.nrn.CloseSpendHold(ownID, time.Now()); err != nil {
		t.Fatalf("close own hold: %v", err)
	}
	if got := env.devBalance(); got != 10_000 {
		t.Fatalf("developer balance after closing its own hold = %d, want 10000 (operator-funded holds still refund to the operator)", got)
	}
	if got := env.allowance(); got != testStarterAmount {
		t.Fatalf("allowance = %d, want %d", got, testStarterAmount)
	}
}

// TestEndRentalReturnsStarterRemainderToAllowance: ending a rental whose spend
// hold was starter-funded returns the deposit to the renter and the uncaptured
// remainder to the allowance, never to the renter's transferable balance.
func TestEndRentalReturnsStarterRemainderToAllowance(t *testing.T) {
	env := newStarterEnv(t)
	env.seedDeveloper(t)
	env.nrn.balances[env.dev()] = big.NewInt(10_000) // the developer's own NRN, for the deposit
	depositID := env.openRentalDeposit(t, "dep-starter", 5_000, time.Now().Add(time.Hour))
	spendID := env.openStarterHold(t, "conn-rental", 1_000_000, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(spendID, "call-1", big.NewInt(200_000), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}

	if err := env.nrn.EndRental(depositID, spendID, time.Now()); err != nil {
		t.Fatalf("end rental: %v", err)
	}
	if got := env.devBalance(); got != 10_000 {
		t.Fatalf("developer balance = %d, want 10000 (the deposit back and nothing else)", got)
	}
	if got := env.allowance(); got != testStarterAmount-200_000 {
		t.Fatalf("allowance = %d, want %d", got, testStarterAmount-200_000)
	}
	if got := env.balanceOf(depositID) + env.balanceOf(spendID); got != 0 {
		t.Fatalf("escrows hold %d after the end, want 0", got)
	}
	if err := env.nrn.EndRental(depositID, spendID, time.Now()); err != nil {
		t.Fatalf("second end rental: %v", err)
	}
	if env.devBalance() != 10_000 || env.allowance() != testStarterAmount-200_000 {
		t.Fatal("a second end rental moved funds")
	}
}

// TestStarterRecorderFailureChangesNothing: a failed durable write leaves no
// grant, no hold and no moved funds, and a retry then succeeds.
func TestStarterRecorderFailureChangesNothing(t *testing.T) {
	env := newStarterEnv(t)
	good := func(kind string, payload any) error {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		env.recorded = append(env.recorded, ledger.Record{Seq: uint64(len(env.recorded) + 1), Kind: kind, Payload: raw})
		return nil
	}
	env.nrn.SetRecorder(func(string, any) error { return fmt.Errorf("simulated recorder failure") })
	if granted, err := env.nrn.GrantStarterAllowance(env.dev(), StarterTierDeveloper); err == nil || granted {
		t.Fatalf("grant with a failing recorder = (%v, %v), want an error", granted, err)
	}
	if env.nrn.StarterAllowanceGranted(env.dev()) || env.nrn.GetBalance(starterAllowanceAddress(env.dev())).Sign() != 0 {
		t.Fatal("a failed grant still seeded the developer")
	}
	if got := env.nrn.GetBalance(env.nrn.Owner()).Int64(); got != testOwnerSupply {
		t.Fatalf("owner balance = %d, want %d", got, testOwnerSupply)
	}
	env.nrn.SetRecorder(good)
	env.seedDeveloper(t)

	id := spendHoldID("conn-f")
	hold, signed := env.signBondHold(t, id, 1_000_000, time.Now().Add(time.Hour))
	env.setFailingBatchRecorder()
	if err := env.nrn.SpendHoldFromStarterAllowance("conn-f", id, hold, signed, time.Now()); err == nil {
		t.Fatal("hold with a failing batch recorder succeeded")
	}
	if got := env.allowance(); got != testStarterAmount {
		t.Fatalf("allowance = %d, want %d", got, testStarterAmount)
	}
	if got := env.balanceOf(id); got != 0 {
		t.Fatalf("escrow = %d, want 0", got)
	}
	if _, err := env.nrn.GetSpendHold(id); !errors.Is(err, ErrSpendHoldUnknown) {
		t.Fatalf("failed hold left a spend hold: %v", err)
	}
	if _, err := env.nrn.GetHold(id); err == nil {
		t.Fatal("failed hold left a bond escrow entry")
	}
	env.nrn.SetRecorderBatch(nil)
	env.nrn.SetRecorder(good)
	if err := env.nrn.SpendHoldFromStarterAllowance("conn-f", id, hold, signed, time.Now()); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got := env.allowance(); got != testStarterAmount-1_000_000 {
		t.Fatalf("allowance after retry = %d, want %d", got, testStarterAmount-1_000_000)
	}
}

// TestStarterReplayAndRestart: the ledger replays to the same allowance state, and
// a token hydrated from it neither seeds the developer again nor sends a
// starter-funded remainder to the developer.
func TestStarterReplayAndRestart(t *testing.T) {
	env := newStarterEnv(t)
	env.seedDeveloper(t)
	holdID := env.openStarterHold(t, "conn-replay", 3_000_000, time.Now().Add(time.Hour))
	if err := env.nrn.Capture(holdID, "call-1", big.NewInt(1_000_000), time.Now()); err != nil {
		t.Fatalf("capture: %v", err)
	}
	allowanceAddr := starterAllowanceAddress(env.dev())

	// Prepend the owner's initial supply so the replay can fund the grant.
	ownerMint, _ := json.Marshal(ledger.TokenMint{To: env.nrn.Owner().String(), Amount: fmt.Sprint(testOwnerSupply)})
	mint := ledger.Record{Seq: 0, Kind: ledger.KindTokenMint, Payload: ownerMint}
	state, err := ledger.Replay(append([]ledger.Record{mint}, env.recorded...))
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	st, ok := state.Starters[env.dev().String()]
	if !ok {
		t.Fatal("replayed state does not mark the developer as seeded")
	}
	if st.Amount != fmt.Sprint(testStarterAmount) || st.AllowanceAddr != allowanceAddr.String() || st.Funder != env.nrn.Owner().String() {
		t.Fatalf("replayed starter state = %+v", st)
	}
	if got := state.Balances[allowanceAddr.String()]; got != "2000000" {
		t.Fatalf("replayed allowance balance = %q, want 2000000", got)
	}
	if got := state.SpendHolds[holdID].RefundAddr; got != allowanceAddr.String() {
		t.Fatalf("replayed refund address = %q, want the allowance account", got)
	}
	if got := state.SpendHolds[holdID].Spent; got != "1000000" {
		t.Fatalf("replayed spent = %q, want 1000000", got)
	}

	ownerHex := hex.EncodeToString(ethcrypto.FromECDSA(env.ownerKP.PrivateKey))
	restarted, err := NewNRN("NRN", "NRN", big.NewInt(testOwnerSupply), big.NewInt(2*testOwnerSupply), ownerHex)
	if err != nil {
		t.Fatal(err)
	}
	restarted.SetRootRegistryID(env.rootRegistryID)
	if err := restarted.SetStarterAllowance(big.NewInt(testStarterAmount)); err != nil {
		t.Fatal(err)
	}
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
	if err := restarted.HydrateStarterAllowances(state.Starters); err != nil {
		t.Fatalf("hydrate starter allowances: %v", err)
	}

	if got := restarted.StarterAllowanceBalance(env.dev()).Int64(); got != 2_000_000 {
		t.Fatalf("restarted allowance = %d, want 2000000", got)
	}
	ownerBefore := restarted.GetBalance(restarted.Owner()).Int64()
	granted, err := restarted.GrantStarterAllowance(env.dev(), StarterTierDeveloper)
	if err != nil || granted {
		t.Fatalf("grant after restart = (%v, %v), want (false, nil)", granted, err)
	}
	if got := restarted.GetBalance(restarted.Owner()).Int64(); got != ownerBefore {
		t.Fatalf("owner balance moved by a second grant after restart: %d -> %d", ownerBefore, got)
	}
	if err := restarted.CloseSpendHold(holdID, time.Now()); err != nil {
		t.Fatalf("close after restart: %v", err)
	}
	if got := restarted.StarterAllowanceBalance(env.dev()).Int64(); got != 4_000_000 {
		t.Fatalf("allowance after restart close = %d, want 4000000", got)
	}
	if got := restarted.GetBalance(env.dev()).Int64(); got != 0 {
		t.Fatalf("developer transferable balance after restart close = %d, want 0", got)
	}
}
