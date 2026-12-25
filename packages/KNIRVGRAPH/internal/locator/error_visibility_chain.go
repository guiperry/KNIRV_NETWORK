package locator

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/storage/storageerr"
)

// Visibility chain v2 (T-241 U1, design DESIGN_T241_VISIBILITY_t20.md §2, v2.2).
//
// The base row (graph:error_visibility:<id>, the creation entry) is never
// rewritten. Every later change is one immutable entry under
// graph:error_visibility:<id>:<seq as 8 hex digits>. Each entry names the hash
// of the entry before it (the first one names the hash of the base row) and
// carries the owner's signature over the v2 payload. The head row
// (graph:error_visibility_head:<id>) is only a cache: the chain decides.
//
// On reload every entry is checked: its position, its link, its own hash, the
// owner, the transition rules (public is permanent, a publish carries the ack),
// the owner's signature, and its signed issue time against the entry before it
// (T-353: issue times are non-decreasing, so an append cannot be backdated).
// Any failure makes the node read private (fail closed); it never falls back to
// an older, wider state.

const (
	// errorVisibilityHeadKeyPrefix is where the head cache is written.
	errorVisibilityHeadKeyPrefix = "graph:error_visibility_head:"
	// errorVisibilityEntryDomain separates entry hashes from other sha256 uses.
	errorVisibilityEntryDomain = "knirv.error-visibility-entry.v2"
	// errorVisibilityBaseDomain separates the base-row hash.
	errorVisibilityBaseDomain = "knirv.error-visibility-base.v1"
	// maxVisibilityChainEntries caps a reload. Under OQ-23 = A a chain holds at
	// most one entry (private to public); more is never valid.
	maxVisibilityChainEntries = 8
)

// visibilityChainLogf reports a chain that fails closed. Tests replace it.
var visibilityChainLogf = log.Printf

// visibilityEntryV2 is one stored change after the base row.
type visibilityEntryV2 struct {
	Seq       int        `json:"seq"`
	From      Visibility `json:"from"`
	To        Visibility `json:"to"`
	Signer    string     `json:"signer"`
	PrevHash  string     `json:"prev_hash"`
	Ack       string     `json:"ack"`
	At        int64      `json:"at"`
	Signature string     `json:"signature"`
	EntryHash string     `json:"entry_hash"`
}

// visibilityEntryBody is what an entry hash covers: every field but the hash,
// the signature included, behind a domain tag. Field order is fixed.
type visibilityEntryBody struct {
	Domain    string     `json:"domain"`
	NodeID    string     `json:"node_id"`
	Seq       int        `json:"seq"`
	From      Visibility `json:"from"`
	To        Visibility `json:"to"`
	Signer    string     `json:"signer"`
	PrevHash  string     `json:"prev_hash"`
	Ack       string     `json:"ack"`
	At        int64      `json:"at"`
	Signature string     `json:"signature"`
}

// visibilityHead is the cached tip of a chain.
type visibilityHead struct {
	Seq       int    `json:"seq"`
	EntryHash string `json:"entry_hash"`
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// entryHash returns the hash of e for node id.
func (e visibilityEntryV2) entryHash(nodeID string) (string, error) {
	raw, err := json.Marshal(visibilityEntryBody{
		Domain: errorVisibilityEntryDomain, NodeID: nodeID, Seq: e.Seq, From: e.From, To: e.To,
		Signer: e.Signer, PrevHash: e.PrevHash, Ack: e.Ack, At: e.At, Signature: e.Signature,
	})
	if err != nil {
		return "", err
	}
	return sha256HexBytes(raw), nil
}

// baseHash is the hash of the base row, the link of the first v2 entry. It
// covers the whole v1 history, so the base cannot be rewritten or truncated
// under a v2 entry without breaking the chain (design §2.7).
func (r *ErrorVisibilityRecord) baseHash() string {
	raw, err := json.Marshal(struct {
		Domain string `json:"domain"`
		ErrorVisibilityRecord
	}{Domain: errorVisibilityBaseDomain, ErrorVisibilityRecord: ErrorVisibilityRecord{
		ErrorNodeID: r.ErrorNodeID, OwnerCortexID: r.OwnerCortexID, Changes: r.Changes,
	}})
	if err != nil {
		return ""
	}
	return sha256HexBytes(raw)
}

// tipHash is the hash the next change must name as prev_hash.
func (r *ErrorVisibilityRecord) tipHash() string {
	if n := len(r.entries); n > 0 {
		return r.entries[n-1].EntryHash
	}
	return r.baseHash()
}

func visibilityEntryKey(id string, seq int) string {
	return fmt.Sprintf("%s%s:%08x", errorVisibilityKeyPrefix, id, seq)
}

// newVisibilityEntryV2 builds the entry for an accepted change. Its hash is
// filled in by persistVisibilityEntryLocked, which knows the node id.
func newVisibilityEntryV2(req VisibilityChangeRequest, now time.Time) visibilityEntryV2 {
	return visibilityEntryV2{
		Seq: req.Seq, From: req.From, To: req.To, Signer: req.Signer,
		PrevHash: req.PrevHash, Ack: req.Ack, At: now.Unix(), Signature: req.Signature,
	}
}

// persistVisibilityEntryLocked hashes e, writes it under its own key, then
// writes the head. With no store the entry lives in memory only. A failed
// entry write is returned (nothing changed). Once the entry is stored the
// change has happened: a failed head write is logged only, the next write
// repairs it. e is updated in place with its hash. Callers hold errorsMutex.
func (nrv *LocatorSystem) persistVisibilityEntryLocked(id string, e *visibilityEntryV2) error {
	h, err := e.entryHash(id)
	if err != nil {
		return err
	}
	e.EntryHash = h
	if nrv.errorStore == nil {
		return nil
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := nrv.errorStore.Put([]byte(visibilityEntryKey(id, e.Seq)), raw); err != nil {
		return err
	}
	head, err := json.Marshal(visibilityHead{Seq: e.Seq, EntryHash: h})
	if err == nil {
		err = nrv.errorStore.Put([]byte(errorVisibilityHeadKeyPrefix+id), head)
	}
	if err != nil {
		visibilityChainLogf("visibility head for %s not written (the chain is authoritative; repaired on the next write): %v", id, err)
	}
	return nil
}

// errChainBroken is a structural chain failure: cached as fail-closed.
type errChainBroken struct{ reason string }

func (e errChainBroken) Error() string { return e.reason }

func chainBroken(format string, args ...any) error {
	return errChainBroken{reason: fmt.Sprintf(format, args...)}
}

// loadVisibilityChainLocked reads and checks the v2 entries after rec's base
// row. A broken chain marks rec fail-closed (it reads private and refuses
// changes) and returns nil, so the marker is cached. A transient failure (a
// store read error, no history verifier, an unreachable signer source, or an
// owner key that is not registered now) is returned: the caller hides the node
// for this read and does not cache it.
// Callers hold errorsMutex.
func (nrv *LocatorSystem) loadVisibilityChainLocked(rec *ErrorVisibilityRecord) error {
	err := nrv.readVisibilityChainLocked(rec)
	var broken errChainBroken
	if errors.As(err, &broken) {
		rec.entries = nil
		rec.failClosed = true
		visibilityChainLogf("visibility chain: %s for error node %s; the node reads private", broken.reason, rec.ErrorNodeID)
		return nil
	}
	return err
}

func (nrv *LocatorSystem) readVisibilityChainLocked(rec *ErrorVisibilityRecord) error {
	id := rec.ErrorNodeID
	owner := rec.OwnerCortexID
	// The base row obeys the permanent rule too: a stored public-to-private
	// change can only come from tampering or a bug (design v2.2).
	for i, c := range rec.Changes {
		if i > 0 && rec.Changes[i-1].To == VisibilityPublic && c.To == VisibilityPrivate {
			return chainBroken("public→private entry at seq %d", c.Seq)
		}
		if c.From == VisibilityPublic && c.To == VisibilityPrivate {
			return chainBroken("public→private entry at seq %d", c.Seq)
		}
	}
	if nrv.errorStore == nil {
		return nil
	}
	cur := rec.Changes[len(rec.Changes)-1].To
	prev := rec.baseHash()
	// T-353: the last recorded change is the floor the first v2 entry must not
	// predate; each verified entry raises it.
	lastIssue := rec.Changes[len(rec.Changes)-1].At
	var entries []visibilityEntryV2
	for seq := len(rec.Changes); ; seq++ {
		raw, err := nrv.errorStore.Get([]byte(visibilityEntryKey(id, seq)))
		if errors.Is(err, storageerr.ErrNotFound) {
			break
		}
		if err != nil {
			return fmt.Errorf("read visibility entry %d for %s: %w", seq, id, err)
		}
		if len(entries) >= maxVisibilityChainEntries {
			return chainBroken("more than %d entries", maxVisibilityChainEntries)
		}
		var e visibilityEntryV2
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil {
			return chainBroken("entry %d does not decode", seq)
		}
		if e.Seq != seq {
			return chainBroken("entry %d names seq %d", seq, e.Seq)
		}
		if e.PrevHash != prev {
			return chainBroken("entry %d does not link to the previous entry", seq)
		}
		if h, err := e.entryHash(id); err != nil || h != e.EntryHash {
			return chainBroken("entry %d hash does not match", seq)
		}
		if owner == "" || e.Signer != owner {
			return chainBroken("entry %d is not signed by the owner", seq)
		}
		if e.From == VisibilityPublic && e.To == VisibilityPrivate {
			return chainBroken("public→private entry at seq %d", seq)
		}
		if e.To != VisibilityPrivate && e.To != VisibilityPublic {
			return chainBroken("entry %d has an invalid visibility", seq)
		}
		if e.From != cur || e.From == e.To {
			return chainBroken("entry %d does not follow the previous visibility", seq)
		}
		if e.To == VisibilityPublic && e.Ack != PublishAck {
			return chainBroken("entry %d publishes without the signed ack", seq)
		}
		if nrv.visibilityHistoryVerifier == nil {
			return fmt.Errorf("%w: no history verifier for entry %d of %s", ErrVisibilityVerifyUnavailable, seq, id)
		}
		payload, err := VisibilityChangePayload(id, e.Seq, e.From, e.To, e.Signer, e.PrevHash, e.Ack)
		if err != nil {
			return err
		}
		issuedAt, verr := nrv.visibilityHistoryVerifier(e.Signer, payload, e.Signature)
		if verr != nil {
			if errors.Is(verr, ErrVisibilityVerifyUnavailable) {
				return verr
			}
			if errors.Is(verr, ErrVisibilitySignerNotRegistered) {
				// Not tampering: the owner key is not registered now. Hide the
				// node for this read and retry on the next one (T304 V R1).
				visibilityChainLogf("visibility chain: owner key %s not registered for entry %d of error node %s; the node reads private for now", e.Signer, seq, id)
				return verr
			}
			return chainBroken("entry %d signature does not verify", seq)
		}
		if issuedAt > 0 && lastIssue > 0 && issuedAt < lastIssue {
			return chainBroken("entry %d is dated before the entry it follows", seq)
		}
		if issuedAt > 0 {
			lastIssue = issuedAt
		}
		entries = append(entries, e)
		prev = e.EntryHash
		cur = e.To
	}
	rec.entries = entries
	nrv.checkVisibilityHeadLocked(id, entries)
	return nil
}

// checkVisibilityHeadLocked logs a head cache that disagrees with the chain.
// The chain wins; the next write rewrites the head.
func (nrv *LocatorSystem) checkVisibilityHeadLocked(id string, entries []visibilityEntryV2) {
	raw, err := nrv.errorStore.Get([]byte(errorVisibilityHeadKeyPrefix + id))
	if errors.Is(err, storageerr.ErrNotFound) {
		if len(entries) > 0 {
			visibilityChainLogf("visibility head for %s is missing; the chain is used", id)
		}
		return
	}
	if err != nil {
		visibilityChainLogf("visibility head for %s not readable; the chain is used: %v", id, err)
		return
	}
	var h visibilityHead
	if json.Unmarshal(raw, &h) != nil || len(entries) == 0 || h.Seq != entries[len(entries)-1].Seq || h.EntryHash != entries[len(entries)-1].EntryHash {
		visibilityChainLogf("visibility head for %s disagrees with the chain; the chain is used", id)
	}
}

// VisibilityHistoryEntry is one change as the owner sees it.
type VisibilityHistoryEntry struct {
	Seq       int        `json:"seq"`
	From      Visibility `json:"from,omitempty"`
	To        Visibility `json:"to"`
	Signer    string     `json:"signer,omitempty"`
	Ack       string     `json:"ack,omitempty"`
	At        int64      `json:"at"`
	PrevHash  string     `json:"prev_hash,omitempty"`
	EntryHash string     `json:"entry_hash,omitempty"`
}

// VisibilityHistory is a node's visibility history for its owner, with what
// the next signed change must name (next_seq, tip_hash).
type VisibilityHistory struct {
	ErrorNodeID string                   `json:"error_node_id"`
	Owner       string                   `json:"owner"`
	Visibility  Visibility               `json:"visibility"`
	NextSeq     int                      `json:"next_seq"`
	TipHash     string                   `json:"tip_hash"`
	Changes     []VisibilityHistoryEntry `json:"changes"`
}

// ErrorNodeVisibilityHistory returns node id's history for owner. A missing
// node, a node with no owner and a node owned by someone else all return
// ErrErrorNodeNotFound, so a non-owner learns nothing. A broken chain returns
// ErrVisibilityChainBroken; a transient read failure is returned as is.
func (nrv *LocatorSystem) ErrorNodeVisibilityHistory(id, owner string) (VisibilityHistory, error) {
	nrv.errorsMutex.Lock()
	defer nrv.errorsMutex.Unlock()
	if _, ok := nrv.errorNodes[id]; !ok || owner == "" {
		return VisibilityHistory{}, ErrErrorNodeNotFound
	}
	rec, err := nrv.errorVisibilityLocked(id)
	if err != nil {
		return VisibilityHistory{}, err
	}
	if rec == nil || rec.OwnerCortexID == "" || rec.OwnerCortexID != owner {
		return VisibilityHistory{}, ErrErrorNodeNotFound
	}
	if rec.failClosed {
		return VisibilityHistory{}, ErrVisibilityChainBroken
	}
	out := VisibilityHistory{
		ErrorNodeID: id, Owner: owner, Visibility: rec.Current(),
		NextSeq: rec.nextSeq(), TipHash: rec.tipHash(),
	}
	for _, c := range rec.Changes {
		out.Changes = append(out.Changes, VisibilityHistoryEntry{Seq: c.Seq, From: c.From, To: c.To, Signer: c.Signer, At: c.At})
	}
	for _, e := range rec.entries {
		out.Changes = append(out.Changes, VisibilityHistoryEntry{
			Seq: e.Seq, From: e.From, To: e.To, Signer: e.Signer, Ack: e.Ack, At: e.At,
			PrevHash: e.PrevHash, EntryHash: e.EntryHash,
		})
	}
	return out, nil
}
