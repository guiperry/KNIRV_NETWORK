// Package promotion holds the epoch core of standby promotion (T-222 unit E1,
// OQ-38 = D): the durable promotion record and its validation, the epoch resume
// rule, and the replica epoch high-water.
//
// The package is a leaf: it imports only the standard library and changes no
// Oracle state by itself. The follower rule (E2), the promotion entry point
// (E3) and the gateway source (E4) call it.
//
// Not in this unit (held on open owner questions, see the E1 report):
//   - verifying the quorum signatures and the head-committed validator set
//     (E1b; the signature purpose label is not yet in the SDK table);
//   - the owner veto record and the veto-key high-water (OQ-44, OQ-46).
//
// Fixed by the design and enforced here: the epoch is never derived from the
// wall clock, config or a peer's claim; a promotion adds exactly one epoch; a
// veto window of zero is refused, because it would silently turn D into B.
package promotion

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"time"
)

const (
	// SchemaV1 is the promotion record schema this package reads and writes.
	SchemaV1 = "knirv.oracle.promotion.v1"

	// AuthorisationQuorum is the only authorisation kind under OQ-38 = D.
	AuthorisationQuorum = "quorum"

	// DefaultVetoWindow is the design default (v2-a): 15 minutes.
	DefaultVetoWindow = 15 * time.Minute
	// MinVetoWindow and MaxVetoWindow bound the veto window (v2-a).
	MinVetoWindow = 5 * time.Minute
	MaxVetoWindow = 60 * time.Minute

	// MaxIDLen caps network, chain and address strings.
	MaxIDLen = 256
	// MaxSignatures caps the quorum signature list.
	MaxSignatures = 1024
	// MaxRecordBytes caps a promotion record file.
	MaxRecordBytes = 1 << 20

	// MaxDecidedAtUnix caps decided_at so decided + window cannot overflow
	// (year 9999-12-31; V N4).
	MaxDecidedAtUnix = 253402300799

	hashHexLen = 64
)

// Errors. Callers match with errors.Is; every validation failure wraps
// ErrInvalidRecord.
var (
	ErrInvalidRecord     = errors.New("promotion: invalid record")
	ErrPromotionPending  = errors.New("promotion: a promotion is already pending")
	ErrReplay            = errors.New("promotion: record does not extend the current head")
	ErrWrongNetwork      = errors.New("promotion: record is for another network or chain")
	ErrStaleRecord       = errors.New("promotion: record is below the persisted epoch")
	ErrRecordAhead       = errors.New("promotion: record is ahead of the persisted epoch")
	ErrHighWaterDecrease = errors.New("promotion: epoch high-water never decreases")
	ErrEpochZero         = errors.New("promotion: epoch 0 is invalid")
)

// Record is promotion.json: written and fsynced before the credential swap,
// marked after the first epoch+1 head (design §3.2, §3.8, §10.1, §10.3).
// It names one owner_address (v2-c erratum: the promoted/fenced pair is
// dropped; the epoch is the writer discriminator).
type Record struct {
	Schema            string        `json:"schema"`
	NetworkID         string        `json:"network_id"`
	OracleChainID     string        `json:"oracle_chain_id"`
	FromEpoch         uint64        `json:"from_epoch"`
	ToEpoch           uint64        `json:"to_epoch"`
	OwnerAddress      string        `json:"owner_address"`
	BaseHeadHash      string        `json:"base_head_hash"`
	BaseHeadSeq       uint64        `json:"base_head_seq"`
	StateRoot         string        `json:"state_root"`
	DecidedAtUnix     int64         `json:"decided_at_unix"`
	VetoWindowSeconds int64         `json:"veto_window_seconds"`
	VetoDeadlineUnix  int64         `json:"veto_deadline_unix"`
	Authorisation     Authorisation `json:"authorisation"`
	// PromotedAtUnix is the marker written after the first epoch+1 head.
	PromotedAtUnix int64 `json:"promoted_at_unix,omitempty"`
	// AbortedAtUnix and AbortReason mark a promotion stopped before the swap
	// (an operator cancel; a veto once OQ-46 is answered).
	AbortedAtUnix int64  `json:"aborted_at_unix,omitempty"`
	AbortReason   string `json:"abort_reason,omitempty"`
}

// Authorisation carries the quorum signatures over the canonical record. E1
// checks their shape only; E1b verifies them against the head-committed
// validator set.
type Authorisation struct {
	Kind       string            `json:"kind"`
	Signatures []QuorumSignature `json:"signatures"`
}

// QuorumSignature is one validator's SDK canonical signature (base64 fields as
// the SDK signing package emits them).
type QuorumSignature struct {
	Address   string `json:"address"`
	PublicKey string `json:"public_key"`
	Envelope  string `json:"envelope"`
	Signature string `json:"signature"`
}

// State is where a record stands.
type State string

const (
	StatePending  State = "pending"
	StatePromoted State = "promoted"
	StateAborted  State = "aborted"
)

// State reports the record's lifecycle state from its markers.
func (r Record) State() State {
	switch {
	case r.AbortedAtUnix != 0:
		return StateAborted
	case r.PromotedAtUnix != 0:
		return StatePromoted
	default:
		return StatePending
	}
}

// NewRecord builds an unsigned pending record for a promotion of the head at
// (fromEpoch, baseSeq, baseHash) decided at decidedAt with the given window.
// It derives to_epoch and the veto deadline; it never reads a clock itself.
func NewRecord(networkID, chainID, owner string, fromEpoch, baseSeq uint64, baseHash, stateRoot string, decidedAt time.Time, window time.Duration) (Record, error) {
	if fromEpoch == math.MaxUint64 {
		return Record{}, invalid("from_epoch %d cannot be incremented", fromEpoch)
	}
	r := Record{
		Schema:            SchemaV1,
		NetworkID:         networkID,
		OracleChainID:     chainID,
		FromEpoch:         fromEpoch,
		ToEpoch:           fromEpoch + 1,
		OwnerAddress:      owner,
		BaseHeadHash:      baseHash,
		BaseHeadSeq:       baseSeq,
		StateRoot:         stateRoot,
		DecidedAtUnix:     decidedAt.Unix(),
		VetoWindowSeconds: int64(window / time.Second),
		Authorisation:     Authorisation{Kind: AuthorisationQuorum, Signatures: []QuorumSignature{}},
	}
	r.VetoDeadlineUnix = r.DecidedAtUnix + r.VetoWindowSeconds
	if err := r.validateBody(); err != nil {
		return Record{}, err
	}
	return r, nil
}

// SigningPayload is the canonical record the quorum signs: the record with the
// authorisation emptied and the lifecycle markers cleared, so the signatures
// and later markers never change what was signed.
func (r Record) SigningPayload() ([]byte, error) {
	r.Authorisation = Authorisation{Kind: AuthorisationQuorum, Signatures: []QuorumSignature{}}
	r.PromotedAtUnix, r.AbortedAtUnix, r.AbortReason = 0, 0, ""
	return json.Marshal(r)
}

// Encode returns the canonical file bytes: json.Marshal in field order plus
// one final newline. It validates first, so an invalid record is never written.
func Encode(r Record) ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("%w: encode: %v", ErrInvalidRecord, err)
	}
	return append(body, '\n'), nil
}

// Decode parses a record strictly (no unknown fields, no trailing data, the
// size cap) and validates it.
func Decode(data []byte) (Record, error) {
	if len(data) > MaxRecordBytes {
		return Record{}, invalid("record is %d bytes, limit %d", len(data), MaxRecordBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r Record
	if err := dec.Decode(&r); err != nil {
		return Record{}, invalid("decode: %v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return Record{}, invalid("trailing data after the record")
	}
	if err := r.Validate(); err != nil {
		return Record{}, err
	}
	return r, nil
}

// Validate checks every rule that needs no signature, no validator set and no
// clock (S6: anything missing refuses).
func (r Record) Validate() error {
	if err := r.validateBody(); err != nil {
		return err
	}
	return r.validateMarkers()
}

func (r Record) validateBody() error {
	if r.Schema != SchemaV1 {
		return invalid("schema %q is not %q", r.Schema, SchemaV1)
	}
	for _, f := range []struct{ name, v string }{
		{"network_id", r.NetworkID},
		{"oracle_chain_id", r.OracleChainID},
		{"owner_address", r.OwnerAddress},
	} {
		if err := checkID(f.name, f.v); err != nil {
			return err
		}
	}
	if r.FromEpoch == 0 {
		return fmt.Errorf("%w: from_epoch: %w", ErrInvalidRecord, ErrEpochZero)
	}
	if r.FromEpoch == math.MaxUint64 || r.ToEpoch != r.FromEpoch+1 {
		return invalid("to_epoch %d is not from_epoch %d + 1", r.ToEpoch, r.FromEpoch)
	}
	if err := checkHash("base_head_hash", r.BaseHeadHash); err != nil {
		return err
	}
	if r.BaseHeadSeq == 0 {
		return invalid("base_head_seq must be at least 1")
	}
	if err := checkHash("state_root", r.StateRoot); err != nil {
		return err
	}
	if r.DecidedAtUnix <= 0 || r.DecidedAtUnix > MaxDecidedAtUnix {
		return invalid("decided_at_unix must be in (0, %d]", MaxDecidedAtUnix)
	}
	window := time.Duration(r.VetoWindowSeconds) * time.Second
	if r.VetoWindowSeconds <= 0 || window < MinVetoWindow || window > MaxVetoWindow {
		return invalid("veto window %ds is outside [%s, %s]", r.VetoWindowSeconds, MinVetoWindow, MaxVetoWindow)
	}
	if r.VetoDeadlineUnix != r.DecidedAtUnix+r.VetoWindowSeconds {
		return invalid("veto_deadline_unix is not decided_at_unix + veto_window_seconds")
	}
	return r.Authorisation.validateShape()
}

func (r Record) validateMarkers() error {
	if r.PromotedAtUnix < 0 || r.AbortedAtUnix < 0 {
		return invalid("negative lifecycle marker")
	}
	if r.PromotedAtUnix != 0 && r.AbortedAtUnix != 0 {
		return invalid("a record cannot be both promoted and aborted")
	}
	if r.PromotedAtUnix != 0 && r.PromotedAtUnix < r.VetoDeadlineUnix {
		return invalid("promoted before the veto deadline")
	}
	if r.AbortedAtUnix != 0 && r.AbortReason == "" {
		return invalid("an aborted record needs abort_reason")
	}
	if r.AbortedAtUnix == 0 && r.AbortReason != "" {
		return invalid("abort_reason without aborted_at_unix")
	}
	if len(r.AbortReason) > MaxIDLen {
		return invalid("abort_reason is %d bytes, limit %d", len(r.AbortReason), MaxIDLen)
	}
	return nil
}

// validateShape checks the authorisation without verifying any signature:
// kind, size, required fields and one signature per address.
func (a Authorisation) validateShape() error {
	if a.Kind != AuthorisationQuorum {
		return invalid("authorisation kind %q is not %q", a.Kind, AuthorisationQuorum)
	}
	if a.Signatures == nil {
		return invalid("authorisation.signatures is required (may be empty only before signing)")
	}
	if len(a.Signatures) > MaxSignatures {
		return invalid("%d signatures, limit %d", len(a.Signatures), MaxSignatures)
	}
	seen := make(map[string]bool, len(a.Signatures))
	for i, s := range a.Signatures {
		if err := checkID(fmt.Sprintf("signatures[%d].address", i), s.Address); err != nil {
			return err
		}
		if s.PublicKey == "" || s.Envelope == "" || s.Signature == "" {
			return invalid("signatures[%d] is missing public_key, envelope or signature", i)
		}
		if seen[s.Address] {
			return invalid("duplicate signature from %q", s.Address)
		}
		seen[s.Address] = true
	}
	return nil
}

// HeadRef names the head a node holds now: the only inputs Admit trusts.
type HeadRef struct {
	NetworkID     string
	OracleChainID string
	Epoch         uint64
	Seq           uint64
	Hash          string
	StateRoot     string
}

// Admit decides whether a new record may start on a node whose current head is
// cur and whose stored record (nil when none) is existing. It refuses a second
// promotion while one is pending, a record below a promoted one (the fsynced
// record wins over the head file, n2: an epoch is never minted twice), a
// replay of an aborted decision, and a record that does not extend exactly the
// current head (design T8: a replayed promotion.json).
func Admit(rec Record, existing *Record, cur HeadRef) error {
	if err := rec.Validate(); err != nil {
		return err
	}
	if rec.State() != StatePending {
		return invalid("a new record must be pending")
	}
	if err := admitAfter(rec, existing); err != nil {
		return err
	}
	if rec.NetworkID != cur.NetworkID || rec.OracleChainID != cur.OracleChainID {
		return ErrWrongNetwork
	}
	if cur.Epoch == 0 {
		return ErrEpochZero
	}
	if rec.FromEpoch != cur.Epoch || rec.BaseHeadSeq != cur.Seq || rec.BaseHeadHash != cur.Hash || rec.StateRoot != cur.StateRoot {
		return ErrReplay
	}
	return nil
}

// admitAfter checks a new record against the stored one (nil when none).
func admitAfter(rec Record, existing *Record) error {
	if existing == nil {
		return nil
	}
	if err := existing.Validate(); err != nil {
		return err
	}
	if existing.NetworkID != rec.NetworkID || existing.OracleChainID != rec.OracleChainID {
		return ErrWrongNetwork
	}
	switch existing.State() {
	case StatePending:
		return ErrPromotionPending
	case StatePromoted:
		// The head file may lag the fsynced record after a crash; a record
		// from below the promoted epoch would mint to_epoch a second time.
		if rec.FromEpoch < existing.ToEpoch {
			return ErrStaleRecord
		}
	case StateAborted:
		if rec.FromEpoch < existing.FromEpoch {
			return ErrStaleRecord
		}
		// A new decision on the same base must be later than the aborted one,
		// so a replayed copy of the aborted decision cannot restart.
		if rec.FromEpoch == existing.FromEpoch && rec.DecidedAtUnix <= existing.DecidedAtUnix {
			return ErrReplay
		}
	}
	return nil
}

func checkID(field, v string) error {
	if v == "" {
		return invalid("%s is required", field)
	}
	if len(v) > MaxIDLen {
		return invalid("%s is %d bytes, limit %d", field, len(v), MaxIDLen)
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e {
			return invalid("%s has a non-printable byte", field)
		}
	}
	return nil
}

func checkHash(field, v string) error {
	if len(v) != hashHexLen {
		return invalid("%s must be %d lowercase hex characters", field, hashHexLen)
	}
	raw, err := hex.DecodeString(v)
	if err != nil || hex.EncodeToString(raw) != v {
		return invalid("%s must be lowercase hex", field)
	}
	return nil
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRecord, fmt.Sprintf(format, args...))
}
