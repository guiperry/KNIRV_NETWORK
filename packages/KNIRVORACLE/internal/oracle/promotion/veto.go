package promotion

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

// T-222 E3 owner veto (design §10.1, §11.2 R5, §13.1; OQ-44 = A, OQ-46 = A).
//
// A veto stops a pending promotion before its swap. It is signed by the chained
// owner veto key (VetoKey, from ChainVetoKey), never by the Oracle root key and
// never by the old active's AppRole. It binds to one record (its hash), one
// to_epoch and one nonce. A veto after the deadline is refused: past the window
// the quorum alone decides (D degrades to B).
const (
	// VetoSchema is the veto payload schema (§11.2 b).
	VetoSchema = "knirv.oracle.promotion-veto.v1"
	// PurposeVeto is the SDK purpose of a veto. It is not in the SDK reserved
	// table yet; the core does not gate on the table (as for the rotation purpose).
	PurposeVeto = "promotion-veto"
)

var (
	// ErrVetoNotOwner: the veto is not signed by the chained owner veto key.
	ErrVetoNotOwner = errors.New("promotion: veto not signed by the owner veto key")
	// ErrVetoBinding: the veto names another network, chain, record or epoch.
	ErrVetoBinding = errors.New("promotion: veto not bound to this promotion record")
	// ErrVetoReplay: the veto nonce was already used.
	ErrVetoReplay = errors.New("promotion: veto nonce already used")
	// ErrVetoTooLate: the veto arrived at or after the veto deadline.
	ErrVetoTooLate = errors.New("promotion: veto after the veto deadline")
	// ErrVetoNotPending: only a pending record can be vetoed.
	ErrVetoNotPending = errors.New("promotion: only a pending promotion can be vetoed")
)

// PromotionVeto is the signed veto payload (§11.2 b).
type PromotionVeto struct {
	Schema              string `json:"schema"`
	NetworkID           string `json:"network_id"`
	OracleChainID       string `json:"oracle_chain_id"`
	PromotionRecordHash string `json:"promotion_record_hash"`
	ToEpoch             uint64 `json:"to_epoch"`
	Nonce               string `json:"nonce"`
}

// Payload is the canonical bytes a veto signs: the struct in field order.
func (v PromotionVeto) Payload() ([]byte, error) { return json.Marshal(v) }

// RecordHash is the hex SHA-256 of the record's signing payload. The veto binds
// to it, so a veto for one record cannot stop another.
func RecordHash(rec Record) (string, error) {
	p, err := rec.SigningPayload()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(p)
	return hex.EncodeToString(sum[:]), nil
}

// SignVeto signs v with the owner veto key's private key through SDK canonical
// signing. Owner tooling and tests use it; the Oracle never holds a veto key.
func SignVeto(vetoPriv []byte, v PromotionVeto, nonce string, issuedAt, expiresAt time.Time) (signing.SignedMessage, error) {
	payload, err := v.Payload()
	if err != nil {
		return signing.SignedMessage{}, err
	}
	return signing.SignMessage(vetoPriv, signing.MessageEnvelope{
		SchemaVersion: signing.MessageSchemaVersion,
		Domain:        signing.OracleDomain,
		Purpose:       PurposeVeto,
		ChainID:       v.OracleChainID,
		Nonce:         nonce,
		IssuedAtUnix:  issuedAt.Unix(),
		ExpiresAtUnix: expiresAt.Unix(),
		Payload:       payload,
	})
}

// VetoLedger remembers the nonces of accepted vetoes, so a replayed veto is
// refused. It is persisted to dir/promotion_veto.json by Persist (T-833); the
// Oracle loads it at start with ReadVetoLedger and refuses to start on a
// ledger it cannot read (fail closed).
type VetoLedger struct {
	mu   sync.Mutex
	used map[string]struct{}
}

// VetoLedgerFile is the durable veto nonce ledger, in the Oracle data dir.
const VetoLedgerFile = "promotion_veto.json"

const vetoLedgerSchema = "knirv.oracle.promotion-veto-ledger.v1"

// maxVetoLedgerBytes caps the ledger read. A ledger grows by one nonce per
// accepted veto, so this bounds it far above any real use.
const maxVetoLedgerBytes = 1 << 20

type vetoLedgerDisk struct {
	Schema string   `json:"schema"`
	Nonces []string `json:"nonces"`
}

// NewVetoLedger returns an empty nonce ledger.
func NewVetoLedger() *VetoLedger {
	return &VetoLedger{used: make(map[string]struct{})}
}

// ReadVetoLedger loads dir/promotion_veto.json. A missing file is an empty
// ledger. Any other read or parse error is returned, and the caller refuses to
// start: a ledger that cannot be read must never read as "no vetoes used".
func ReadVetoLedger(dir string) (*VetoLedger, error) {
	l := NewVetoLedger()
	data, err := readCapped(filepath.Join(dir, VetoLedgerFile), maxVetoLedgerBytes)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, fmt.Errorf("promotion: read veto ledger: %w", err)
	}
	var d vetoLedgerDisk
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("promotion: parse veto ledger: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("promotion: veto ledger has trailing data")
	}
	if d.Schema != vetoLedgerSchema {
		return nil, fmt.Errorf("promotion: veto ledger schema %q", d.Schema)
	}
	for _, n := range d.Nonces {
		if err := checkID("nonce", n); err != nil {
			return nil, fmt.Errorf("promotion: veto ledger: %w", err)
		}
		l.used[n] = struct{}{}
	}
	return l, nil
}

// Persist writes the ledger to dir/promotion_veto.json durably (temp file,
// fsync, rename). Nonces are written sorted, so the file is deterministic.
func (l *VetoLedger) Persist(dir string) error {
	l.mu.Lock()
	nonces := make([]string, 0, len(l.used))
	for n := range l.used {
		nonces = append(nonces, n)
	}
	l.mu.Unlock()
	sort.Strings(nonces)
	body, err := json.Marshal(vetoLedgerDisk{Schema: vetoLedgerSchema, Nonces: nonces})
	if err != nil {
		return err
	}
	return writeDurable(filepath.Join(dir, VetoLedgerFile), body)
}

// Release forgets a nonce that was recorded but whose veto was not applied
// (the record write failed), so the owner can resend the same veto.
func (l *VetoLedger) Release(nonce string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.used, nonce)
}

// VetoNonce returns the nonce of a signed veto after it has verified. It is
// the only way the runtime learns which nonce VerifyVeto recorded.
func VetoNonce(msg signing.SignedMessage) (string, error) {
	env, err := signing.ParseMessageEnvelope(msg.Envelope)
	if err != nil {
		return "", fmt.Errorf("%w: envelope: %v", ErrVetoBinding, err)
	}
	var v PromotionVeto
	if err := json.Unmarshal(env.Payload, &v); err != nil {
		return "", fmt.Errorf("%w: payload: %v", ErrVetoBinding, err)
	}
	return v.Nonce, nil
}

// VerifyVeto checks a signed veto against a pending record. vk is the chained
// owner veto key (zero = none held) and rootKey is the Oracle root public key
// (compressed hex). On success the nonce is recorded in used, so the same veto
// cannot be accepted twice. Checks, in order: a veto key exists and is not the
// root key; the record is pending and the veto arrives before the deadline; the
// signer is the owner veto key (a root-signed veto is refused here); the payload
// binds to this network, chain, record hash and to_epoch; the nonce is fresh;
// the SDK signature verifies at its issued-at time.
func VerifyVeto(rec Record, msg signing.SignedMessage, vk VetoKey, rootKey string, now time.Time, used *VetoLedger) error {
	if used == nil {
		return errors.New("promotion: veto nonce ledger is required")
	}
	// No owner veto key is held: no veto exists (OQ-46 = A; D degrades to B).
	if vk.IsZero() {
		return ErrNoVetoKey
	}
	if vk.Key == rootKey {
		return ErrVetoKeyIsRoot
	}
	if rec.State() != StatePending {
		return ErrVetoNotPending
	}
	if now.Unix() >= rec.VetoDeadlineUnix {
		return ErrVetoTooLate
	}
	if hex.EncodeToString(msg.PublicKey) != vk.Key {
		return ErrVetoNotOwner
	}
	env, err := signing.ParseMessageEnvelope(msg.Envelope)
	if err != nil {
		return fmt.Errorf("%w: envelope: %v", ErrVetoBinding, err)
	}
	dec := json.NewDecoder(bytes.NewReader(env.Payload))
	dec.DisallowUnknownFields()
	var v PromotionVeto
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("%w: payload: %v", ErrVetoBinding, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("%w: trailing data in payload", ErrVetoBinding)
	}
	canon, err := v.Payload()
	if err != nil || !bytes.Equal(canon, env.Payload) {
		return fmt.Errorf("%w: payload is not canonical", ErrVetoBinding)
	}
	recHash, err := RecordHash(rec)
	if err != nil {
		return err
	}
	switch {
	case v.Schema != VetoSchema:
		return fmt.Errorf("%w: schema %q", ErrVetoBinding, v.Schema)
	case v.NetworkID != rec.NetworkID || v.OracleChainID != rec.OracleChainID:
		return fmt.Errorf("%w: another network or chain", ErrVetoBinding)
	case v.PromotionRecordHash != recHash:
		return fmt.Errorf("%w: record hash mismatch", ErrVetoBinding)
	case v.ToEpoch != rec.ToEpoch:
		return fmt.Errorf("%w: to_epoch %d, record %d", ErrVetoBinding, v.ToEpoch, rec.ToEpoch)
	}
	if err := checkID("nonce", v.Nonce); err != nil {
		return fmt.Errorf("%w: %v", ErrVetoBinding, err)
	}
	if err := signing.VerifyMessagePayload(msg, signing.OracleDomain, PurposeVeto, rec.OracleChainID, env.Payload, time.Unix(env.IssuedAtUnix, 0)); err != nil {
		return fmt.Errorf("%w: signature: %v", ErrVetoNotOwner, err)
	}
	used.mu.Lock()
	defer used.mu.Unlock()
	if _, seen := used.used[v.Nonce]; seen {
		return ErrVetoReplay
	}
	used.used[v.Nonce] = struct{}{}
	return nil
}
