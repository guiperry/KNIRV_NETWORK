package locator

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/storage/storageerr"
)

// Error-node visibility (artificial_identity_pivot.md §15.1).
//
// Every error node has a visibility, private or public. A Cortex-owned node is
// private by default. A public node is open to any reader. A private node is
// returned only to a read grant that names its ID or its type (F2). Visibility
// lives in a sidecar record beside the node, so the ErrorNode proto is not
// changed. Each change is a signed record that the owner makes; the node
// itself is never rewritten.

// Visibility is the read scope of one error node.
type Visibility string

const (
	VisibilityPrivate Visibility = "private"
	VisibilityPublic  Visibility = "public"
)

// errorVisibilityKeyPrefix is where visibility sidecars are written.
const errorVisibilityKeyPrefix = "graph:error_visibility:"

// errorNodeOwnerIDDomain versions the owner-scoped ID of a private node.
const errorNodeOwnerIDDomain = "knirv.error-node-id.owner.v1"

// errorVisibilityChangeDomain versions the bytes a visibility change signs.
// v2 (T-241 U1) adds the chain link (prev_hash) and the publish ack; v1 is
// retired with no caller (no route ever signed a v1 change, design §1.2 F1).
const errorVisibilityChangeDomain = "knirv.error-visibility-change.v2"

// PublishAck is the acknowledgement a private-to-public change must carry
// inside its signed bytes (owner decision OQ-23 = A: public is permanent).
const PublishAck = "public-is-permanent"

// errorNodeTypeName is the record type a read grant names for error nodes.
const errorNodeTypeName = "error"

// cortexOwnerPattern is the accepted shape of an owner Cortex identifier.
var cortexOwnerPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

var (
	// ErrInvalidVisibility is returned for a visibility other than private or public.
	ErrInvalidVisibility = errors.New("visibility must be private or public")
	// ErrInvalidOwner is returned for an owner identifier outside cortexOwnerPattern.
	ErrInvalidOwner = errors.New("owner cortex id is malformed")
	// ErrPrivateNeedsOwner is returned for a private submission with no owner.
	ErrPrivateNeedsOwner = errors.New("a private error node needs an owning cortex")
	// ErrVisibilityNoVerifier is returned for a change when no signature verifier is set.
	// Changes fail closed until one is installed.
	ErrVisibilityNoVerifier = errors.New("no signature verifier is configured; visibility cannot change")
	// ErrVisibilityNotOwner is returned when a change is not signed by the node's owner.
	// A node with no recorded owner cannot change visibility at all.
	ErrVisibilityNotOwner = errors.New("visibility change is not signed by the node's owner")
	// ErrVisibilityStale is returned when a change does not follow the last recorded change.
	ErrVisibilityStale = errors.New("visibility change does not follow the last recorded change")
	// ErrVisibilityUnsigned is returned when a change's signature does not verify.
	ErrVisibilityUnsigned = errors.New("visibility change signature does not verify")
	// ErrVisibilityNoChange is returned when a change would keep the current visibility.
	ErrVisibilityNoChange = errors.New("visibility change keeps the current visibility")
	// ErrVisibilityPublicPermanent is returned for any public-to-private change.
	// Owner decision OQ-23 = A, permanent: a public node never becomes private
	// again, for anyone, at any time.
	ErrVisibilityPublicPermanent = errors.New("public error node cannot be made private again (public is permanent)")
	// ErrVisibilityPublishNoAck is returned for a private-to-public change that
	// does not carry PublishAck exactly. The ack is inside the signed bytes.
	ErrVisibilityPublishNoAck = errors.New("publishing needs the signed acknowledgement \"" + PublishAck + "\"")
	// ErrVisibilityChainBroken is returned for a node whose stored visibility
	// chain does not verify. Such a node reads as private (fail closed) and
	// cannot change visibility until an operator repairs it.
	ErrVisibilityChainBroken = errors.New("visibility chain does not verify; node reads private")
	// ErrVisibilityVerifyUnavailable marks a signature check that could not run
	// now (no verifier, or the signer source is unreachable or throttled). A
	// verifier wraps it; the chain reader then fails closed for this read only.
	ErrVisibilityVerifyUnavailable = errors.New("visibility signature check unavailable")
	// ErrVisibilitySignerNotRegistered marks a signature whose signer has no
	// registered key now (revoked, not yet registered, or a signer source that
	// answers "not found" for every id). It is not evidence of tampering: the
	// chain reader hides the node for this read only and does not cache it.
	ErrVisibilitySignerNotRegistered = errors.New("visibility signer key not registered")
	// ErrErrorNodeNotFound is returned when the node does not exist.
	ErrErrorNodeNotFound = errors.New("error node not found")
	// ErrVisibilityDuplicatePublic is returned for a private-to-public change
	// when another public node already holds the same error signature
	// (tla/FINDINGS.md M7). Publishing would create a second public node for
	// one failure; the owner should reference the existing public node.
	ErrVisibilityDuplicatePublic = errors.New("a public error node with the same signature already exists")
)

// errorNodeOwnerContentIDDomain versions the owner-scoped, content-bound ID of
// a private node submitted without a verified owner signature (FINDINGS M3).
const errorNodeOwnerContentIDDomain = "knirv.error-node-id.owner-content.v1"

// VisibilityChange is one entry in a node's visibility history. Seq 0 is the
// creation record, written by the locator. Later changes are owner-signed.
type VisibilityChange struct {
	Seq       int        `json:"seq"`
	From      Visibility `json:"from,omitempty"`
	To        Visibility `json:"to"`
	Signer    string     `json:"signer,omitempty"`
	Signature string     `json:"signature,omitempty"`
	At        int64      `json:"at"`
}

// ErrorVisibilityRecord is the sidecar for one error node. Changes is the v1
// base row (the creation entry, seq 0). Later changes are v2 chain entries
// stored under their own immutable keys (T-241 U1, error_visibility_chain.go);
// the base row is never rewritten.
type ErrorVisibilityRecord struct {
	ErrorNodeID   string             `json:"error_node_id"`
	OwnerCortexID string             `json:"owner_cortex_id,omitempty"`
	Changes       []VisibilityChange `json:"changes"`

	// entries are the verified v2 chain entries after the base row.
	entries []visibilityEntryV2
	// failClosed marks a stored chain that did not verify: the node reads private.
	failClosed bool
}

// Current returns the visibility the last change set. A nil or empty record
// reads as private, the same fail-closed default effectiveVisibilityLocked
// applies to a node with no sidecar (owner decision Q413; FINDINGS M7 noted
// the two used to disagree). A record whose chain did not verify reads private.
func (r *ErrorVisibilityRecord) Current() Visibility {
	if r == nil || len(r.Changes) == 0 || r.failClosed {
		return VisibilityPrivate
	}
	if n := len(r.entries); n > 0 {
		return r.entries[n-1].To
	}
	return r.Changes[len(r.Changes)-1].To
}

// nextSeq is the seq the next change must carry.
func (r *ErrorVisibilityRecord) nextSeq() int {
	return len(r.Changes) + len(r.entries)
}

// VisibilityVerifier checks a signature over payload for signerID. The
// KNIRVGRAPH package has no signer-key registry yet, so the caller supplies it.
type VisibilityVerifier func(signerID string, payload []byte, signature string) error

// VisibilityHistoryVerifier checks a stored chain entry on reload and returns
// the signature's own issue time (unix seconds). The chain reader holds a
// node's issue times non-decreasing (T-353): an entry dated before the entry it
// follows is refused, so a store writer cannot backdate an append below the
// last recorded change. A verifier that does not know the time returns 0.
type VisibilityHistoryVerifier func(signerID string, payload []byte, signature string) (issuedAt int64, err error)

// VisibilityChangeRequest is an owner's signed request to change a node's visibility.
// Seq, From and PrevHash must match the node's chain, so an old signed change
// cannot be replayed. Ack must be PublishAck for a private-to-public change.
type VisibilityChangeRequest struct {
	Seq       int
	From      Visibility
	To        Visibility
	Signer    string
	PrevHash  string
	Ack       string
	Signature string
}

// ReadGrant names the error nodes a reader may see beyond the public ones. It
// names node IDs, record types, or both. The zero value grants nothing.
type ReadGrant struct {
	NodeIDs []string
	Types   []string
}

func (g ReadGrant) names(nodeID, recordType string) bool {
	for _, id := range g.NodeIDs {
		if id == nodeID {
			return true
		}
	}
	for _, t := range g.Types {
		if t == recordType {
			return true
		}
	}
	return false
}

// errorNodeIDForOwner derives a private node's ID from its owner and signature.
// The same failure filed by another Cortex gets a different ID, so a dedup
// probe from another Cortex finds nothing.
func errorNodeIDForOwner(owner, signature string) string {
	return errorNodeIDForSignature(errorNodeOwnerIDDomain + "\x00" + owner + "\x00" + signature)
}

// errorNodeIDForOwnerContent derives a private node's ID from its owner, its
// signature and a binding of its full content (the commit's error_root). It is
// used when the owner is not authenticated: anyone can claim an owner name,
// but a pre-created node can then only hold exactly the content the owner
// would submit, so it cannot poison the owner's later reads (FINDINGS M3).
func errorNodeIDForOwnerContent(owner, signature, binding string) string {
	return errorNodeIDForSignature(errorNodeOwnerContentIDDomain + "\x00" + owner + "\x00" + signature + "\x00" + binding)
}

// VerifyOwnerSignature checks signature over payload for signerID with the
// installed VisibilityVerifier. It returns ErrVisibilityNoVerifier when none
// is installed, so the caller can choose its no-verifier policy.
func (nrv *LocatorSystem) VerifyOwnerSignature(signerID string, payload []byte, signature string) error {
	nrv.errorsMutex.Lock()
	v := nrv.visibilityVerifier
	nrv.errorsMutex.Unlock()
	if v == nil {
		return ErrVisibilityNoVerifier
	}
	return v(signerID, payload, signature)
}

// publicNodeForSignatureLocked returns the ID of a public node, other than
// exclude, whose error signature is signature, or "". The global
// (ownerless) ID is checked first; owner-scoped nodes that were published are
// found by a scan. Callers hold errorsMutex.
func (nrv *LocatorSystem) publicNodeForSignatureLocked(signature, exclude string) string {
	if global := errorNodeIDForSignature(signature); global != exclude {
		if _, ok := nrv.errorNodes[global]; ok && nrv.namableLocked(global) {
			return global
		}
	}
	for id, node := range nrv.errorNodes {
		if id == exclude || node == nil || node.ErrorSignature != signature {
			continue
		}
		if nrv.namableLocked(id) {
			return id
		}
	}
	return ""
}

// resolveSubmissionVisibility applies the default: a submission with an owner
// is private, one without is public. An explicit value is checked.
func resolveSubmissionVisibility(sub ErrorSubmission) (Visibility, error) {
	if sub.Owner != "" && !cortexOwnerPattern.MatchString(sub.Owner) {
		return "", ErrInvalidOwner
	}
	switch sub.Visibility {
	case "":
		if sub.Owner != "" {
			return VisibilityPrivate, nil
		}
		return VisibilityPublic, nil
	case VisibilityPrivate:
		if sub.Owner == "" {
			return "", ErrPrivateNeedsOwner
		}
		return VisibilityPrivate, nil
	case VisibilityPublic:
		return VisibilityPublic, nil
	default:
		return "", ErrInvalidVisibility
	}
}

// visibilityChangePayload is the byte string a visibility change signs (v2).
// encoding/json writes the fields in declaration order, so the bytes are fixed.
// PrevHash links the change to the chain tip; Ack carries the publish
// acknowledgement inside the signed bytes.
type visibilityChangePayload struct {
	Domain   string     `json:"domain"`
	NodeID   string     `json:"node_id"`
	Seq      int        `json:"seq"`
	From     Visibility `json:"from"`
	To       Visibility `json:"to"`
	Signer   string     `json:"signer"`
	PrevHash string     `json:"prev_hash"`
	Ack      string     `json:"ack"`
}

// VisibilityChangePayload returns the bytes an owner signs to change nodeID.
func VisibilityChangePayload(nodeID string, seq int, from, to Visibility, signer, prevHash, ack string) ([]byte, error) {
	return json.Marshal(visibilityChangePayload{
		Domain: errorVisibilityChangeDomain, NodeID: nodeID, Seq: seq, From: from, To: to, Signer: signer,
		PrevHash: prevHash, Ack: ack,
	})
}

// SetVisibilityVerifier installs one signature check for both new changes and
// stored chain entries. Passing nil disables changes, and stored v2 entries
// then read as private until a verifier is installed.
func (nrv *LocatorSystem) SetVisibilityVerifier(v VisibilityVerifier) {
	if v == nil {
		nrv.SetVisibilityVerifiers(nil, nil)
		return
	}
	nrv.SetVisibilityVerifiers(v, func(signerID string, payload []byte, signature string) (int64, error) {
		return 0, v(signerID, payload, signature)
	})
}

// SetVisibilityVerifiers installs the check for a new change (change: fresh
// signature, now) and the check for a stored chain entry on reload (history:
// the same key and payload, judged at the signature's own issue time, which it
// returns so the chain reader can hold issue times non-decreasing). A nil
// change verifier refuses every change; a nil history verifier makes stored
// v2 entries read private (not cached, so a later install takes effect).
func (nrv *LocatorSystem) SetVisibilityVerifiers(change VisibilityVerifier, history VisibilityHistoryVerifier) {
	nrv.errorsMutex.Lock()
	defer nrv.errorsMutex.Unlock()
	nrv.visibilityVerifier = change
	nrv.visibilityHistoryVerifier = history
}

// errorVisibilityLocked returns the sidecar for id, loading it from the error
// store on first use. A missing record returns nil with no error. A read or
// decode failure is returned, so the caller fails closed. Callers hold errorsMutex.
func (nrv *LocatorSystem) errorVisibilityLocked(id string) (*ErrorVisibilityRecord, error) {
	if rec, ok := nrv.errorVisibility[id]; ok {
		return rec, nil
	}
	if nrv.errorStore == nil {
		return nil, nil
	}
	raw, err := nrv.errorStore.Get([]byte(errorVisibilityKeyPrefix + id))
	if errors.Is(err, storageerr.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read visibility record for %s: %w", id, err)
	}
	var rec ErrorVisibilityRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("decode visibility record for %s: %w", id, err)
	}
	if len(rec.Changes) == 0 {
		return nil, fmt.Errorf("visibility record for %s has no changes", id)
	}
	// T-241 U1: read and verify the v2 chain after the base row. A transient
	// failure (store read, signer source) is returned and NOT cached, so the
	// node is hidden for this read only; a broken chain is cached fail-closed.
	if err := nrv.loadVisibilityChainLocked(&rec); err != nil {
		return nil, err
	}
	if nrv.errorVisibility == nil {
		nrv.errorVisibility = map[string]*ErrorVisibilityRecord{}
	}
	nrv.errorVisibility[id] = &rec
	return &rec, nil
}

// persistErrorVisibilityLocked writes rec to the error store, if one is set.
func (nrv *LocatorSystem) persistErrorVisibilityLocked(rec *ErrorVisibilityRecord) error {
	if nrv.errorStore == nil {
		return nil
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return nrv.errorStore.Put([]byte(errorVisibilityKeyPrefix+rec.ErrorNodeID), raw)
}

// effectiveVisibilityLocked returns the visibility and owner of node id. A
// sidecar row decides when it exists. A missing row (storageerr.ErrNotFound) fails
// closed to private for every node, legacy nodes included (owner decision Q413,
// artificial_identity_pivot.md 15.1). An explicit public row is still public.
// An id the locator does not hold also reads as private. A read or decode
// failure is returned. Callers hold errorsMutex.
func (nrv *LocatorSystem) effectiveVisibilityLocked(id string) (Visibility, string, error) {
	rec, err := nrv.errorVisibilityLocked(id)
	if err != nil {
		return "", "", err
	}
	if rec != nil {
		return rec.Current(), ownerOf(rec), nil
	}
	return VisibilityPrivate, "", nil
}

// visibleLocked reports whether the node id is visible to grant. A read failure
// hides the node. Callers hold errorsMutex.
func (nrv *LocatorSystem) visibleLocked(id string, grant ReadGrant) bool {
	vis, _, err := nrv.effectiveVisibilityLocked(id)
	if err != nil {
		return false
	}
	if vis == VisibilityPublic {
		return true
	}
	return grant.names(id, errorNodeTypeName)
}

// VisibleErrorNodes returns the error nodes a reader holding grant may see:
// every public node, and each private node the grant names. It is the read
// path for non-internal callers. Internal callers keep GetAllErrorNodes.
func (nrv *LocatorSystem) VisibleErrorNodes(grant ReadGrant) []*ErrorNode {
	nrv.errorsMutex.Lock()
	defer nrv.errorsMutex.Unlock()
	out := make([]*ErrorNode, 0, len(nrv.errorNodes))
	for id, node := range nrv.errorNodes {
		if nrv.visibleLocked(id, grant) {
			out = append(out, node)
		}
	}
	return out
}

// ErrorNodeVisibility returns the current visibility and owner of node id. The
// bool reports whether the node exists. The error is a failed sidecar read.
func (nrv *LocatorSystem) ErrorNodeVisibility(id string) (Visibility, string, bool, error) {
	nrv.errorsMutex.Lock()
	defer nrv.errorsMutex.Unlock()
	if _, ok := nrv.errorNodes[id]; !ok {
		return "", "", false, nil
	}
	vis, owner, err := nrv.effectiveVisibilityLocked(id)
	if err != nil {
		return VisibilityPrivate, "", true, err
	}
	return vis, owner, true, nil
}

func ownerOf(rec *ErrorVisibilityRecord) string {
	if rec == nil {
		return ""
	}
	return rec.OwnerCortexID
}

// VisibleVectors filters NRV vectors for a non-internal reader. A vector for an
// error node is kept only if the node is visible to grant. Other vectors pass.
// A vector the filter cannot check is dropped.
func (nrv *LocatorSystem) VisibleVectors(vectors []*ResolutionLocator, grant ReadGrant) []*ResolutionLocator {
	nrv.errorsMutex.Lock()
	defer nrv.errorsMutex.Unlock()
	out := make([]*ResolutionLocator, 0, len(vectors))
	for _, v := range vectors {
		if v == nil {
			continue
		}
		if nodeType, _ := v.Metadata["node_type"].(string); nodeType == errorNodeTypeName {
			errorID, _ := v.Metadata["error_id"].(string)
			if errorID == "" || !nrv.visibleLocked(errorID, grant) {
				continue
			}
		}
		out = append(out, v)
	}
	return out
}

// ChangeErrorNodeVisibility records an owner-signed visibility change as a new
// v2 chain entry; the base row and earlier entries are never rewritten.
//
// Order (T-241 U1): verifier, node, record, owner, chain intact, the
// public-is-permanent rule, value, no-op, publish ack, signature, then the
// chain position (seq, from, prev_hash) and the duplicate-public rule. Every
// check before the signature uses only the request and the owner, so an
// unsigned caller learns nothing about the node's current state; the
// public-to-private refusal never depends on the signature (OQ-23 = A).
// The entry is written before the head; the chain is authoritative and the
// head a cache, so once the entry is stored the change has happened (a failed
// head write is logged and repaired by the next write). The in-memory record
// changes only after the entry is stored, so a failed entry write leaves the
// node as it was.
func (nrv *LocatorSystem) ChangeErrorNodeVisibility(id string, req VisibilityChangeRequest, now time.Time) (Visibility, error) {
	nrv.errorsMutex.Lock()
	defer nrv.errorsMutex.Unlock()
	if nrv.visibilityVerifier == nil {
		return "", ErrVisibilityNoVerifier
	}
	if _, ok := nrv.errorNodes[id]; !ok {
		return "", ErrErrorNodeNotFound
	}
	rec, err := nrv.errorVisibilityLocked(id)
	if err != nil {
		return "", err
	}
	if rec == nil || rec.OwnerCortexID == "" {
		return "", ErrVisibilityNotOwner
	}
	if req.Signer != rec.OwnerCortexID {
		return "", ErrVisibilityNotOwner
	}
	if rec.failClosed {
		return "", ErrVisibilityChainBroken
	}
	if req.From == VisibilityPublic && req.To == VisibilityPrivate {
		return "", ErrVisibilityPublicPermanent
	}
	if req.To != VisibilityPrivate && req.To != VisibilityPublic {
		return "", ErrInvalidVisibility
	}
	if req.To == req.From {
		return "", ErrVisibilityNoChange
	}
	if req.To == VisibilityPublic && req.Ack != PublishAck {
		return "", ErrVisibilityPublishNoAck
	}
	payload, err := VisibilityChangePayload(id, req.Seq, req.From, req.To, req.Signer, req.PrevHash, req.Ack)
	if err != nil {
		return "", err
	}
	if err := nrv.visibilityVerifier(req.Signer, payload, req.Signature); err != nil {
		if errors.Is(err, ErrVisibilityVerifyUnavailable) {
			return "", err
		}
		return "", fmt.Errorf("%w: %w", ErrVisibilityUnsigned, err)
	}
	if req.Seq != rec.nextSeq() || req.From != rec.Current() || req.PrevHash != rec.tipHash() {
		return "", ErrVisibilityStale
	}
	if req.To == VisibilityPublic {
		if node := nrv.errorNodes[id]; node != nil && nrv.publicNodeForSignatureLocked(node.ErrorSignature, id) != "" {
			return "", ErrVisibilityDuplicatePublic
		}
	}
	entry := newVisibilityEntryV2(req, now)
	if err := nrv.persistVisibilityEntryLocked(rec.ErrorNodeID, &entry); err != nil {
		return "", fmt.Errorf("persist visibility change for %s: %w", id, err)
	}
	next := &ErrorVisibilityRecord{
		ErrorNodeID:   rec.ErrorNodeID,
		OwnerCortexID: rec.OwnerCortexID,
		Changes:       rec.Changes,
		entries:       append(append([]visibilityEntryV2(nil), rec.entries...), entry),
	}
	if nrv.errorVisibility == nil {
		nrv.errorVisibility = map[string]*ErrorVisibilityRecord{}
	}
	nrv.errorVisibility[id] = next
	return next.Current(), nil
}

// newCreationVisibility builds the creation record for a new node. The
// locator writes it, so it carries no owner signature.
func newCreationVisibility(id, owner string, vis Visibility, now time.Time) *ErrorVisibilityRecord {
	return &ErrorVisibilityRecord{
		ErrorNodeID:   id,
		OwnerCortexID: owner,
		Changes:       []VisibilityChange{{Seq: 0, To: vis, Signer: owner, At: now.Unix()}},
	}
}
