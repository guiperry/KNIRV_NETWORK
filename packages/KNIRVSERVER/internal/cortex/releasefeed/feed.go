// Package releasefeed is the F3 release feed (artificial_identity_pivot.md §15.0 F3):
// one append-only, signed line for every release of anything from a Cortex (a child
// key, a record, a skill call, a paid-call split, a publisher earning, a patch, a
// gold admission).
//
// Each line is signed with the KNIRV SDK canonical message envelope. The signed
// payload carries the line's schema version, its place in the whole feed (sequence
// and the hash of the line before it) and its place in its own Cortex's feed
// (cortex sequence and the hash of that Cortex's line before it). An edited, removed
// or reordered line fails checking, and one Cortex's lines can be checked for gaps
// without the other Cortexes' lines. Lines are verified at the time they were
// issued, so an old line stays verifiable after its envelope window closes.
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

	// SchemaVersion is the line format this package writes and the newest it reads.
	// A line with a newer version is reported as ErrUnsupported, never as verified.
	SchemaVersion uint32 = 2

	// envelopeWindowSeconds is the validity window written into each envelope. Feed
	// lines are checked at their own issue time, so the window only has to be valid.
	envelopeWindowSeconds = 300

	// DefaultPageSize and MaxPageSize bound one page of List.
	DefaultPageSize = 50
	MaxPageSize     = 200

	maxIDLength     = 256
	maxAmountDigits = 78
)

// Kind says what was released. The set is closed for each schema version: adding a
// kind means a new schema version and a new row in kindRules.
type Kind string

const (
	KindChildKey         Kind = "child-key"
	KindRecord           Kind = "record"
	KindSkillCall        Kind = "skill-call"
	KindPaidCallSplit    Kind = "paid-call-split"
	KindPublisherEarning Kind = "publisher-earning"
	KindPatchProposed    Kind = "patch-proposed"
	KindPatchApplied     Kind = "patch-applied"
	KindGoldAdmission    Kind = "gold-admission"
)

// idRule says whether an ID field must be set, must be empty, or may be either.
type idRule int

const (
	idRequired idRule = iota
	idEmpty
	idOptional
)

// kindRule is the per-kind contract for the fields that depend on the kind.
// cortex_id, resource_id and ref_id are required for every kind; connection_id is
// optional for every kind.
type kindRule struct {
	grant, stem idRule
	amount      bool // amount_nrn may be set
}

// kindRules is the kind registry for schema version 2.
var kindRules = map[Kind]kindRule{
	KindChildKey:         {grant: idRequired, stem: idRequired},
	KindRecord:           {grant: idRequired, stem: idRequired},
	KindSkillCall:        {grant: idRequired, stem: idRequired, amount: true},
	KindPaidCallSplit:    {grant: idRequired, stem: idRequired, amount: true},
	KindPublisherEarning: {grant: idEmpty, stem: idRequired, amount: true},
	KindPatchProposed:    {grant: idOptional, stem: idRequired},
	KindPatchApplied:     {grant: idOptional, stem: idOptional},
	// OQ-14 A (owner 2026-12-11): a gold-admission line names the Stem that learned the
	// episode (learning is per (Stem, Cortex), OQ-4). It has no grant.
	KindGoldAdmission: {grant: idEmpty, stem: idRequired},
}

// ErrInvalid marks a release, cursor or option that fails validation.
var ErrInvalid = errors.New("releasefeed: invalid input")

// ErrVerify marks a feed line or export that fails checking.
var ErrVerify = errors.New("releasefeed: verification failed")

// ErrUnsupported marks a line or export written in a newer schema version than this
// package reads. It is not a sign of tampering, and such a line is never verified.
var ErrUnsupported = errors.New("releasefeed: unsupported schema version")

// ErrDuplicateRef marks a release whose (cortex, kind, ref) is already in the feed.
// A retried release must use FindRef and not append a second line.
var ErrDuplicateRef = errors.New("releasefeed: release already recorded")

// Release is what a caller reports. The store adds the sequences, hashes, time and
// signature.
type Release struct {
	CortexID     string
	GrantID      string
	StemID       string
	ConnectionID string // optional
	Kind         Kind
	ResourceID   string // resource pointer, record ID, patch ID or episode ID
	RefID        string // the caller's ID for this release (request, ticket, derivation…)
	AmountNRN    string // whole-number decimal string; empty when no NRN moved
}

// Entry is one line of the feed.
type Entry struct {
	SchemaVersion  uint32                     `json:"schema_version"`
	Seq            uint64                     `json:"seq"`
	PrevHash       string                     `json:"prev_hash"`
	CortexSeq      uint64                     `json:"cortex_seq"`
	CortexPrevHash string                     `json:"cortex_prev_hash"`
	CortexID       string                     `json:"cortex_id"`
	GrantID        string                     `json:"grant_id"`
	StemID         string                     `json:"stem_id"`
	ConnectionID   string                     `json:"connection_id"`
	Kind           Kind                       `json:"kind"`
	ResourceID     string                     `json:"resource_id"`
	RefID          string                     `json:"ref_id"`
	AmountNRN      string                     `json:"amount_nrn"`
	TimeUnix       int64                      `json:"time_unix"`
	Signed         knirvsigning.SignedMessage `json:"signed"`
}

// entryPayload is the signed content of a line. Field order is the wire order, and
// every field of Entry except Signed is in it.
type entryPayload struct {
	SchemaVersion  uint32 `json:"schema_version"`
	Seq            uint64 `json:"seq"`
	PrevHash       string `json:"prev_hash"`
	CortexSeq      uint64 `json:"cortex_seq"`
	CortexPrevHash string `json:"cortex_prev_hash"`
	CortexID       string `json:"cortex_id"`
	GrantID        string `json:"grant_id"`
	StemID         string `json:"stem_id"`
	ConnectionID   string `json:"connection_id"`
	Kind           Kind   `json:"kind"`
	ResourceID     string `json:"resource_id"`
	RefID          string `json:"ref_id"`
	AmountNRN      string `json:"amount_nrn"`
	TimeUnix       int64  `json:"time_unix"`
}

func (e Entry) payload() ([]byte, error) {
	return json.Marshal(entryPayload{
		SchemaVersion: e.SchemaVersion, Seq: e.Seq, PrevHash: e.PrevHash,
		CortexSeq: e.CortexSeq, CortexPrevHash: e.CortexPrevHash,
		CortexID: e.CortexID, GrantID: e.GrantID, StemID: e.StemID, ConnectionID: e.ConnectionID,
		Kind: e.Kind, ResourceID: e.ResourceID, RefID: e.RefID, AmountNRN: e.AmountNRN,
		TimeUnix: e.TimeUnix,
	})
}

func (e Entry) release() Release {
	return Release{
		CortexID: e.CortexID, GrantID: e.GrantID, StemID: e.StemID, ConnectionID: e.ConnectionID,
		Kind: e.Kind, ResourceID: e.ResourceID, RefID: e.RefID, AmountNRN: e.AmountNRN,
	}
}

func entryNonce(seq uint64) string { return "release-feed:" + strconv.FormatUint(seq, 10) }

// EntryHash is the hex SHA-256 of a line's signed envelope and signature. The next
// line carries it as PrevHash, and the next line of the same Cortex as CortexPrevHash.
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

func checkID(name, value string, rule idRule) error {
	switch rule {
	case idEmpty:
		if value != "" {
			return fmt.Errorf("%w: %s must be empty for this kind", ErrInvalid, name)
		}
		return nil
	case idOptional:
		if value == "" {
			return nil
		}
	}
	return validID(name, value)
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

// validate checks a release against the kind registry. Every rule here is applied
// again when a line is verified, so a line that breaks the contract never verifies.
func (r Release) validate() error {
	rule, ok := kindRules[r.Kind]
	if !ok {
		return fmt.Errorf("%w: unknown kind %q", ErrInvalid, r.Kind)
	}
	if err := validID("cortex_id", r.CortexID); err != nil {
		return err
	}
	if err := checkID("grant_id", r.GrantID, rule.grant); err != nil {
		return err
	}
	if err := checkID("stem_id", r.StemID, rule.stem); err != nil {
		return err
	}
	if err := checkID("connection_id", r.ConnectionID, idOptional); err != nil {
		return err
	}
	if err := validID("resource_id", r.ResourceID); err != nil {
		return err
	}
	if err := validID("ref_id", r.RefID); err != nil {
		return err
	}
	if r.AmountNRN != "" && !rule.amount {
		return fmt.Errorf("%w: kind %q carries no amount", ErrInvalid, r.Kind)
	}
	return validAmount(r.AmountNRN)
}

// checkVersion sorts a line's schema version: newer than this package is
// ErrUnsupported; anything else but SchemaVersion is ErrVerify.
func checkVersion(v uint32, seq uint64) error {
	if v > SchemaVersion {
		return fmt.Errorf("%w: line %d is schema version %d, this reader knows up to %d", ErrUnsupported, seq, v, SchemaVersion)
	}
	if v != SchemaVersion {
		return fmt.Errorf("%w: line %d has unknown schema version %d", ErrVerify, seq, v)
	}
	return nil
}

// VerifyEntry checks one line: the schema version, the kind contract, the SDK
// signature over the line's own fields, the pinned signer, the sequence in the
// envelope nonce and the issue time. It does not check the line's place in the
// feed; VerifyChain and VerifyCortexChain do.
func VerifyEntry(e Entry, chainID, signerAddress string) error {
	if chainID == "" || signerAddress == "" {
		return fmt.Errorf("%w: chain ID and signer address are required", ErrInvalid)
	}
	if err := checkVersion(e.SchemaVersion, e.Seq); err != nil {
		return err
	}
	if err := e.release().validate(); err != nil {
		return fmt.Errorf("%w: line %d breaks the kind contract: %v", ErrVerify, e.Seq, err)
	}
	if e.Seq == 0 || e.CortexSeq == 0 {
		return fmt.Errorf("%w: line %d has a zero sequence", ErrVerify, e.Seq)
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

// cortexLink is the last line of one Cortex seen so far.
type cortexLink struct {
	seq  uint64
	hash string
}

// linkCortex checks that e follows last in its Cortex's own chain. With no last
// line, e must be that Cortex's first line only when fromStart is set.
func linkCortex(e Entry, last cortexLink, seen, fromStart bool) error {
	if !seen {
		if fromStart && e.CortexSeq != 1 {
			return fmt.Errorf("%w: line %d is %s's line %d but its first line is missing", ErrVerify, e.Seq, e.CortexID, e.CortexSeq)
		}
		if e.CortexSeq == 1 && e.CortexPrevHash != "" {
			return fmt.Errorf("%w: line %d is %s's first line but names a previous line", ErrVerify, e.Seq, e.CortexID)
		}
		return nil
	}
	if e.CortexSeq != last.seq+1 {
		return fmt.Errorf("%w: %s line %d follows its line %d", ErrVerify, e.CortexID, e.CortexSeq, last.seq)
	}
	if e.CortexPrevHash != last.hash {
		return fmt.Errorf("%w: %s line %d does not link to its line %d", ErrVerify, e.CortexID, e.CortexSeq, last.seq)
	}
	return nil
}

// VerifyChain checks a run of consecutive lines of the whole feed: every line by
// VerifyEntry, sequence numbers rising by one, each PrevHash equal to the hash of
// the line before it, and each Cortex's own chain within the run. A run that starts
// at sequence 1 must have an empty PrevHash on its first line, and every Cortex in
// it must start at its line 1.
func VerifyChain(entries []Entry, chainID, signerAddress string) error {
	fromStart := len(entries) > 0 && entries[0].Seq == 1
	cortexes := map[string]cortexLink{}
	for i, e := range entries {
		if err := VerifyEntry(e, chainID, signerAddress); err != nil {
			return err
		}
		if e.Seq == 1 && e.PrevHash != "" {
			return fmt.Errorf("%w: line 1 must not name a previous line", ErrVerify)
		}
		if i > 0 {
			prev := entries[i-1]
			if e.Seq != prev.Seq+1 {
				return fmt.Errorf("%w: line %d follows line %d", ErrVerify, e.Seq, prev.Seq)
			}
			if e.PrevHash != EntryHash(prev) {
				return fmt.Errorf("%w: line %d does not link to line %d", ErrVerify, e.Seq, prev.Seq)
			}
		}
		last, seen := cortexes[e.CortexID]
		if err := linkCortex(e, last, seen, fromStart); err != nil {
			return err
		}
		cortexes[e.CortexID] = cortexLink{seq: e.CortexSeq, hash: EntryHash(e)}
	}
	return nil
}

// VerifyCortexChain checks a run of consecutive lines of ONE Cortex's feed, as a page
// or an export carries them: every line by VerifyEntry and of cortexID, the global
// sequence rising, the cortex sequence rising by one, and each CortexPrevHash equal
// to the hash of the line before it. When the run starts at the Cortex's line 1 that
// line must name no previous line. A run that does not start at line 1 is checked
// from its first line on.
func VerifyCortexChain(entries []Entry, cortexID, chainID, signerAddress string) error {
	var last cortexLink
	for i, e := range entries {
		if err := VerifyEntry(e, chainID, signerAddress); err != nil {
			return err
		}
		if e.CortexID != cortexID {
			return fmt.Errorf("%w: line %d belongs to another Cortex", ErrVerify, e.Seq)
		}
		if i > 0 && e.Seq <= entries[i-1].Seq {
			return fmt.Errorf("%w: line %d is out of order", ErrVerify, e.Seq)
		}
		if err := linkCortex(e, last, i > 0, false); err != nil {
			return err
		}
		last = cortexLink{seq: e.CortexSeq, hash: EntryHash(e)}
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
	// Signer signs new lines. Nil opens the feed read-only. Reads never sign.
	Signer Signer
	// Now is the clock. Nil uses time.Now.
	Now func() time.Time
}

// refKey names one release for FindRef and the duplicate check.
type refKey struct {
	cortex string
	kind   Kind
	ref    string
}

// Store is the append-only feed.
type Store struct {
	mu       sync.RWMutex
	opts     Options
	entries  []Entry
	cortexes map[string]cortexLink
	refs     map[refKey]int // index into entries
	file     *os.File
	failed   error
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
	s := &Store{opts: opts, cortexes: map[string]cortexLink{}, refs: map[refKey]int{}}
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
	if err == nil {
		err = s.index(entries)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	s.entries = entries
	s.file = f
	return s, nil
}

// index fills the per-Cortex links and the ref index from verified lines.
func (s *Store) index(entries []Entry) error {
	for i, e := range entries {
		k := refKey{cortex: e.CortexID, kind: e.Kind, ref: e.RefID}
		if _, dup := s.refs[k]; dup {
			return fmt.Errorf("%w: line %d repeats %s %s %s", ErrVerify, e.Seq, e.CortexID, e.Kind, e.RefID)
		}
		s.refs[k] = i
		s.cortexes[e.CortexID] = cortexLink{seq: e.CortexSeq, hash: EntryHash(e)}
	}
	return nil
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
// synced before Append returns. A release whose (cortex, kind, ref) is already in
// the feed is refused with ErrDuplicateRef. After a write error the store refuses
// further appends, because the file may hold a partial line.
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
	key := refKey{cortex: r.CortexID, kind: r.Kind, ref: r.RefID}
	if _, dup := s.refs[key]; dup {
		return Entry{}, fmt.Errorf("%w: %s %s %s", ErrDuplicateRef, r.CortexID, r.Kind, r.RefID)
	}
	last := s.cortexes[r.CortexID]
	e := Entry{
		SchemaVersion: SchemaVersion, Seq: uint64(len(s.entries)) + 1,
		CortexSeq: last.seq + 1, CortexPrevHash: last.hash,
		CortexID: r.CortexID, GrantID: r.GrantID, StemID: r.StemID, ConnectionID: r.ConnectionID,
		Kind: r.Kind, ResourceID: r.ResourceID, RefID: r.RefID, AmountNRN: r.AmountNRN,
		TimeUnix: s.opts.Now().Unix(),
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
	s.refs[key] = len(s.entries) - 1
	s.cortexes[e.CortexID] = cortexLink{seq: e.CortexSeq, hash: EntryHash(e)}
	return e, nil
}

// FindRef returns the line recorded for (cortexID, kind, refID), if any. A caller
// that retries a release uses it to return the line already written.
func (s *Store) FindRef(cortexID string, kind Kind, refID string) (Entry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	i, ok := s.refs[refKey{cortex: cortexID, kind: kind, ref: refID}]
	if !ok {
		return Entry{}, false
	}
	return s.entries[i], true
}

// Page is one page of a Cortex's feed. NextCursor is 0 when there is no later line.
// A reader checks that pages join: the first line's cortex_seq of a page is one more
// than the last line's cortex_seq of the page before.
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
