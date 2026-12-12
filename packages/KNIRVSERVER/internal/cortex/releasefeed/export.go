package releasefeed

import (
	"bytes"
	"encoding/base64"
	"encoding/csv"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// csvHeader is the column order of the CSV export. Columns are only ever added at
// the end. The last four signature columns carry the same bytes the JSON export
// carries for the line, so a CSV export verifies offline with EntriesFromCSV.
var csvHeader = []string{
	"seq", "prev_hash", "cortex_id", "grant_id", "stem_id", "kind", "resource_id",
	"amount_nrn", "time_unix", "time_utc", "signer_address", "envelope_base64", "signature_base64",
	"schema_version", "cortex_seq", "cortex_prev_hash", "connection_id", "ref_id", "public_key_base64",
}

// Export is the JSON export of one Cortex's whole feed. It carries no signature of
// its own: every line keeps its own SDK signature, and the lines form the Cortex's
// own hash chain from its line 1, so a line cannot be edited, dropped, added or
// reordered without failing VerifyExport. Building an export never signs anything.
//
// An export cannot show that the newest lines were left off the end. A reader keeps
// the last cortex_seq it has seen and treats a smaller LastCortexSeq as a warning.
type Export struct {
	SchemaVersion  uint32  `json:"schema_version"`
	CortexID       string  `json:"cortex_id"`
	Count          int     `json:"count"`
	FirstCortexSeq uint64  `json:"first_cortex_seq"`
	LastCortexSeq  uint64  `json:"last_cortex_seq"`
	Entries        []Entry `json:"entries"`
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
			strconv.FormatUint(uint64(e.SchemaVersion), 10), strconv.FormatUint(e.CortexSeq, 10),
			e.CortexPrevHash, e.ConnectionID, e.RefID,
			base64.StdEncoding.EncodeToString(e.Signed.PublicKey),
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

// EntriesFromCSV reads a CSV export back into lines, so it can be checked with
// VerifyCortexChain. It does not verify anything itself. The time_utc column is
// derived from time_unix and must agree with it.
func EntriesFromCSV(r io.Reader) ([]Entry, error) {
	rows, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%w: csv: %v", ErrInvalid, err)
	}
	if len(rows) == 0 || !reflect.DeepEqual(rows[0], csvHeader) {
		return nil, fmt.Errorf("%w: csv header does not match", ErrInvalid)
	}
	col := map[string]int{}
	for i, name := range csvHeader {
		col[name] = i
	}
	entries := make([]Entry, 0, len(rows)-1)
	for n, row := range rows[1:] {
		bad := func(name string, err error) error {
			return fmt.Errorf("%w: csv row %d %s: %v", ErrInvalid, n+1, name, err)
		}
		seq, err := strconv.ParseUint(row[col["seq"]], 10, 64)
		if err != nil {
			return nil, bad("seq", err)
		}
		cseq, err := strconv.ParseUint(row[col["cortex_seq"]], 10, 64)
		if err != nil {
			return nil, bad("cortex_seq", err)
		}
		ver, err := strconv.ParseUint(row[col["schema_version"]], 10, 32)
		if err != nil {
			return nil, bad("schema_version", err)
		}
		at, err := strconv.ParseInt(row[col["time_unix"]], 10, 64)
		if err != nil {
			return nil, bad("time_unix", err)
		}
		if row[col["time_utc"]] != time.Unix(at, 0).UTC().Format(time.RFC3339) {
			return nil, bad("time_utc", fmt.Errorf("does not match time_unix"))
		}
		var signed knirvsigning.SignedMessage
		signed.Address = row[col["signer_address"]]
		if signed.Envelope, err = base64.StdEncoding.DecodeString(row[col["envelope_base64"]]); err != nil {
			return nil, bad("envelope_base64", err)
		}
		if signed.Signature, err = base64.StdEncoding.DecodeString(row[col["signature_base64"]]); err != nil {
			return nil, bad("signature_base64", err)
		}
		if signed.PublicKey, err = base64.StdEncoding.DecodeString(row[col["public_key_base64"]]); err != nil {
			return nil, bad("public_key_base64", err)
		}
		entries = append(entries, Entry{
			SchemaVersion: uint32(ver), Seq: seq, PrevHash: row[col["prev_hash"]],
			CortexSeq: cseq, CortexPrevHash: row[col["cortex_prev_hash"]],
			CortexID: row[col["cortex_id"]], GrantID: row[col["grant_id"]], StemID: row[col["stem_id"]],
			ConnectionID: row[col["connection_id"]], Kind: Kind(row[col["kind"]]),
			ResourceID: row[col["resource_id"]], RefID: row[col["ref_id"]], AmountNRN: row[col["amount_nrn"]],
			TimeUnix: at, Signed: signed,
		})
	}
	return entries, nil
}

// ExportJSON builds the JSON export of one Cortex's whole feed. It works on a
// read-only store, because it signs nothing.
// VerifyCSVExport checks a whole CSV export of one Cortex offline: the same
// rules as VerifyExport (it must start at the Cortex's line 1, every line is
// signed by the pinned key and linked, the Cortex chain has no gap). A CSV with
// its first rows cut off is refused. A CSV has no count or range summary, so
// they are taken from its rows; dropping the last rows is not visible here
// (the reader keeps its last cortex_seq, as with a JSON export).
func VerifyCSVExport(r io.Reader, cortexID, chainID, signerAddress string) error {
	entries, err := EntriesFromCSV(r)
	if err != nil {
		return err
	}
	x := Export{SchemaVersion: SchemaVersion, CortexID: cortexID, Count: len(entries), Entries: entries}
	if len(entries) > 0 {
		x.SchemaVersion = entries[0].SchemaVersion
		x.FirstCortexSeq = entries[0].CortexSeq
		x.LastCortexSeq = entries[len(entries)-1].CortexSeq
	}
	return VerifyExport(x, chainID, signerAddress)
}

func (s *Store) ExportJSON(cortexID string) (Export, error) {
	if err := validID("cortex_id", cortexID); err != nil {
		return Export{}, err
	}
	entries := s.forCortex(cortexID)
	x := Export{SchemaVersion: SchemaVersion, CortexID: cortexID, Count: len(entries), Entries: entries}
	if len(entries) > 0 {
		x.FirstCortexSeq = entries[0].CortexSeq
		x.LastCortexSeq = entries[len(entries)-1].CortexSeq
	}
	return x, nil
}

// VerifyExport checks a JSON export of one Cortex's whole feed: the schema version,
// every line by VerifyEntry, the Cortex's own chain from its line 1 with no gap,
// and that the summary (count, first and last cortex sequence) matches the lines.
func VerifyExport(x Export, chainID, signerAddress string) error {
	if chainID == "" || signerAddress == "" {
		return fmt.Errorf("%w: chain ID and signer address are required", ErrInvalid)
	}
	if x.SchemaVersion > SchemaVersion {
		return fmt.Errorf("%w: export is schema version %d, this reader knows up to %d", ErrUnsupported, x.SchemaVersion, SchemaVersion)
	}
	if x.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: export has unknown schema version %d", ErrVerify, x.SchemaVersion)
	}
	if err := validID("cortex_id", x.CortexID); err != nil {
		return fmt.Errorf("%w: export cortex_id: %v", ErrVerify, err)
	}
	if x.Count != len(x.Entries) {
		return fmt.Errorf("%w: export says %d lines and holds %d", ErrVerify, x.Count, len(x.Entries))
	}
	if len(x.Entries) == 0 {
		if x.FirstCortexSeq != 0 || x.LastCortexSeq != 0 {
			return fmt.Errorf("%w: empty export names a line range", ErrVerify)
		}
		return nil
	}
	if x.Entries[0].CortexSeq != 1 {
		return fmt.Errorf("%w: export does not start at the Cortex's line 1", ErrVerify)
	}
	if err := VerifyCortexChain(x.Entries, x.CortexID, chainID, signerAddress); err != nil {
		return err
	}
	if x.FirstCortexSeq != x.Entries[0].CortexSeq || x.LastCortexSeq != x.Entries[len(x.Entries)-1].CortexSeq {
		return fmt.Errorf("%w: export line range does not match its lines", ErrVerify)
	}
	return nil
}
