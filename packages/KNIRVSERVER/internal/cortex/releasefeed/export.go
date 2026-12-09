package releasefeed

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// csvHeader is the column order of the CSV export. envelope_base64 and
// signature_base64 are the same bytes the signed-JSON export carries for the line.
var csvHeader = []string{
	"seq", "prev_hash", "cortex_id", "grant_id", "stem_id", "kind", "resource_id",
	"amount_nrn", "time_unix", "time_utc", "signer_address", "envelope_base64", "signature_base64",
}

// ExportManifest is the signed summary of a signed-JSON export.
type ExportManifest struct {
	CortexID       string `json:"cortex_id"`
	Count          int    `json:"count"`
	FirstSeq       uint64 `json:"first_seq"`
	LastSeq        uint64 `json:"last_seq"`
	EntriesSHA256  string `json:"entries_sha256"`
	ExportedAtUnix int64  `json:"exported_at_unix"`
}

// Export is the signed-JSON export of one Cortex's feed. Every line keeps its own
// signature, and Signed covers the manifest, so a line cannot be edited, added or
// dropped without failing VerifyExport.
type Export struct {
	Manifest ExportManifest             `json:"manifest"`
	Entries  []Entry                    `json:"entries"`
	Signed   knirvsigning.SignedMessage `json:"signed"`
}

// entriesDigest is the hex SHA-256 over the entry hashes, in order.
func entriesDigest(entries []Entry) string {
	h := sha256.New()
	for _, e := range entries {
		raw, _ := hex.DecodeString(EntryHash(e))
		h.Write(raw)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func manifestFor(cortexID string, entries []Entry, exportedAt int64) ExportManifest {
	m := ExportManifest{
		CortexID: cortexID, Count: len(entries), EntriesSHA256: entriesDigest(entries),
		ExportedAtUnix: exportedAt,
	}
	if len(entries) > 0 {
		m.FirstSeq = entries[0].Seq
		m.LastSeq = entries[len(entries)-1].Seq
	}
	return m
}

// ExportCSV writes one Cortex's feed as CSV, oldest line first.
func (s *Store) ExportCSV(cortexID string) ([]byte, error) {
	if err := validID("cortex_id", cortexID); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if err := w.Write(csvHeader); err != nil {
		return nil, err
	}
	for _, e := range s.forCortex(cortexID) {
		row := []string{
			strconv.FormatUint(e.Seq, 10), e.PrevHash, e.CortexID, e.GrantID, e.StemID,
			string(e.Kind), e.ResourceID, e.AmountNRN, strconv.FormatInt(e.TimeUnix, 10),
			time.Unix(e.TimeUnix, 0).UTC().Format(time.RFC3339), e.Signed.Address,
			base64.StdEncoding.EncodeToString(e.Signed.Envelope),
			base64.StdEncoding.EncodeToString(e.Signed.Signature),
		}
		if err := w.Write(row); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ExportSigned builds the signed-JSON export of one Cortex's feed.
func (s *Store) ExportSigned(cortexID string) (Export, error) {
	if err := validID("cortex_id", cortexID); err != nil {
		return Export{}, err
	}
	if s.opts.Signer == nil {
		return Export{}, errors.New("releasefeed: feed is read-only (no signer)")
	}
	entries := s.forCortex(cortexID)
	exportedAt := s.opts.Now().Unix()
	manifest := manifestFor(cortexID, entries, exportedAt)
	payload, err := json.Marshal(manifest)
	if err != nil {
		return Export{}, err
	}
	signed, err := s.opts.Signer(knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        SigningDomain,
		Purpose:       PurposeExport,
		ChainID:       s.opts.ChainID,
		Nonce:         "release-feed-export:" + strconv.FormatInt(exportedAt, 10),
		IssuedAtUnix:  exportedAt,
		ExpiresAtUnix: exportedAt + envelopeWindowSeconds,
		Payload:       payload,
	})
	if err != nil {
		return Export{}, fmt.Errorf("releasefeed: sign export: %w", err)
	}
	return Export{Manifest: manifest, Entries: entries, Signed: signed}, nil
}

// VerifyExport checks a signed-JSON export: the manifest signature and signer, every
// line's own signature, that every line belongs to the manifest's Cortex, that the
// lines are in rising order, and that the manifest's count, range and digest match
// the lines present.
func VerifyExport(x Export, chainID, signerAddress string) error {
	if chainID == "" || signerAddress == "" {
		return fmt.Errorf("%w: chain ID and signer address are required", ErrInvalid)
	}
	if x.Signed.Address != signerAddress {
		return fmt.Errorf("%w: export is not signed by the feed signer", ErrVerify)
	}
	parsed, err := knirvsigning.ParseMessageEnvelope(x.Signed.Envelope)
	if err != nil {
		return fmt.Errorf("%w: export envelope: %v", ErrVerify, err)
	}
	payload, err := json.Marshal(x.Manifest)
	if err != nil {
		return fmt.Errorf("%w: export manifest: %v", ErrVerify, err)
	}
	issuedAt := time.Unix(parsed.IssuedAtUnix, 0)
	if err := knirvsigning.VerifyMessagePayload(x.Signed, SigningDomain, PurposeExport, chainID, payload, issuedAt); err != nil {
		return fmt.Errorf("%w: export manifest: %v", ErrVerify, err)
	}
	if parsed.IssuedAtUnix != x.Manifest.ExportedAtUnix {
		return fmt.Errorf("%w: export time does not match its envelope", ErrVerify)
	}
	var last uint64
	for _, e := range x.Entries {
		if err := VerifyEntry(e, chainID, signerAddress); err != nil {
			return err
		}
		if e.CortexID != x.Manifest.CortexID {
			return fmt.Errorf("%w: line %d belongs to another Cortex", ErrVerify, e.Seq)
		}
		if e.Seq <= last {
			return fmt.Errorf("%w: line %d is out of order", ErrVerify, e.Seq)
		}
		last = e.Seq
	}
	if want := manifestFor(x.Manifest.CortexID, x.Entries, x.Manifest.ExportedAtUnix); want != x.Manifest {
		return fmt.Errorf("%w: export lines do not match the signed manifest", ErrVerify)
	}
	return nil
}
