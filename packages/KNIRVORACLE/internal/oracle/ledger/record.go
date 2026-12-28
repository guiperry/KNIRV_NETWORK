// Package ledger makes the Oracle's token, wallet, governance and validator
// state durable.
//
// Every mutation is appended to an fsync'd event log before the caller returns,
// and the same record set replays deterministically into the in-memory state a
// fresh process starts from. The log is the source of truth; the NRN token and
// the governance system are read models hydrated from it.
//
// Records are also committed to the Oracle's audit MMR (see Oracle.recordLocked),
// so checkpoints and blocks commit to the state that produced them.
package ledger

// Record kinds. A kind is part of the on-disk format: renaming one breaks
// replay of existing logs, so add a new kind instead.
const (
	KindGenesis         = "genesis"
	KindTokenMint       = "token_mint"
	KindTokenBurn       = "token_burn"
	KindTokenTransfer   = "token_transfer"
	KindTokenFee        = "token_fee"
	KindWalletRegister  = "wallet_register"
	KindValidatorUpsert = "validator_upsert"
	KindValidatorRemove = "validator_remove"
	KindProposalUpsert  = "proposal_upsert"
	KindVoteCast        = "vote_cast"
	KindParamsSet       = "params_set"
	KindGovernanceState = "governance_state"
	KindBondHold        = "bond_hold"
	KindBondRelease     = "bond_release"

	// Per-Connection NRN spend-hold records (M4 / pivot §7 + §11). These ride the
	// same replicated ledger as the bond escrow so a promoted root reconstructs
	// every reservation and partial capture (failover, pivot §8).
	KindSpendHold    = "spend_hold"
	KindSpendCapture = "spend_capture"
	KindSpendSettle  = "spend_settle"
	// Two-phase capture (T-235 K2). spend_reserve records a receipt-backed capture
	// that stays in the hold's escrow until it matures; spend_dispute releases
	// one reservation inside its dispute window. Neither moves money by itself.
	KindSpendReserve = "spend_reserve"
	KindSpendDispute = "spend_dispute"
	// KindSpendSettleCapture pays out one matured, undisputed reservation
	// (T-235 K3). The batch settle writes one per reservation inside a single
	// ledger batch; each carries its split so a replay applies the same moves.
	KindSpendSettleCapture = "spend_settle_capture"

	// Issued spend-ticket index (T-235 K1a). The root writes the index row before
	// it signs a spend ticket and the signed mark after, so a replayed or promoted
	// root knows every ticket id it issued, what it was bound to, and whether the
	// signature ever completed. A ticket id is indexed at most once.
	KindSpendTicketIndex  = "spend_ticket_index"
	KindSpendTicketSigned = "spend_ticket_signed"

	// KindStarterAllowance seeds a developer's one-time starter allowance (pivot
	// §7, P-14). One record moves the amount and marks the developer as seeded.
	KindStarterAllowance = "starter_allowance"

	// T-232 I1a (OQ-47 B): KindBootnodeAttester records a boot node whose
	// enrollment the root approved, so its node key may attest relay-ticket
	// requests. KindSignedNonce consumes the nonces of a doubly signed request
	// durably, so a restarted or promoted Oracle refuses a replay.
	KindBootnodeAttester = "bootnode_attester"
	KindSignedNonce      = "signed_nonce"

	// T-354 (T-232 I1a H3): KindBootnodeRevoke removes an enrolled boot node from
	// the attesters for good. The root key signs the revocation; the address
	// stays revoked, so no enrollment (old or new) of that key enrolls again.
	KindBootnodeRevoke = "bootnode_attester_revoke"
)

// Genesis is written once, when the log is empty.
type Genesis struct {
	ChainID       string `json:"chain_id"`
	Name          string `json:"name"`
	Symbol        string `json:"symbol"`
	Owner         string `json:"owner"`
	InitialSupply string `json:"initial_supply"`
	MaxSupply     string `json:"max_supply"`
}

// TokenMint credits an address and grows the supply.
type TokenMint struct {
	To     string `json:"to"`
	Amount string `json:"amount"`
}

// TokenBurn debits an address and shrinks the supply.
type TokenBurn struct {
	From   string `json:"from"`
	Amount string `json:"amount"`
	Reason string `json:"reason,omitempty"`
}

// TokenTransfer moves value between two addresses and advances the nonce.
type TokenTransfer struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Amount string `json:"amount"`
	Nonce  uint64 `json:"nonce"`
	// SetNonce is true for signature-authorized transfers (which advance the
	// replay nonce) and false for internal moves such as an escrow deposit.
	SetNonce bool `json:"set_nonce"`
}

// TokenFee is a fee collection: burn part of it and credit the rest to the
// reward pool. It is one record so a crash cannot split the pair.
type TokenFee struct {
	From       string `json:"from"`
	RewardPool string `json:"reward_pool"`
	Burn       string `json:"burn"`
	Reward     string `json:"reward"`
}

// WalletRegister marks an address as a registered wallet.
type WalletRegister struct {
	Address string `json:"address"`
}

// ValidatorUpsert stores the complete validator record; replay overwrites.
type ValidatorUpsert struct {
	Address  string `json:"address"`
	Stake    string `json:"stake"`
	Active   bool   `json:"active"`
	Jailed   bool   `json:"jailed"`
	Reason   string `json:"reason,omitempty"`
	Metadata any    `json:"metadata,omitempty"`
}

// ValidatorRemove drops a validator from the set.
type ValidatorRemove struct {
	Address string `json:"address"`
}

// ProposalUpsert stores the complete proposal record.
type ProposalUpsert struct {
	ID       string `json:"id"`
	Proposal any    `json:"proposal"`
}

// VoteCast stores one vote; replay overwrites a voter's previous vote.
type VoteCast struct {
	ProposalID string `json:"proposal_id"`
	Voter      string `json:"voter"`
	Vote       any    `json:"vote"`
}

// ParamsSet replaces the network parameters.
type ParamsSet struct {
	Params any `json:"params"`
}

// GovernanceState is a full governance snapshot. Governance mutates several
// maps together (proposal tally, validator flags, parameters), so one record
// per successful mutation is both smaller than a per-entity protocol and
// impossible to replay partially.
type GovernanceState struct {
	Proposals  any `json:"proposals"`
	Votes      any `json:"votes"`
	Validators any `json:"validators"`
	Params     any `json:"params"`
}

// Bond statuses for the on-disk record.
const (
	BondStatusPending  = "pending"
	BondStatusConsumed = "consumed"
	BondStatusReleased = "released"
	BondStatusRefunded = "refunded"
)

// BondHold records a bond escrow hold: operator funds locked in a deterministic
// escrow address until a root-owner release or expiry refund. Field order and
// JSON keys are part of the on-disk format; add new fields rather than rename.
type BondHold struct {
	HoldID         string `json:"hold_id"`
	Operator       string `json:"operator"`
	Amount         string `json:"amount"`
	RootRegistryID string `json:"root_registry_id"`
	ExpiresAtUnix  uint64 `json:"expires_at_unix"`
	EscrowAddr     string `json:"escrow_addr"`
	Status         string `json:"status"`
}

// BondRelease records completion of a hold: released to the boot node address,
// or refunded to the operator after expiry. ConsumedChainID binds a release that
// was triggered by a chain registration to the exact chain id that claimed it, so
// a replay reproduces the binding and a second, different chain cannot re-spend
// the same escrow.
type BondRelease struct {
	HoldID          string `json:"hold_id"`
	BootNodeChainID string `json:"boot_node_chain_id,omitempty"`
	BootNodeAddress string `json:"boot_node_address,omitempty"`
	ConsumedChainID string `json:"consumed_chain_id,omitempty"`
	Status          string `json:"status"`
}

// Spend-hold statuses for the on-disk record.
const (
	SpendStatusPending         = "spend-pending"
	SpendStatusCapturedPartial = "spend-captured-partial"
	SpendStatusCapturedFull    = "spend-captured-full"
	SpendStatusSettled         = "spend-settled"
	// SpendStatusClosing is a closed hold that still has reservations inside
	// their dispute window (T-235 K2). It refuses captures, tickets and a second
	// close; only a dispute or the batch settle may touch it.
	SpendStatusClosing = "spend-closing"
)

// Spend-hold classes (T-235 v2.1-R6). The class is part of a hold's replay
// identity, so a hold opened for one purpose can never be re-opened as another.
const (
	SpendClassConnection = "connection"
	SpendClassDVERental  = "stem_rental"
	// SpendClassPaidSkill is the class for paid skill purchases (OQ-1223 A).
	SpendClassPaidSkill = "paid_skill"
)

// SpendHold opens a per-Connection NRN spend hold: the operator escrows the
// Connection's full allowance (cap) and the token tracks a running captured total.
// A call that fails never captures, so it costs nothing.
type SpendHold struct {
	HoldID         string `json:"hold_id"`
	ConnectionID   string `json:"connection_id"`
	Operator       string `json:"operator"`
	Cap            string `json:"cap"`
	RootRegistryID string `json:"root_registry_id"`
	ExpiresAtUnix  uint64 `json:"expires_at_unix"`
	EscrowAddr     string `json:"escrow_addr"`
	Status         string `json:"status"`
	// RefundAddr is where the uncaptured remainder goes when the hold closes. It
	// is empty for an operator-funded hold (the remainder goes to Operator) and
	// names the starter-allowance account for a hold funded from one (P-14).
	RefundAddr string `json:"refund_addr,omitempty"`
	// Class is the hold's purpose (SpendClassConnection or SpendClassDVERental).
	// It is empty in records written before T-235 K2; those hydrate as
	// SpendClassConnection.
	Class string `json:"class,omitempty"`
}

// SpendCapture records a partial capture of `Cost` from a spend hold after a
// successful call. The captured amount is split per pivot §7 (50/25/15/10) and
// moved from the escrow to the four destinations in one batch; the replay applies
// the same moves so a promoted root sees identical captured totals.
type SpendCapture struct {
	HoldID string `json:"hold_id"`
	CallID string `json:"call_id"`
	Cost   string `json:"cost"`
	// ReceiptID is the delivery receipt id the capture was accepted against. It is
	// empty for a capture recorded before receipt gating. A replay binds it to CallID.
	ReceiptID string `json:"receipt_id,omitempty"`
	// TicketID, ResourceID, ResourceSeq and RecordSHA256 are set only for a
	// capture accepted against a signed delivery receipt (T-235 K1): the issued
	// ticket the receipt delivered against, and the resource directory record
	// that named the provider's listener key. Replay raises the ticket's captured
	// total and the resource's highest seen record seq from them.
	TicketID          string `json:"ticket_id,omitempty"`
	ResourceID        string `json:"resource_id,omitempty"`
	ResourceSeq       uint64 `json:"resource_seq,omitempty"`
	RecordSHA256      string `json:"record_sha256,omitempty"`
	EscrowAddr        string `json:"escrow_addr"`
	Burn              string `json:"burn"`
	Publisher         string `json:"publisher"`
	Host              string `json:"host"`
	ExpertAdvisor     string `json:"proctor"`
	BurnAddr          string `json:"burn_addr"`
	PubAddr           string `json:"pub_addr"`
	HostAddr          string `json:"host_addr"`
	ExpertAdvisorAddr string `json:"proc_addr"`
}

// Issued spend-ticket states (T-235 K1a). A row is "issuing" from the index record
// until the signed record marks it "issued". Only an issued row can back a capture;
// a row left issuing (signer failure, crash between the two records) never can.
const (
	SpendTicketStateIssuing = "issuing"
	SpendTicketStateIssued  = "issued"
)

// SpendTicketIndex records, before the root signs, the spend ticket it is about
// to sign: its id, the hold and Connection it is bound to, the resource and
// action, the max spend in base units (decimal string) and the ticket expiry.
type SpendTicketIndex struct {
	TicketID          string `json:"ticket_id"`
	HoldID            string `json:"hold_id"`
	ConnectionID      string `json:"connection_id"`
	Resource          string `json:"resource"`
	Action            string `json:"action"`
	MaxSpendBaseUnits string `json:"max_spend_base_units"`
	ExpiresAtUnix     uint64 `json:"expires_at_unix"`
}

// SpendTicketSigned marks an indexed ticket as signed. SignatureSHA256 is the
// hex sha256 of the root signature bytes, so the log never stores the signature.
type SpendTicketSigned struct {
	TicketID        string `json:"ticket_id"`
	SignatureSHA256 string `json:"signature_sha256"`
}

// SpendSettle closes a spend hold: it marks the hold settled after the uncaptured
// remainder has been refunded to the operator (recorded as a TokenTransfer).
type SpendSettle struct {
	HoldID    string `json:"hold_id"`
	Spent     string `json:"spent"`
	Remainder string `json:"remainder"`
	Status    string `json:"status"`
}

// SpendReserve records a two-phase capture (T-235 K2): Cost is counted in the
// hold's Spent (so the no-overspend gate is unchanged) but stays in the escrow
// until MaturesAtUnix. Nothing moves and nothing is burned.
type SpendReserve struct {
	HoldID        string `json:"hold_id"`
	CallID        string `json:"call_id"`
	ReceiptID     string `json:"receipt_id"`
	Cost          string `json:"cost"`
	MaturesAtUnix uint64 `json:"matures_at_unix"`
}

// SpendDispute releases one reservation inside its dispute window (T-235 K2):
// the cost leaves Spent again. On an open hold it returns to the hold's free
// allowance; on a closing hold the same batch carries the TokenTransfer that
// refunds it. Kind is "payer" (signed by the hold's operator, verified by the
// Oracle) or "reconciler" (the Expert Advisor's internal-token finding).
type SpendDispute struct {
	HoldID     string `json:"hold_id"`
	CallID     string `json:"call_id"`
	ReceiptID  string `json:"receipt_id"`
	ReasonCode string `json:"reason_code"`
	Kind       string `json:"kind"`
}

// SpendSettleCapture pays out one matured two-phase reservation (T-235 K3). It
// carries the split parts and destinations exactly like SpendCapture, so the
// replay moves the same amounts out of the escrow and burns the same amount.
// Cost is already counted in the hold's Spent (by spend_reserve); it is not
// added again. A reservation is paid at most once and never after a dispute.
type SpendSettleCapture struct {
	HoldID            string `json:"hold_id"`
	CallID            string `json:"call_id"`
	ReceiptID         string `json:"receipt_id"`
	Cost              string `json:"cost"`
	EscrowAddr        string `json:"escrow_addr"`
	Burn              string `json:"burn"`
	Publisher         string `json:"publisher"`
	Host              string `json:"host"`
	ExpertAdvisor     string `json:"proctor"`
	BurnAddr          string `json:"burn_addr"`
	PubAddr           string `json:"pub_addr"`
	HostAddr          string `json:"host_addr"`
	ExpertAdvisorAddr string `json:"proc_addr"`
}

// StarterAllowance seeds a developer's starter allowance (pivot §7, P-14): Amount
// moves from Funder to AllowanceAddr, an account derived from the developer's
// address that no key controls, and Developer is marked as seeded. It is one
// record so a crash cannot move the funds without the mark, or mark without the
// funds. A developer is seeded at most once.
type StarterAllowance struct {
	Developer     string `json:"developer"`
	Funder        string `json:"funder"`
	AllowanceAddr string `json:"allowance_addr"`
	Amount        string `json:"amount"`
}

// BootnodeAttester records one root-approved boot node (T-232 I1a, OQ-47 B).
// The Oracle writes it only after it verified the node's BootnodeEnrollment
// (challenge signed by the node key, approval countersigned by the root key).
// Address is the node key's knirv address; PublicKey is the compressed key in
// lower-case hex. EnrollNonce is the enrollment's nonce, consumed once.
type BootnodeAttester struct {
	Address        string `json:"address"`
	PublicKey      string `json:"public_key"`
	Operator       string `json:"operator"`
	RegistrationID string `json:"registration_id,omitempty"`
	EnrollNonce    string `json:"enroll_nonce"`
	EnrolledAtUnix uint64 `json:"enrolled_at_unix"`
}

// BootnodeRevocation records a root-signed revocation of a boot-node attester
// (T-354). Address is the revoked node key's knirv address; RevokeNonce is the
// root-signed message's nonce; Reason is the root's free text (may be empty).
type BootnodeRevocation struct {
	Address       string `json:"address"`
	RevokeNonce   string `json:"revoke_nonce"`
	Reason        string `json:"reason,omitempty"`
	RevokedAtUnix uint64 `json:"revoked_at_unix"`
}

// SignedNonce consumes the nonces of one doubly signed request (T-232 I1a E3).
// Each key is "<purpose>|<signer address>|<nonce>" and is kept until its
// message window closes. NowUnix is the write time: applying the record also
// drops every stored nonce whose window closed before it, so the set stays
// bounded and replay stays deterministic.
type SignedNonce struct {
	Keys          []string `json:"keys"`
	ExpiresAtUnix uint64   `json:"expires_at_unix"`
	NowUnix       uint64   `json:"now_unix"`
}
