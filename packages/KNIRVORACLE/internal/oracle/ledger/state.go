package ledger

import "encoding/json"

// ValidatorState is the durable part of a governance validator record.
type ValidatorState struct {
	Stake    string          `json:"stake"`
	Active   bool            `json:"active"`
	Jailed   bool            `json:"jailed"`
	Reason   string          `json:"reason,omitempty"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

// BondState is the durable part of a bond escrow hold.
type BondState struct {
	HoldID          string `json:"hold_id"`
	Operator        string `json:"operator"`
	Amount          string `json:"amount"`
	RootRegistryID  string `json:"root_registry_id"`
	ExpiresAtUnix   uint64 `json:"expires_at_unix"`
	EscrowAddr      string `json:"escrow_addr"`
	Status          string `json:"status"`
	BootNodeChainID string `json:"boot_node_chain_id,omitempty"`
	BootNodeAddress string `json:"boot_node_address,omitempty"`
	ConsumedChainID string `json:"consumed_chain_id,omitempty"`
}

// State is the deterministic result of replaying the log. Every value is a
// canonical JSON scalar or a map keyed by a canonical string, so the state root
// is stable across processes and map iteration orders.
type State struct {
	ChainID       string                                `json:"chain_id"`
	Name          string                                `json:"name"`
	Symbol        string                                `json:"symbol"`
	Owner         string                                `json:"owner"`
	InitialSupply string                                `json:"initial_supply"`
	MaxSupply     string                                `json:"max_supply"`
	TotalSupply   string                                `json:"total_supply"`
	Balances      map[string]string                     `json:"balances"`
	Nonces        map[string]uint64                     `json:"nonces"`
	Registered    map[string]bool                       `json:"registered"`
	Validators    map[string]ValidatorState             `json:"validators"`
	Proposals     map[string]json.RawMessage            `json:"proposals"`
	Votes         map[string]map[string]json.RawMessage `json:"votes"`
	Params        json.RawMessage                       `json:"params,omitempty"`
	Governance    json.RawMessage                       `json:"governance,omitempty"`
	Bonds         map[string]BondState                  `json:"bonds,omitempty"`
	SpendHolds    map[string]SpendState                 `json:"spend_holds,omitempty"`
	Starters      map[string]StarterState               `json:"starter_allowances,omitempty"`
	// Attesters are the root-approved boot nodes, keyed by address (T-232 I1a).
	Attesters map[string]BootnodeAttester `json:"bootnode_attesters,omitempty"`
	// SignedNonces maps a consumed signed-request nonce key to the unix time its
	// message window closes (T-232 I1a E3).
	SignedNonces map[string]uint64 `json:"signed_nonces,omitempty"`
	// RevokedAttesters are boot nodes the root revoked, keyed by address (T-354).
	// A revoked address is never an attester again.
	RevokedAttesters map[string]BootnodeRevocation `json:"revoked_bootnode_attesters,omitempty"`
	// SpendTickets is the issued spend-ticket index (T-235 K1a), keyed by ticket id.
	SpendTickets map[string]SpendTicketState `json:"spend_tickets,omitempty"`
	// ResourceSeqs is the directory record anti-rollback store (T-235 K1), keyed
	// by resource id. Omitempty, so the state root is unchanged while empty.
	ResourceSeqs map[string]ResourceSeqState `json:"resource_seqs,omitempty"`
}

// SpendTicketState is the durable index row of one spend ticket the root issued
// (T-235 K1a). State is SpendTicketStateIssuing until the signed record arrives.
type SpendTicketState struct {
	TicketID          string `json:"ticket_id"`
	HoldID            string `json:"hold_id"`
	ConnectionID      string `json:"connection_id"`
	Resource          string `json:"resource"`
	Action            string `json:"action"`
	MaxSpendBaseUnits string `json:"max_spend_base_units"`
	ExpiresAtUnix     uint64 `json:"expires_at_unix"`
	State             string `json:"state"`
	SignatureSHA256   string `json:"signature_sha256,omitempty"`
	// CapturedBaseUnits is the total captured against this ticket by signed
	// delivery receipts (T-235 K1), a base-10 integer; empty means zero.
	CapturedBaseUnits string `json:"captured_base_units,omitempty"`
}

// ResourceSeqState is the highest directory record seq the Oracle has accepted
// for one resource (T-235 K1, design v2-R2 anti-rollback), with the digest of
// that record. A lower seq, or the same seq with another record, is refused.
type ResourceSeqState struct {
	Seq          uint64 `json:"seq"`
	RecordSHA256 string `json:"record_sha256"`
}

// StarterState is the durable mark that a developer was seeded with a starter
// allowance (P-14). The map key is the developer's address. The spendable amount
// is not stored here: it is the balance of AllowanceAddr.
type StarterState struct {
	AllowanceAddr string `json:"allowance_addr"`
	Funder        string `json:"funder"`
	Amount        string `json:"amount"`
}

// SpendState is the durable part of a per-Connection spend hold.
type SpendState struct {
	HoldID         string            `json:"hold_id"`
	ConnectionID   string            `json:"connection_id"`
	Operator       string            `json:"operator"`
	Cap            string            `json:"cap"`
	Spent          string            `json:"spent"`
	RootRegistryID string            `json:"root_registry_id"`
	ExpiresAtUnix  uint64            `json:"expires_at_unix"`
	EscrowAddr     string            `json:"escrow_addr"`
	Status         string            `json:"status"`
	Captures       map[string]string `json:"captures,omitempty"`
	// Receipts binds each accepted delivery receipt id to the one call id it
	// captured, so a replayed or promoted root refuses a reused receipt too.
	Receipts   map[string]string `json:"receipts,omitempty"`
	RefundAddr string            `json:"refund_addr,omitempty"`
	// Class is the hold's purpose (T-235 v2.1-R6); empty in pre-K2 state.
	Class string `json:"class,omitempty"`
	// Reserved holds the two-phase captures (T-235 K2), keyed by call id.
	Reserved map[string]ReservationState `json:"reserved,omitempty"`
}

// ReservationState is one two-phase capture inside a spend hold (T-235 K2).
type ReservationState struct {
	Cost          string `json:"cost"`
	ReceiptID     string `json:"receipt_id"`
	MaturesAtUnix uint64 `json:"matures_at_unix"`
	Disputed      bool   `json:"disputed,omitempty"`
	// Paid marks a reservation paid out by the batch settle (T-235 K3).
	Paid bool `json:"paid,omitempty"`
}

// NewState returns an empty state with every map allocated.
func NewState() *State {
	return &State{
		Balances:     map[string]string{},
		Nonces:       map[string]uint64{},
		Registered:   map[string]bool{},
		Validators:   map[string]ValidatorState{},
		Proposals:    map[string]json.RawMessage{},
		Votes:        map[string]map[string]json.RawMessage{},
		Bonds:        map[string]BondState{},
		SpendHolds:   map[string]SpendState{},
		Starters:     map[string]StarterState{},
		Attesters:    map[string]BootnodeAttester{},
		SignedNonces: map[string]uint64{},

		RevokedAttesters: map[string]BootnodeRevocation{},
		SpendTickets:     map[string]SpendTicketState{},
		ResourceSeqs:     map[string]ResourceSeqState{},
	}
}

// Clone deep-copies a state so a caller can compare without aliasing.
func (s *State) Clone() *State {
	out := NewState()
	*out = *s
	out.Balances = make(map[string]string, len(s.Balances))
	for k, v := range s.Balances {
		out.Balances[k] = v
	}
	out.Nonces = make(map[string]uint64, len(s.Nonces))
	for k, v := range s.Nonces {
		out.Nonces[k] = v
	}
	out.Registered = make(map[string]bool, len(s.Registered))
	for k, v := range s.Registered {
		out.Registered[k] = v
	}
	out.Validators = make(map[string]ValidatorState, len(s.Validators))
	for k, v := range s.Validators {
		out.Validators[k] = v
	}
	out.Proposals = make(map[string]json.RawMessage, len(s.Proposals))
	for k, v := range s.Proposals {
		out.Proposals[k] = v
	}
	out.Votes = make(map[string]map[string]json.RawMessage, len(s.Votes))
	for k, v := range s.Votes {
		inner := make(map[string]json.RawMessage, len(v))
		for voter, vote := range v {
			inner[voter] = vote
		}
		out.Votes[k] = inner
	}
	out.Bonds = make(map[string]BondState, len(s.Bonds))
	for k, v := range s.Bonds {
		out.Bonds[k] = v
	}
	out.SpendHolds = make(map[string]SpendState, len(s.SpendHolds))
	for k, v := range s.SpendHolds {
		cs := make(map[string]string, len(v.Captures))
		for ck, cv := range v.Captures {
			cs[ck] = cv
		}
		vv := v
		vv.Captures = cs
		if v.Receipts != nil {
			rs := make(map[string]string, len(v.Receipts))
			for rk, rv := range v.Receipts {
				rs[rk] = rv
			}
			vv.Receipts = rs
		}
		if v.Reserved != nil {
			rv := make(map[string]ReservationState, len(v.Reserved))
			for rk, rr := range v.Reserved {
				rv[rk] = rr
			}
			vv.Reserved = rv
		}
		out.SpendHolds[k] = vv
	}
	out.Starters = make(map[string]StarterState, len(s.Starters))
	for k, v := range s.Starters {
		out.Starters[k] = v
	}
	out.Attesters = make(map[string]BootnodeAttester, len(s.Attesters))
	for k, v := range s.Attesters {
		out.Attesters[k] = v
	}
	out.SignedNonces = make(map[string]uint64, len(s.SignedNonces))
	for k, v := range s.SignedNonces {
		out.SignedNonces[k] = v
	}
	out.RevokedAttesters = make(map[string]BootnodeRevocation, len(s.RevokedAttesters))
	for k, v := range s.RevokedAttesters {
		out.RevokedAttesters[k] = v
	}
	out.SpendTickets = make(map[string]SpendTicketState, len(s.SpendTickets))
	for k, v := range s.SpendTickets {
		out.SpendTickets[k] = v
	}
	out.ResourceSeqs = make(map[string]ResourceSeqState, len(s.ResourceSeqs))
	for k, v := range s.ResourceSeqs {
		out.ResourceSeqs[k] = v
	}
	return out
}
