// Package embedconsent is the per-Cortex consent for remote idea embedding
// (T-355, follow-up of T-244 I4; owner OQ-43 = B: idea text may go to a remote
// embedding provider only with the owner's consent per Cortex).
//
// A consent record is an SDK canonical signed message (knirv.message.v1, domain
// knirv.cortex, purpose embedding-consent) signed with the Cortex key. Its
// payload names the Cortex, the Stem, the remote provider and a decision (allow
// or revoke) with a sequence number. The Cortex ID is "cortex-" +
// hex(sha256(compressed public key)[:16]), so the signer of a record is its
// Cortex exactly when the ID derived from the signing key is the record's
// cortex_id: a record signed by any other key is refused.
//
// Records are stored as F2 records of type embedding-consent, one partition per
// (Stem, Cortex) (T-287). The Gate reads them through Source on every call and
// keeps no cache, so a revoke takes effect on the next embedding call. Default
// OFF: no source, no record, an unreadable source or any doubt means no remote
// call.
package embedconsent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

const (
	// Schema is the consent payload schema.
	Schema = "knirv.graph.embedding-consent.v1"
	// SigningDomain and SigningPurpose bind a consent signature to this use.
	SigningDomain  = "knirv.cortex"
	SigningPurpose = "embedding-consent"
	// RecordType is the F2 record type consent records are stored under.
	RecordType = "embedding-consent"

	DecisionAllow  = "allow"
	DecisionRevoke = "revoke"

	// MaxRecords and MaxRecordBytes bound what one partition may hand the gate.
	MaxRecords     = 256
	MaxRecordBytes = 8192

	// issuedSkewSeconds is the SDK's allowed clock skew on issued_at.
	issuedSkewSeconds = 60

	// MaxAllowWindow is the longest an allow may stay in force: expires_at minus
	// issued_at above it is refused in Verify (SUP 14:50; the OQ-32 grant ceiling).
	// It is hard-coded, with no owner parameter: a store that withholds a newer
	// revoke can keep an allow alive for at most this long, and the owner re-signs
	// to renew. A revoke is not capped: an over-long revoke must still win.
	MaxAllowWindow = 30 * 24 * time.Hour
)

// Consent is the signed payload. Field order is the canonical JSON order.
type Consent struct {
	Schema   string `json:"schema"`
	CortexID string `json:"cortex_id"`
	StemID   string `json:"stem_id"`
	Provider string `json:"provider"`
	Decision string `json:"decision"`
	Seq      uint64 `json:"seq"`
}

// Payload is the canonical JSON of c.
func (c Consent) Payload() ([]byte, error) { return json.Marshal(c) }

// Source returns the raw consent records stored for (stemID, cortexID): the
// contents of the F2 records of type RecordType in that partition.
type Source interface {
	EmbeddingConsentRecords(stemID, cortexID string) ([][]byte, error)
}

// CortexIDFromPublicKey is the Cortex ID of a compressed secp256k1 key
// ("cortex-" + hex(sha256(key)[:16]), cli/cmd/cortex/cortex.go).
func CortexIDFromPublicKey(publicKey []byte) string {
	sum := sha256.Sum256(publicKey)
	return "cortex-" + hex.EncodeToString(sum[:16])
}

// ProviderID names a remote embedding provider for consent: the provider type
// and the endpoint's scheme and host (and port), lowercased. A consent is for
// one provider only. ok is false for an endpoint without an http(s) host.
func ProviderID(providerType, endpoint string) (string, bool) {
	u, err := url.Parse(endpoint)
	if err != nil || providerType == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Hostname() == "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return strings.ToLower(providerType) + "@" + scheme + "://" + host, true
}

// Sign builds a consent record (the JSON of an SDK SignedMessage) signed with
// the Cortex private key. Clients sign through the SDK core; this Go helper is
// the same SDK canonical signing and is used by tests and tools.
func Sign(privateKey []byte, c Consent, chainID, nonce string, issued, expires time.Time) ([]byte, error) {
	payload, err := c.Payload()
	if err != nil {
		return nil, err
	}
	msg, err := knirvsigning.SignMessage(privateKey, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        SigningDomain,
		Purpose:       SigningPurpose,
		ChainID:       chainID,
		Nonce:         nonce,
		IssuedAtUnix:  issued.Unix(),
		ExpiresAtUnix: expires.Unix(),
		Payload:       payload,
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(msg)
}

// verified is one authentic consent record.
type verified struct {
	consent Consent
	issued  int64
	expires int64
}

// Verify checks one record for (stemID, cortexID, provider) on chainID. The
// signature is checked at the record's own issue time, so an expired revoke is
// still an authentic revoke; whether an allow is still in force is decided by
// the Gate. It refuses everything else: malformed or oversized input, unknown
// fields, a non-canonical payload, another domain, purpose or chain, a forged
// signature, a signer that is not the named Cortex, another Stem or provider.
func Verify(record []byte, chainID, stemID, cortexID, provider string) (Consent, int64, int64, error) {
	if len(record) == 0 || len(record) > MaxRecordBytes {
		return Consent{}, 0, 0, errors.New("embedding consent: record size")
	}
	var msg knirvsigning.SignedMessage
	if err := strictDecode(record, &msg); err != nil {
		return Consent{}, 0, 0, fmt.Errorf("embedding consent: record: %w", err)
	}
	fields, err := knirvsigning.ParseMessageEnvelope(msg.Envelope)
	if err != nil {
		return Consent{}, 0, 0, fmt.Errorf("embedding consent: envelope: %w", err)
	}
	if fields.ExpiresAtUnix < fields.IssuedAtUnix {
		return Consent{}, 0, 0, errors.New("embedding consent: expires before issued")
	}
	if err := knirvsigning.VerifyMessagePayload(msg, SigningDomain, SigningPurpose, chainID, fields.Payload, time.Unix(fields.IssuedAtUnix, 0)); err != nil {
		return Consent{}, 0, 0, fmt.Errorf("embedding consent: signature: %w", err)
	}
	var c Consent
	if err := strictDecode(fields.Payload, &c); err != nil {
		return Consent{}, 0, 0, fmt.Errorf("embedding consent: payload: %w", err)
	}
	canonical, err := c.Payload()
	if err != nil || !bytes.Equal(canonical, fields.Payload) {
		return Consent{}, 0, 0, errors.New("embedding consent: payload is not canonical")
	}
	switch {
	case c.Schema != Schema:
		return Consent{}, 0, 0, errors.New("embedding consent: schema")
	case c.Decision != DecisionAllow && c.Decision != DecisionRevoke:
		return Consent{}, 0, 0, errors.New("embedding consent: decision")
	case c.Seq == 0:
		return Consent{}, 0, 0, errors.New("embedding consent: seq")
	case c.CortexID != cortexID || c.StemID != stemID || c.Provider != provider:
		return Consent{}, 0, 0, errors.New("embedding consent: not for this Cortex, Stem and provider")
	case CortexIDFromPublicKey(msg.PublicKey) != c.CortexID:
		return Consent{}, 0, 0, errors.New("embedding consent: not signed by the Cortex")
	case c.Decision == DecisionAllow && fields.ExpiresAtUnix-fields.IssuedAtUnix > int64(MaxAllowWindow/time.Second):
		return Consent{}, 0, 0, errors.New("embedding consent: allow window is longer than 30 days")
	}
	return c, fields.IssuedAtUnix, fields.ExpiresAtUnix, nil
}

func strictDecode(data []byte, v interface{}) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

// Gate answers whether a Cortex consented to its idea text going to the
// configured remote provider. It implements locator.RemoteEmbeddingConsent.
type Gate struct {
	source   Source
	chainID  string
	provider string
	now      func() time.Time
}

// NewGate returns a gate over source for provider on chainID.
func NewGate(source Source, chainID, provider string) *Gate {
	return &Gate{source: source, chainID: chainID, provider: provider, now: time.Now}
}

// RemoteEmbeddingAllowed reads the partition's records now and allows only
// when the authentic record with the highest seq is an allow that is in force
// (issued, not expired). At one seq a revoke wins over an allow. Records that
// do not verify are ignored: they can neither grant nor outrank.
func (g *Gate) RemoteEmbeddingAllowed(stemID, cortexID string) bool {
	if g == nil || g.source == nil || g.chainID == "" || g.provider == "" || stemID == "" || cortexID == "" {
		return false
	}
	records, err := g.source.EmbeddingConsentRecords(stemID, cortexID)
	if err != nil || len(records) > MaxRecords {
		return false
	}
	var best *verified
	for _, r := range records {
		c, issued, expires, err := Verify(r, g.chainID, stemID, cortexID, g.provider)
		if err != nil {
			continue
		}
		v := verified{consent: c, issued: issued, expires: expires}
		switch {
		case best == nil || c.Seq > best.consent.Seq:
			best = &v
		case c.Seq == best.consent.Seq && c.Decision == DecisionRevoke:
			best = &v
		}
	}
	if best == nil || best.consent.Decision != DecisionAllow {
		return false
	}
	now := g.now().Unix()
	return now >= best.issued-issuedSkewSeconds && now <= best.expires
}
