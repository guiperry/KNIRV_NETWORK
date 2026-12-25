package token

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"sync"

	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// NRN represents the KNIRV Network Token
type NRN struct {
	name        string
	symbol      string
	decimals    uint8
	totalSupply *big.Int
	maxSupply   *big.Int
	balances    map[types.Address]*big.Int
	nonces      map[types.Address]uint64
	registered  map[types.Address]bool
	owner       types.Address
	ownerKey    *crypto.KeyPair
	chainID     string
	// rootRegistryID is the trusted root tx-chain registry id that bond holds
	// must be bound to. It comes from configuration, never from a request.
	rootRegistryID string
	// bondHolds tracks in-memory bond escrow state; it is reconstructed from the
	// ledger on replay, so a restart sees the same holds as the live process.
	bondHolds map[string]*bondHold
	mu        sync.RWMutex

	// spendHolds tracks per-Connection NRN spend holds (M4). Like bondHolds it is
	// the in-memory read model reconstructed from the ledger on replay.
	spendHolds map[string]*spendHold
	// spendDisputeWindows switches spend captures to the two-phase path (T-235
	// K2) when it is non-empty: a capture then reserves and pays nothing until it
	// matures. The window is per hold class (routing = connection, skills and
	// rentals = stem_rental; SUP 09:00). It is set only by SetDisputeWindow and
	// SetDisputeWindowForClass, which refuse 0, so a token that was never
	// configured keeps the one-phase capture. A class with no window refuses the
	// capture (fail closed); there is no default.
	spendDisputeWindows map[string]uint64
	// spendSettleSkipped counts the holds a batch settle skipped because their
	// escrow did not cover their matured reservations (T-235 K3, an invariant
	// alarm; SpendSettleSkippedTotal).
	spendSettleSkipped uint64

	// spendTickets is the issued spend-ticket index (T-235 K1a), keyed by ticket
	// id and rebuilt from the ledger on replay (HydrateSpendTickets). See
	// spend_ticket_index.go.
	spendTickets map[string]*spendTicket

	// resourceSeqs is the highest directory record seq accepted per resource
	// (T-235 K1 anti-rollback), rebuilt from the ledger (HydrateResourceSeqs).
	// receiptPolicy is the signed-receipt policy (SetSpendReceiptPolicy). See
	// spendreceipt_signed.go.
	resourceSeqs  map[string]resourceSeq
	receiptPolicy receiptPolicy

	// starterAmount is the developer starter allowance (P-14) in base units. It
	// comes from configuration (SetStarterAllowance); while it is nil no grant is
	// made. starterGrants marks each developer already seeded and the amount it
	// was seeded with; like spendHolds it is rebuilt from the ledger on replay
	// (HydrateStarterAllowances). See allowance.go.
	starterAmount *big.Int
	starterGrants map[types.Address]*big.Int

	// attesters are the root-approved boot nodes that may attest relay-ticket
	// requests (T-232 I1a, OQ-47 B), keyed by address; signedNonces maps each
	// consumed signed-request nonce key to the unix time its window closes.
	// Both are rebuilt from the ledger on replay. See attester.go.
	attesters    map[string]ledger.BootnodeAttester
	signedNonces map[string]uint64
	// revokedAttesters are the boot nodes the root revoked (T-354), keyed by
	// address. Rebuilt from the ledger (HydrateRevokedAttesters).
	revokedAttesters map[string]ledger.BootnodeRevocation

	// recorder, when set, is called with one semantic event per mutation
	// before the in-memory state changes. The Oracle wires it to the durable
	// ledger; a token used without a ledger (tests, tools) leaves it nil.
	recorder func(kind string, payload any) error
	// recorderBatch, when set, commits several durable records as one validated
	// ledger batch (append + fsync together) so a crash or recorder failure
	// between the records cannot leave a half-applied escrow. The Oracle wires it
	// to its batch ledger append; when nil, recordBatch falls back to the single
	// record path.
	recorderBatch func(entries []ledger.BatchEntry) error
}

// SetRecorder installs the durable-ledger hook. It must be called before the
// token serves requests.
func (n *NRN) SetRecorder(recorder func(kind string, payload any) error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.recorder = recorder
}

// SetRootRegistryID configures the trusted root registry id bond holds must bind
// to. It MUST come from configuration, never from a request.
func (n *NRN) SetRootRegistryID(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.rootRegistryID = id
}

// RootRegistryID returns the trusted root registry id bond holds bind to. It is
// set from configuration at init and never changes for the life of the token.
func (n *NRN) RootRegistryID() string {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.rootRegistryID
}

func (n *NRN) record(kind string, payload any) error {
	if n.recorder == nil {
		return nil
	}
	return n.recorder(kind, payload)
}

// SetRecorderBatch installs the durable-ledger batch hook. It must be called
// before the token serves requests.
func (n *NRN) SetRecorderBatch(recorder func(entries []ledger.BatchEntry) error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.recorderBatch = recorder
}

// recordBatch commits several durable records as one validated batch. The Oracle
// appends and fsyncs them together, so the in-memory cache is only mutated after
// the whole batch is durable. When no batch recorder is wired (tests, tools) it
// falls back to committing each record through the single-record path.
func (n *NRN) recordBatch(entries []ledger.BatchEntry) error {
	if n.recorderBatch != nil {
		return n.recorderBatch(entries)
	}
	for _, e := range entries {
		if err := n.record(e.Kind, e.Payload); err != nil {
			return err
		}
	}
	return nil
}

// OwnerPublicKeyBytes returns the owner's compressed secp256k1 public key. It is
// used to derive the immutable root tx-chain registry id the bond holds bind to.
func (n *NRN) OwnerPublicKeyBytes() []byte {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if n.ownerKey == nil {
		return nil
	}
	return ethcrypto.CompressPubkey(n.ownerKey.PublicKey)
}

// DeriveRootRegistryID returns the immutable root tx-chain registry id derived
// from the root owner's compressed public key: "knirvroot1" +
// hex(sha256(pub)[:8]). It is identical to the launcher's derivation so a hold's
// RootRegistryID matches on both sides.
func DeriveRootRegistryID(ownerPubKey []byte) string {
	sum := sha256.Sum256(ownerPubKey)
	return "knirvroot1" + hex.EncodeToString(sum[:8])
}

// Hydrate replaces the in-memory read model with state replayed from the
// ledger. The owner key pair stays as constructed: it is configuration, not
// ledger state.
func (n *NRN) Hydrate(chainID, owner string, totalSupply *big.Int, balances map[string]*big.Int, nonces map[string]uint64, registered map[string]bool, bonds map[string]ledger.BondState) error {
	ownerAddr, err := types.AddressFromString(owner)
	if err != nil {
		return fmt.Errorf("hydrate owner %q: %w", owner, err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.chainID = chainID
	n.owner = ownerAddr
	n.totalSupply = new(big.Int).Set(totalSupply)
	n.balances = map[types.Address]*big.Int{}
	for raw, amount := range balances {
		addr, err := types.AddressFromString(raw)
		if err != nil {
			return fmt.Errorf("hydrate balance %q: %w", raw, err)
		}
		n.balances[addr] = new(big.Int).Set(amount)
	}
	n.nonces = map[types.Address]uint64{}
	for raw, nonce := range nonces {
		addr, err := types.AddressFromString(raw)
		if err != nil {
			return fmt.Errorf("hydrate nonce %q: %w", raw, err)
		}
		n.nonces[addr] = nonce
	}
	n.registered = map[types.Address]bool{}
	for raw, ok := range registered {
		if !ok {
			continue
		}
		addr, err := types.AddressFromString(raw)
		if err != nil {
			return fmt.Errorf("hydrate registration %q: %w", raw, err)
		}
		n.registered[addr] = true
	}
	n.bondHolds = map[string]*bondHold{}
	n.spendHolds = map[string]*spendHold{}
	for holdID, bs := range bonds {
		operator, err := types.AddressFromString(bs.Operator)
		if err != nil {
			return fmt.Errorf("hydrate bond %q operator: %w", holdID, err)
		}
		escrow, err := types.AddressFromString(bs.EscrowAddr)
		if err != nil {
			return fmt.Errorf("hydrate bond %q escrow: %w", holdID, err)
		}
		amount, ok := new(big.Int).SetString(bs.Amount, 10)
		if !ok {
			return fmt.Errorf("hydrate bond %q amount: not a decimal integer", holdID)
		}
		var bootNode types.Address
		if bs.BootNodeAddress != "" {
			bootNode, err = types.AddressFromString(bs.BootNodeAddress)
			if err != nil {
				return fmt.Errorf("hydrate bond %q boot node: %w", holdID, err)
			}
		}
		n.bondHolds[holdID] = &bondHold{
			HoldID: holdID, Operator: operator, Amount: amount,
			RootRegistryID: bs.RootRegistryID, ExpiresAtUnix: bs.ExpiresAtUnix,
			EscrowAddr: escrow, Status: bs.Status,
			BootNodeChainID: bs.BootNodeChainID, BootNodeAddress: bootNode,
			ConsumedChainID: bs.ConsumedChainID,
		}
	}
	return nil
}

// TokenInfo contains basic token information
type TokenInfo struct {
	Name        string `json:"name"`
	Symbol      string `json:"symbol"`
	Decimals    uint8  `json:"decimals"`
	TotalSupply string `json:"total_supply"`
	MaxSupply   string `json:"max_supply"`
	Owner       string `json:"owner"`
}

// NewNRN creates a new NRN token instance
func NewNRN(name, symbol string, initialSupply, maxSupply *big.Int, ownerPrivateKey string) (*NRN, error) {
	// Validate parameters
	if initialSupply.Cmp(maxSupply) > 0 {
		return nil, fmt.Errorf("initial supply cannot exceed max supply")
	}

	if initialSupply.Sign() < 0 || maxSupply.Sign() < 0 {
		return nil, fmt.Errorf("supply values must be non-negative")
	}

	// Load owner key pair
	keyPair, err := crypto.PrivateKeyFromHex(ownerPrivateKey)
	if err != nil {
		return nil, fmt.Errorf("failed to load owner key: %w", err)
	}

	// Initialize NRN token
	nrn := &NRN{
		name:        name,
		symbol:      symbol,
		decimals:    18, // Standard ERC20 decimals
		totalSupply: new(big.Int).Set(initialSupply),
		maxSupply:   new(big.Int).Set(maxSupply),
		balances:    make(map[types.Address]*big.Int),
		nonces:      make(map[types.Address]uint64),
		registered:  make(map[types.Address]bool),
		bondHolds:   make(map[string]*bondHold),
		spendHolds:  make(map[string]*spendHold),
		owner:       keyPair.Address,
		ownerKey:    keyPair,
		chainID:     "knirvoracle-1",
	}

	// Mint initial supply to owner
	nrn.balances[keyPair.Address] = new(big.Int).Set(initialSupply)

	return nrn, nil
}

func (n *NRN) SetChainID(chainID string) error {
	if chainID == "" {
		return fmt.Errorf("chain ID is required")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.chainID = chainID
	return nil
}

func (n *NRN) ChainID() string { n.mu.RLock(); defer n.mu.RUnlock(); return n.chainID }

// Info returns basic token information
func (n *NRN) Info() TokenInfo {
	n.mu.RLock()
	defer n.mu.RUnlock()

	return TokenInfo{
		Name:        n.name,
		Symbol:      n.symbol,
		Decimals:    n.decimals,
		TotalSupply: n.totalSupply.String(),
		MaxSupply:   n.maxSupply.String(),
		Owner:       n.owner.String(),
	}
}

// Name returns the token name
func (n *NRN) Name() string {
	return n.name
}

// Symbol returns the token symbol
func (n *NRN) Symbol() string {
	return n.symbol
}

// Decimals returns the number of decimals
func (n *NRN) Decimals() uint8 {
	return n.decimals
}

// TotalSupply returns the current total supply
func (n *NRN) TotalSupply() *big.Int {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return new(big.Int).Set(n.totalSupply)
}

// MaxSupply returns the maximum supply
func (n *NRN) MaxSupply() *big.Int {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return new(big.Int).Set(n.maxSupply)
}

// Owner returns the owner address
func (n *NRN) Owner() types.Address {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.owner
}

// GetBalance returns the balance of an address
func (n *NRN) GetBalance(addr types.Address) *big.Int {
	n.mu.RLock()
	defer n.mu.RUnlock()

	balance, exists := n.balances[addr]
	if !exists {
		return big.NewInt(0)
	}
	return new(big.Int).Set(balance)
}

// GetBalanceString returns the balance as a string
func (n *NRN) GetBalanceString(addr types.Address) string {
	return n.GetBalance(addr).String()
}

// GetNonce returns the next nonce expected for a signed request from an address.
func (n *NRN) GetNonce(addr types.Address) uint64 {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.nonces[addr]
}

// RegisterAddress marks an address as registered and returns true only the first time.
func (n *NRN) RegisterAddress(addr types.Address) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.registered[addr] {
		return false
	}
	if err := n.record(ledger.KindWalletRegister, ledger.WalletRegister{Address: addr.String()}); err != nil {
		return false
	}
	n.registered[addr] = true
	return true
}

// CollectFee atomically debits a fee, burns the burn portion, and moves the
// remainder into the on-ledger reward-pool account.
func (n *NRN) CollectFee(from, rewardPool types.Address, burnAmount, rewardAmount *big.Int) error {
	if from.IsZero() || rewardPool.IsZero() || from == rewardPool {
		return fmt.Errorf("invalid fee collection account")
	}
	if burnAmount == nil || rewardAmount == nil || burnAmount.Sign() < 0 || rewardAmount.Sign() < 0 {
		return fmt.Errorf("fee portions must be non-negative")
	}
	total := new(big.Int).Add(burnAmount, rewardAmount)
	if total.Sign() <= 0 {
		return fmt.Errorf("fee amount must be positive")
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	balance := n.balances[from]
	if balance == nil || balance.Cmp(total) < 0 {
		return fmt.Errorf("%w: have %s, need %s", types.ErrInsufficientBalance, valueOrZero(balance), total)
	}

	// One record for the pair so a crash cannot burn without paying the pool.
	if err := n.record(ledger.KindTokenFee, ledger.TokenFee{
		From: from.String(), RewardPool: rewardPool.String(),
		Burn: dec(burnAmount), Reward: dec(rewardAmount),
	}); err != nil {
		return fmt.Errorf("record fee: %w", err)
	}

	n.setBalance(from, new(big.Int).Sub(balance, total))
	if rewardAmount.Sign() > 0 {
		poolBalance := n.balances[rewardPool]
		if poolBalance == nil {
			poolBalance = big.NewInt(0)
		}
		n.setBalance(rewardPool, new(big.Int).Add(poolBalance, rewardAmount))
	}
	if burnAmount.Sign() > 0 {
		n.totalSupply.Sub(n.totalSupply, burnAmount)
	}
	return nil
}

func valueOrZero(value *big.Int) *big.Int {
	if value == nil {
		return big.NewInt(0)
	}
	return value
}

// dec renders an amount for a ledger payload (decimal string, never nil).
func dec(value *big.Int) string { return valueOrZero(value).String() }

// setBalance sets the balance for an address (internal use only, must hold lock)
func (n *NRN) setBalance(addr types.Address, amount *big.Int) {
	if amount.Sign() == 0 {
		delete(n.balances, addr)
	} else {
		n.balances[addr] = new(big.Int).Set(amount)
	}
}

// validateAmount checks if an amount is valid
func validateAmount(amount *big.Int) error {
	if amount == nil {
		return types.ErrInvalidAmount
	}
	if amount.Sign() < 0 {
		return fmt.Errorf("%w: negative amount", types.ErrInvalidAmount)
	}
	if amount.Sign() == 0 {
		return fmt.Errorf("%w: zero amount", types.ErrInvalidAmount)
	}
	return nil
}
