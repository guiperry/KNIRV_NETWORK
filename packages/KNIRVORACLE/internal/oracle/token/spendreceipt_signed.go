package token

// Signed delivery-receipt capture (T-235 K1; design §2, v2-R2).
//
// CaptureWithSignedReceipt replaces the bare receipt-id attestation with a
// receipt the resource's listener signed. The Oracle checks, before it reads the
// hold:
//
//  1. the SDK signature, domain, purpose "delivery-receipt", chain and a short
//     window, with nonce == receipt_id;
//  2. a strict payload (schema knirv.delivery_receipt.v1, no unknown fields);
//  3. the provider key. It is NEVER taken from the receipt: the caller presents
//     the resource's owner-signed directory record, a ProviderKeySource
//     verifies it, and the receipt's signer must equal the record's
//     listener_pubkey. The record must be for the ticket's resource, unexpired,
//     and must not roll back the resource's highest seen seq.
//
// Then, under n.mu in the same critical section as the no-overspend gate, the
// receipt must match an ISSUED ticket row (K1a): same hold, connection,
// resource and action, delivered before the ticket expired, and the amount must
// fit what is left of the ticket's max spend. One durable spend_capture record
// carries the ticket and the record seq, so replay restores both.
//
// The Oracle reads no DHT. With no ProviderKeySource wired, a signed capture is
// refused and RequireSigned cannot be turned on. The test-only static source
// lives in a _test.go file; production has no key allow-list.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

const (
	// DeliveryReceiptSchema is the receipt payload schema. K0 (the SDK type)
	// will carry the same fields; this local struct is replaced then.
	DeliveryReceiptSchema = "knirv.delivery_receipt.v1"
	// DeliveryReceiptPurpose is the SDK message purpose of a receipt.
	DeliveryReceiptPurpose = "delivery-receipt"
	// deliveryReceiptMaxWindow caps a receipt envelope's validity window. A late
	// receipt is re-signed by the provider over the same receipt id.
	deliveryReceiptMaxWindow = 10 * time.Minute
	// deliveredSkew is how far into the future delivered_at may be.
	deliveredSkew = 60 * time.Second
)

// Signed-receipt capture errors.
var (
	// ErrSpendReceiptSignature: the receipt envelope, signature or payload is refused.
	ErrSpendReceiptSignature = errors.New("spend capture: delivery receipt refused")
	// ErrSpendReceiptRecord: the presented directory record is refused.
	ErrSpendReceiptRecord = errors.New("spend capture: directory record refused")
	// ErrSpendReceiptProvider: the receipt signer is not the resource's registered listener key.
	ErrSpendReceiptProvider = errors.New("spend capture: receipt signer is not the resource's registered listener key")
	// ErrSpendReceiptRollback: the record's seq is below (or conflicts with) the highest seen.
	ErrSpendReceiptRollback = errors.New("spend capture: directory record seq rolls back")
	// ErrSpendReceiptTicket: the receipt does not match its issued ticket or hold.
	ErrSpendReceiptTicket = errors.New("spend capture: receipt does not match its ticket")
	// ErrSpendReceiptOverTicket: the amount exceeds what is left of the ticket's max spend.
	ErrSpendReceiptOverTicket = errors.New("spend capture: receipt amount above the ticket's remaining max spend")
	// ErrSpendReceiptsSignedRequired: the bare receipt-id path is closed (RequireSigned).
	ErrSpendReceiptsSignedRequired = errors.New("spend capture: a signed delivery receipt is required")
	// ErrProviderKeySourceUnset: no directory record verifier is wired.
	ErrProviderKeySourceUnset = errors.New("spend capture: no directory record verifier is wired")
)

// DeliveryReceipt is the signed receipt payload (design §2), canonical JSON.
type DeliveryReceipt struct {
	Schema          string `json:"schema"`
	ReceiptID       string `json:"receipt_id"`
	TicketID        string `json:"ticket_id"`
	ConnectionID    string `json:"connection_id"`
	Resource        string `json:"resource"`
	Action          string `json:"action"`
	CallID          string `json:"call_id"`
	AmountBaseUnits string `json:"amount_base_units"`
	DeliveredAtUnix uint64 `json:"delivered_at_unix"`
	// Provider is the signer's compressed secp256k1 key, hex. It is only a
	// cross-check against the envelope signer; it is never the trust source.
	Provider string `json:"provider"`
}

// ProviderRecord is a verified resource directory record (directory v2).
type ProviderRecord struct {
	// ResourceID is the resource the owner signed the record for.
	ResourceID string
	// ListenerPubKey is the owner-signed listener key (compressed secp256k1).
	ListenerPubKey []byte
	// Seq orders records of one resource; a lower seq never replaces a higher one.
	Seq uint64
	// ExpiresAtUnix is when the record stops being valid.
	ExpiresAtUnix uint64
	// PayloadSHA256 is the digest of the record's signed payload (hex), so an
	// equal seq with a different payload can be told apart.
	PayloadSHA256 string
}

// ProviderKeySource verifies an owner-signed directory record presented with a
// receipt (owner signature, chain, structure) and returns its fields. The real
// implementation is the SDK VerifyDirectoryRecordV2 (T-232 follow-up). The
// Oracle itself checks expiry, resource, key equality and seq.
type ProviderKeySource interface {
	VerifyProviderRecord(raw []byte, chainID string, now time.Time) (*ProviderRecord, error)
}

type resourceSeq struct {
	Seq          uint64
	RecordSHA256 string
}

type receiptPolicy struct {
	requireSigned bool
	source        ProviderKeySource
}

// SetSpendReceiptPolicy wires the record verifier and the RequireSigned switch.
// requireSigned without a source is refused: the bare receipt-id path may only
// be closed once signed receipts can actually be checked.
func (n *NRN) SetSpendReceiptPolicy(requireSigned bool, source ProviderKeySource) error {
	if requireSigned && source == nil {
		return ErrProviderKeySourceUnset
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.receiptPolicy = receiptPolicy{requireSigned: requireSigned, source: source}
	return nil
}

func (n *NRN) signedReceiptsRequired() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.receiptPolicy.requireSigned
}

// newStrictDecoder decodes one JSON object and refuses unknown fields.
func newStrictDecoder(raw []byte) *json.Decoder {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec
}

var receiptAmountPattern = regexp.MustCompile(`^[1-9][0-9]{0,77}$`)

// CaptureWithSignedReceipt captures the amount of a provider-signed delivery
// receipt against holdID and returns the call id it captured. directoryRecord
// is the resource's owner-signed directory record, presented by the caller.
func (n *NRN) CaptureWithSignedReceipt(holdID string, receipt knirvsigning.SignedMessage, directoryRecord []byte, now time.Time) (string, error) {
	n.mu.RLock()
	source := n.receiptPolicy.source
	n.mu.RUnlock()
	if source == nil {
		return "", ErrProviderKeySourceUnset
	}
	chainID := n.ChainID()
	if chainID == "" {
		return "", fmt.Errorf("%w: no chain id", ErrSpendReceiptSignature)
	}
	rc, err := verifiedReceipt(receipt, chainID, now)
	if err != nil {
		return "", err
	}
	amount, _ := new(big.Int).SetString(rc.AmountBaseUnits, 10)

	rec, err := source.VerifyProviderRecord(directoryRecord, chainID, now)
	if err != nil || rec == nil {
		return "", fmt.Errorf("%w: %v", ErrSpendReceiptRecord, err)
	}
	if rec.ResourceID != rc.Resource {
		return "", fmt.Errorf("%w: record is for another resource", ErrSpendReceiptRecord)
	}
	if rec.ExpiresAtUnix == 0 || uint64(now.Unix()) >= rec.ExpiresAtUnix {
		return "", fmt.Errorf("%w: record expired", ErrSpendReceiptRecord)
	}
	if rec.PayloadSHA256 == "" {
		return "", fmt.Errorf("%w: record has no payload digest", ErrSpendReceiptRecord)
	}
	// The provider key is the record's, never the receipt's: a record without a
	// listener key registers nobody.
	if len(rec.ListenerPubKey) == 0 || !bytes.Equal(rec.ListenerPubKey, receipt.PublicKey) {
		return "", ErrSpendReceiptProvider
	}
	bind := &signedCaptureBinding{
		ticketID: rc.TicketID, connectionID: rc.ConnectionID, resource: rc.Resource, action: rc.Action,
		deliveredAt: rc.DeliveredAtUnix, seq: rec.Seq, recordSHA: rec.PayloadSHA256, now: now,
	}
	if err := n.captureBound(holdID, rc.CallID, rc.ReceiptID, amount, now, bind); err != nil {
		return "", err
	}
	return rc.CallID, nil
}

// verifiedReceipt runs the SDK envelope checks and decodes the strict payload.
func verifiedReceipt(m knirvsigning.SignedMessage, chainID string, now time.Time) (*DeliveryReceipt, error) {
	env, err := knirvsigning.ParseMessageEnvelope(m.Envelope)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSpendReceiptSignature, err)
	}
	if env.Nonce == "" || env.ExpiresAtUnix <= env.IssuedAtUnix ||
		time.Duration(env.ExpiresAtUnix-env.IssuedAtUnix)*time.Second > deliveryReceiptMaxWindow {
		return nil, fmt.Errorf("%w: window", ErrSpendReceiptSignature)
	}
	if err := knirvsigning.VerifyMessage(m, knirvsigning.ChainDomain, DeliveryReceiptPurpose, chainID, env.Nonce, now); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSpendReceiptSignature, err)
	}
	var rc DeliveryReceipt
	dec := newStrictDecoder(env.Payload)
	if err := dec.Decode(&rc); err != nil || dec.More() {
		return nil, fmt.Errorf("%w: payload", ErrSpendReceiptSignature)
	}
	switch {
	case rc.Schema != DeliveryReceiptSchema:
		return nil, fmt.Errorf("%w: schema", ErrSpendReceiptSignature)
	case ValidateReceiptID(rc.ReceiptID) != nil || rc.ReceiptID != env.Nonce:
		return nil, fmt.Errorf("%w: receipt id", ErrSpendReceiptSignature)
	case rc.TicketID == "" || rc.ConnectionID == "" || rc.Resource == "" || rc.Action == "" || rc.CallID == "":
		return nil, fmt.Errorf("%w: missing field", ErrSpendReceiptSignature)
	case !receiptAmountPattern.MatchString(rc.AmountBaseUnits):
		return nil, fmt.Errorf("%w: amount", ErrSpendReceiptSignature)
	case rc.DeliveredAtUnix == 0 || rc.DeliveredAtUnix > uint64(now.Add(deliveredSkew).Unix()):
		return nil, fmt.Errorf("%w: delivered_at", ErrSpendReceiptSignature)
	}
	provider, err := hex.DecodeString(rc.Provider)
	if err != nil || !bytes.Equal(provider, m.PublicKey) {
		return nil, fmt.Errorf("%w: provider is not the signer", ErrSpendReceiptSignature)
	}
	return &rc, nil
}

// signedCaptureBinding carries a verified receipt's ticket, resource and record
// facts into the capture critical section. Its methods are nil-safe so the
// plain capture path stays unchanged.
type signedCaptureBinding struct {
	ticketID, connectionID, resource, action string
	deliveredAt, seq                         uint64
	recordSHA                                string
	now                                      time.Time
}

func (b *signedCaptureBinding) ticketIDOrEmpty() string {
	if b == nil {
		return ""
	}
	return b.ticketID
}
func (b *signedCaptureBinding) resourceIDOrEmpty() string {
	if b == nil {
		return ""
	}
	return b.resource
}
func (b *signedCaptureBinding) seqOrZero() uint64 {
	if b == nil {
		return 0
	}
	return b.seq
}
func (b *signedCaptureBinding) digestOrEmpty() string {
	if b == nil {
		return ""
	}
	return b.recordSHA
}

// checkLocked runs the ticket and seq gates. Callers hold n.mu.
func (b *signedCaptureBinding) checkLocked(n *NRN, sh *spendHold, cost *big.Int) error {
	t, err := n.spendTicketForCaptureLocked(b.ticketID)
	if err != nil {
		return err
	}
	if t.HoldID != sh.HoldID || t.ConnectionID != b.connectionID || sh.ConnectionID != b.connectionID ||
		t.Resource != b.resource || t.Action != b.action {
		return fmt.Errorf("%w (ticket %s)", ErrSpendReceiptTicket, b.ticketID)
	}
	if b.deliveredAt > t.ExpiresAtUnix {
		return fmt.Errorf("%w: delivered after the ticket expired", ErrSpendReceiptTicket)
	}
	captured := new(big.Int)
	if row := n.spendTickets[b.ticketID]; row != nil && row.Captured != nil {
		captured = row.Captured
	}
	if new(big.Int).Add(captured, cost).Cmp(t.MaxSpend) > 0 {
		return fmt.Errorf("%w (ticket %s)", ErrSpendReceiptOverTicket, b.ticketID)
	}
	if prev, ok := n.resourceSeqs[b.resource]; ok {
		if b.seq < prev.Seq || (b.seq == prev.Seq && b.recordSHA != prev.RecordSHA256) {
			return fmt.Errorf("%w (resource %s: seq %d, seen %d)", ErrSpendReceiptRollback, b.resource, b.seq, prev.Seq)
		}
	}
	return nil
}

// applyLocked updates the in-memory state after the capture record is durable.
func (b *signedCaptureBinding) applyLocked(n *NRN, cost *big.Int) {
	if b == nil {
		return
	}
	if row := n.spendTickets[b.ticketID]; row != nil {
		if row.Captured == nil {
			row.Captured = new(big.Int)
		}
		row.Captured = new(big.Int).Add(row.Captured, cost)
	}
	if n.resourceSeqs == nil {
		n.resourceSeqs = map[string]resourceSeq{}
	}
	n.resourceSeqs[b.resource] = resourceSeq{Seq: b.seq, RecordSHA256: b.recordSHA}
}

// HydrateResourceSeqs replaces the in-memory anti-rollback store with the
// ledger state, so a restarted or promoted root keeps refusing old records.
func (n *NRN) HydrateResourceSeqs(seqs map[string]ledger.ResourceSeqState) error {
	restored := make(map[string]resourceSeq, len(seqs))
	for id, s := range seqs {
		if id == "" || s.RecordSHA256 == "" {
			return fmt.Errorf("hydrate resource seq %q: resource and record digest are required", id)
		}
		restored[id] = resourceSeq{Seq: s.Seq, RecordSHA256: s.RecordSHA256}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.resourceSeqs = restored
	return nil
}
