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
const errorVisibilityChangeDomain = "knirv.error-visibility-change.v1"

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
	// ErrVisibilityUndecided is returned for a public-to-private change. The rule is an
	// owner decision (15.4 item 3) and is not implemented: such a change is refused.
	ErrVisibilityUndecided = errors.New("public-to-private visibility change is not decided; refused")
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

// ErrorVisibilityRecord is the sidecar for one error node. The old entries are
// never removed: a change appends to Changes.
type ErrorVisibilityRecord struct {
	ErrorNodeID   string             `json:"error_node_id"`
	OwnerCortexID string             `json:"owner_cortex_id,omitempty"`
	Changes       []VisibilityChange `json:"changes"`
}

// Current returns the visibility the last change set. A nil or empty record
// reads as private, the same fail-closed default effectiveVisibilityLocked
// applies to a node with no sidecar (owner decision Q413; FINDINGS M7 noted
// the two used to disagree).
func (r *ErrorVisibilityRecord) Current() Visibility {
	if r == nil || len(r.Changes) == 0 {
		return VisibilityPrivate
	}
	return r.Changes[len(r.Changes)-1].To
}

// VisibilityVerifier checks a signature over payload for signerID. The
// KNIRVGRAPH package has no signer-key registry yet, so the caller supplies it.
type VisibilityVerifier func(signerID string, payload []byte, signature string) error

// VisibilityChangeRequest is an owner's signed request to change a node's visibility.
// Seq and From must match the node's history, so an old signed change cannot be replayed.
type VisibilityChangeRequest struct {
	Seq       int
	From      Visibility
	To        Visibility
	Signer    string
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

// visibilityChangePayload is the byte string a visibility change signs.
// encoding/json writes the fields in declaration order, so the bytes are fixed.
type visibilityChangePayload struct {
	Domain string     `json:"domain"`
	NodeID string     `json:"node_id"`
	Seq    int        `json:"seq"`
	From   Visibility `json:"from"`
	To     Visibility `json:"to"`
	Signer string     `json:"signer"`
}

// VisibilityChangePayload returns the bytes an owner signs to change nodeID.
func VisibilityChangePayload(nodeID string, seq int, from, to Visibility, signer string) ([]byte, error) {
	return json.Marshal(visibilityChangePayload{
		Domain: errorVisibilityChangeDomain, NodeID: nodeID, Seq: seq, From: from, To: to, Signer: signer,
	})
}

// SetVisibilityVerifier installs the signature check for visibility changes.
// Passing nil disables changes.
func (nrv *LocatorSystem) SetVisibilityVerifier(v VisibilityVerifier) {
	nrv.errorsMutex.Lock()
	defer nrv.errorsMutex.Unlock()
	nrv.visibilityVerifier = v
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

// ChangeErrorNodeVisibility records an owner-signed visibility change. The old
// record stays in place and a new change entry is appended. The change is
// refused unless the signer is the node's owner, Seq and From match the
// history, the signature verifies, and the change is not public-to-private
// (undecided, see ErrVisibilityUndecided). The sidecar is written before the
// in-memory record changes, so a failed write leaves the node as it was.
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
	if req.Seq != len(rec.Changes) || req.From != rec.Current() {
		return "", ErrVisibilityStale
	}
	if req.To != VisibilityPrivate && req.To != VisibilityPublic {
		return "", ErrInvalidVisibility
	}
	if req.To == req.From {
		return "", ErrVisibilityNoChange
	}
	if req.From == VisibilityPublic && req.To == VisibilityPrivate {
		return "", ErrVisibilityUndecided
	}
	payload, err := VisibilityChangePayload(id, req.Seq, req.From, req.To, req.Signer)
	if err != nil {
		return "", err
	}
	if err := nrv.visibilityVerifier(req.Signer, payload, req.Signature); err != nil {
		return "", fmt.Errorf("%w: %v", ErrVisibilityUnsigned, err)
	}
	if req.To == VisibilityPublic {
		if node := nrv.errorNodes[id]; node != nil && nrv.publicNodeForSignatureLocked(node.ErrorSignature, id) != "" {
			return "", ErrVisibilityDuplicatePublic
		}
	}
	next := &ErrorVisibilityRecord{
		ErrorNodeID:   rec.ErrorNodeID,
		OwnerCortexID: rec.OwnerCortexID,
		Changes: append(append([]VisibilityChange(nil), rec.Changes...), VisibilityChange{
			Seq: req.Seq, From: req.From, To: req.To, Signer: req.Signer, Signature: req.Signature, At: now.Unix(),
		}),
	}
	if err := nrv.persistErrorVisibilityLocked(next); err != nil {
		return "", fmt.Errorf("persist visibility record for %s: %w", id, err)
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
