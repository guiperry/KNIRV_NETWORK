// Package releasefeed is the F3 release feed (artificial_identity_pivot.md §15.0 F3):
// one append-only, signed line for every release of anything from a Cortex (a child
// key, a record, a skill call).
//
// Each line is signed with the KNIRV SDK canonical message envelope. The signed
// payload carries the line's sequence number and the hash of the line before it, so
// an edited, removed or reordered line fails checking. Lines are verified at the time
// they were issued, so an old line stays verifiable after its envelope window closes.
//
// The store keeps the feed in memory and, when given a path, in a JSON-lines file
// that is synced to disk on every append.
package releasefeed

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

const (
	// SigningDomain is the reserved Cortex signing domain (signing.CortexDomain).
	SigningDomain = "knirv.cortex"
	// PurposeEntry signs one feed line.
	PurposeEntry = "release-feed-entry"
	// PurposeExport signs the manifest of a signed-JSON export.
	PurposeExport = "release-feed-export"

	// envelopeWindowSeconds is the validity window written into each envelope. Feed
	// lines are checked at their own issue time, so the window only has to be valid.
	envelopeWindowSeconds = 300

	// DefaultPageSize and MaxPageSize bound one page of List.
	DefaultPageSize = 50
	MaxPageSize     = 200

	maxIDLength     = 256
	maxAmountDigits = 78
)

// Kind says what was released.
type Kind string

const (
	KindChildKey  Kind = "child-key"
	KindRecord    Kind = "record"
	KindSkillCall Kind = "skill-call"
)

// ErrInvalid marks a release, cursor or option that fails validation.
var ErrInvalid = errors.New("releasefeed: invalid input")

// ErrVerify marks a feed line or export that fails checking.
var ErrVerify = errors.New("releasefeed: verification failed")

// Release is what a caller reports. The store adds the sequence, time and signature.
type Release struct {
	CortexID   string
	GrantID    string
	StemID     string
	Kind       Kind
	ResourceID string // resource pointer or record ID
	AmountNRN  string // whole-number decimal string; empty when no NRN moved
}

// Entry is one line of the feed.
type Entry struct {
	Seq        uint64                     `json:"seq"`
	PrevHash   string                     `json:"prev_hash"`
	CortexID   string                     `json:"cortex_id"`
	GrantID    string                     `json:"grant_id"`
	StemID     string                     `json:"stem_id"`
	Kind       Kind                       `json:"kind"`
	ResourceID string                     `json:"resource_id"`
	AmountNRN  string                     `json:"amount_nrn"`
	TimeUnix   int64                      `json:"time_unix"`
	Signed     knirvsigning.SignedMessage `json:"signed"`
}

// entryPayload is the signed content of a line. Field order is the wire order.
type entryPayload struct {
	Seq        uint64 `json:"seq"`
	PrevHash   string `json:"prev_hash"`
	CortexID   string `json:"cortex_id"`
	GrantID    string `json:"grant_id"`
	StemID     string `json:"stem_id"`
	Kind       Kind   `json:"kind"`
	ResourceID string `json:"resource_id"`
	AmountNRN  string `json:"amount_nrn"`
	TimeUnix   int64  `json:"time_unix"`
}

func (e Entry) payload() ([]byte, error) {
	return json.Marshal(entryPayload{
		Seq: e.Seq, PrevHash: e.PrevHash, CortexID: e.CortexID, GrantID: e.GrantID,
		StemID: e.StemID, Kind: e.Kind, ResourceID: e.ResourceID, AmountNRN: e.AmountNRN,
		TimeUnix: e.TimeUnix,
	})
}

func entryNonce(seq uint64) string { return "release-feed:" + strconv.FormatUint(seq, 10) }

// EntryHash is the hex SHA-256 of a line's signed envelope and signature. The next
// line carries it as PrevHash.
func EntryHash(e Entry) string {
	h := sha256.New()
	h.Write(e.Signed.Envelope)
	h.Write(e.Signed.Signature)
	return hex.EncodeToString(h.Sum(nil))
}

// Signer signs a canonical message envelope. KeySigner is the usual one; a remote
// signer can be passed instead so the private key stays outside this process.
type Signer func(knirvsigning.MessageEnvelope) (knirvsigning.SignedMessage, error)

// KeySigner signs with a 32-byte secp256k1 private key through the SDK.
func KeySigner(privateKey []byte) Signer {
	return func(envelope knirvsigning.MessageEnvelope) (knirvsigning.SignedMessage, error) {
		return knirvsigning.SignMessage(privateKey, envelope)
	}
}

func validID(name, value string) error {
	if value == "" || len(value) > maxIDLength {
		return fmt.Errorf("%w: %s must be 1 to %d characters", ErrInvalid, name, maxIDLength)
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		alnum := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if i == 0 && !alnum {
			return fmt.Errorf("%w: %s must start with a letter or digit", ErrInvalid, name)
		}
		if c < 0x21 || c > 0x7e {
			return fmt.Errorf("%w: %s must be printable ASCII without spaces", ErrInvalid, name)
		}
	}
	return nil
}

func validAmount(value string) error {
	if value == "" {
		return nil
	}
	if len(value) > maxAmountDigits || (len(value) > 1 && value[0] == '0') {
		return fmt.Errorf("%w: amount_nrn must be a whole number without leading zeros", ErrInvalid)
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return fmt.Errorf("%w: amount_nrn must be a whole number", ErrInvalid)
		}
	}
	return nil
}

func (r Release) validate() error {
	if err := validID("cortex_id", r.CortexID); err != nil {
		return err
	}
	if err := validID("grant_id", r.GrantID); err != nil {
		return err
	}
	if err := validID("stem_id", r.StemID); err != nil {
		return err
	}
	if err := validID("resource_id", r.ResourceID); err != nil {
		return err
	}
	switch r.Kind {
	case KindChildKey, KindRecord, KindSkillCall:
	default:
		return fmt.Errorf("%w: unknown kind %q", ErrInvalid, r.Kind)
	}
	return validAmount(r.AmountNRN)
}

// VerifyEntry checks one line: the SDK signature over the line's own fields, the
// pinned signer, the sequence in the envelope nonce and the issue time. It does not
// check the line's place in the chain; VerifyChain does.
func VerifyEntry(e Entry, chainID, signerAddress string) error {
	if chainID == "" || signerAddress == "" {
		return fmt.Errorf("%w: chain ID and signer address are required", ErrInvalid)
	}
	if e.Signed.Address != signerAddress {
		return fmt.Errorf("%w: line %d is not signed by the feed signer", ErrVerify, e.Seq)
	}
	parsed, err := knirvsigning.ParseMessageEnvelope(e.Signed.Envelope)
	if err != nil {
		return fmt.Errorf("%w: line %d envelope: %v", ErrVerify, e.Seq, err)
	}
	payload, err := e.payload()
	if err != nil {
		return fmt.Errorf("%w: line %d payload: %v", ErrVerify, e.Seq, err)
	}
	issuedAt := time.Unix(parsed.IssuedAtUnix, 0)
	if err := knirvsigning.VerifyMessagePayload(e.Signed, SigningDomain, PurposeEntry, chainID, payload, issuedAt); err != nil {
		return fmt.Errorf("%w: line %d: %v", ErrVerify, e.Seq, err)
	}
	if parsed.Nonce != entryNonce(e.Seq) {
		return fmt.Errorf("%w: line %d envelope nonce does not match its sequence", ErrVerify, e.Seq)
	}
	if parsed.IssuedAtUnix != e.TimeUnix {
		return fmt.Errorf("%w: line %d time does not match its envelope", ErrVerify, e.Seq)
	}
	return nil
}

// VerifyChain checks a run of consecutive lines: every line by VerifyEntry, sequence
// numbers rising by one, and each PrevHash equal to the hash of the line before it.
// A run that starts at sequence 1 must have an empty PrevHash on its first line.
func VerifyChain(entries []Entry, chainID, signerAddress string) error {
	for i, e := range entries {
		if err := VerifyEntry(e, chainID, signerAddress); err != nil {
			return err
		}
		if e.Seq == 0 {
			return fmt.Errorf("%w: sequence 0 is not a feed line", ErrVerify)
		}
		if e.Seq == 1 && e.PrevHash != "" {
			return fmt.Errorf("%w: line 1 must not name a previous line", ErrVerify)
		}
		if i == 0 {
			continue
		}
		prev := entries[i-1]
		if e.Seq != prev.Seq+1 {
			return fmt.Errorf("%w: line %d follows line %d", ErrVerify, e.Seq, prev.Seq)
		}
		if e.PrevHash != EntryHash(prev) {
			return fmt.Errorf("%w: line %d does not link to line %d", ErrVerify, e.Seq, prev.Seq)
		}
	}
	return nil
}

// Options configures a Store.
type Options struct {
	// Path is the JSON-lines file. Empty keeps the feed in memory only.
	Path string
	// ChainID is the envelope chain ID every line is signed and checked against.
	ChainID string
	// SignerAddress is the pinned address of the feed signer. Lines signed by any
	// other key are refused, on load and on append.
	SignerAddress string
	// Signer signs new lines. Nil opens the feed read-only.
	Signer Signer
	// Now is the clock. Nil uses time.Now.
	Now func() time.Time
}

// Store is the append-only feed.
type Store struct {
	mu      sync.RWMutex
	opts    Options
	entries []Entry
	file    *os.File
	failed  error
}

// Open loads the feed and checks the whole chain. A file that does not verify, or
// whose last line is cut short, is refused: the feed is never silently repaired.
func Open(opts Options) (*Store, error) {
	if opts.ChainID == "" || opts.SignerAddress == "" {
		return nil, fmt.Errorf("%w: chain ID and signer address are required", ErrInvalid)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	s := &Store{opts: opts}
	if opts.Path == "" {
		return s, nil
	}
	f, err := os.OpenFile(opts.Path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("releasefeed: open %s: %w", opts.Path, err)
	}
	entries, err := readEntries(f)
	if err == nil && len(entries) > 0 && entries[0].Seq != 1 {
		err = fmt.Errorf("%w: feed file does not start at line 1", ErrVerify)
	}
	if err == nil {
		err = VerifyChain(entries, opts.ChainID, opts.SignerAddress)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	s.entries = entries
	s.file = f
	return s, nil
}

func readEntries(r io.Reader) ([]Entry, error) {
	var entries []Entry
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if err == io.EOF {
			if len(line) != 0 {
				return nil, fmt.Errorf("%w: feed file ends in a partial line", ErrVerify)
			}
			return entries, nil
		}
		if err != nil {
			return nil, fmt.Errorf("releasefeed: read feed: %w", err)
		}
		var e Entry
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil {
			return nil, fmt.Errorf("%w: feed line %d: %v", ErrVerify, len(entries)+1, err)
		}
		entries = append(entries, e)
	}
}

// Close closes the feed file.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	if s.failed == nil {
		s.failed = errors.New("releasefeed: store is closed")
	}
	return err
}

// Append signs a release and adds it as the next line. The line is on disk and
// synced before Append returns. After a write error the store refuses further
// appends, because the file may hold a partial line.
func (s *Store) Append(r Release) (Entry, error) {
	if err := r.validate(); err != nil {
		return Entry{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed != nil {
		return Entry{}, s.failed
	}
	if s.opts.Signer == nil {
		return Entry{}, errors.New("releasefeed: feed is read-only (no signer)")
	}
	e := Entry{
		Seq: uint64(len(s.entries)) + 1, CortexID: r.CortexID, GrantID: r.GrantID, StemID: r.StemID,
		Kind: r.Kind, ResourceID: r.ResourceID, AmountNRN: r.AmountNRN, TimeUnix: s.opts.Now().Unix(),
	}
	if n := len(s.entries); n > 0 {
		e.PrevHash = EntryHash(s.entries[n-1])
	}
	payload, err := e.payload()
	if err != nil {
		return Entry{}, err
	}
	signed, err := s.opts.Signer(knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        SigningDomain,
		Purpose:       PurposeEntry,
		ChainID:       s.opts.ChainID,
		Nonce:         entryNonce(e.Seq),
		IssuedAtUnix:  e.TimeUnix,
		ExpiresAtUnix: e.TimeUnix + envelopeWindowSeconds,
		Payload:       payload,
	})
	if err != nil {
		return Entry{}, fmt.Errorf("releasefeed: sign line %d: %w", e.Seq, err)
	}
	e.Signed = signed
	// Check the new line exactly as a reader will. This catches a signer whose
	// address is not the pinned one before anything is written.
	if err := VerifyEntry(e, s.opts.ChainID, s.opts.SignerAddress); err != nil {
		return Entry{}, err
	}
	if s.file != nil {
		line, err := json.Marshal(e)
		if err != nil {
			return Entry{}, err
		}
		line = append(line, '\n')
		if _, err := s.file.Write(line); err != nil {
			s.failed = fmt.Errorf("releasefeed: write line %d: %w", e.Seq, err)
			return Entry{}, s.failed
		}
		if err := s.file.Sync(); err != nil {
			s.failed = fmt.Errorf("releasefeed: sync line %d: %w", e.Seq, err)
			return Entry{}, s.failed
		}
	}
	s.entries = append(s.entries, e)
	return e, nil
}

// Page is one page of a Cortex's feed. NextCursor is 0 when there is no later line.
type Page struct {
	Entries    []Entry `json:"entries"`
	NextCursor uint64  `json:"next_cursor"`
}

// List returns the lines of one Cortex with a sequence above after, oldest first.
// The cursor is a sequence number, and the feed only grows, so a page fetched again
// with the same cursor starts with the same lines.
func (s *Store) List(cortexID string, after uint64, limit int) (Page, error) {
	if err := validID("cortex_id", cortexID); err != nil {
		return Page{}, err
	}
	if limit <= 0 {
		limit = DefaultPageSize
	}
	if limit > MaxPageSize {
		limit = MaxPageSize
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	page := Page{Entries: []Entry{}}
	// Sequence n is at index n-1, so the scan can start right after the cursor.
	start := after
	if start > uint64(len(s.entries)) {
		start = uint64(len(s.entries))
	}
	for _, e := range s.entries[start:] {
		if e.CortexID != cortexID {
			continue
		}
		if len(page.Entries) == limit {
			page.NextCursor = page.Entries[limit-1].Seq
			break
		}
		page.Entries = append(page.Entries, e)
	}
	return page, nil
}

// Len is the number of lines in the feed, across every Cortex.
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.entries)
}

// forCortex returns every line of one Cortex, oldest first.
func (s *Store) forCortex(cortexID string) []Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []Entry{}
	for _, e := range s.entries {
		if e.CortexID == cortexID {
			out = append(out, e)
		}
	}
	return out
}
