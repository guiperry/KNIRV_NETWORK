package locator

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/storage/storageerr"

	gproto "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Duplicate-error protocol (DVE plan D5a).
//
// One ErrorNode per signature. The first submission creates it and its
// submitter is the originator. A later submission with the same signature is
// an exact match: it raises failure_count and is reported as a duplicate so
// the caller can record the submitter as a witness. A DVE counts once per
// signature per ErrorSightingWindow; a repeat inside the window is reported
// but does not raise failure_count.
//
// The compare-and-set runs under errorsMutex, so of two concurrent submissions
// for one signature exactly one creates the node and the other is a duplicate.

// ErrorSightingWindow is the anti-farming window: one DVE counts once per
// error signature per window (plan D5a.5, owner-accepted default 24 h).
const ErrorSightingWindow = 24 * time.Hour

// errorSightingNow is the clock for the sighting window only. It never feeds
// an ErrorNode ID. Tests replace it.
var errorSightingNow = time.Now

// errorDedupKeyPrefix is where per-node duplicate records are written.
const errorDedupKeyPrefix = "graph:error_dedup:"

// dveSubmitterPattern is the accepted shape of a DVE identifier. It matches
// the shape the backend issues and rules out whitespace, separators and markup.
var dveSubmitterPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

// ErrInvalidSubmitterDVE is returned for a submitter id outside dveSubmitterPattern.
var ErrInvalidSubmitterDVE = errors.New("dve id is malformed")

// ErrorSubmitOutcome says what a submission did to the node set.
type ErrorSubmitOutcome string

const (
	// ErrorOutcomeCreated: no node had this signature; a new node was made and
	// the submitter is its originator.
	ErrorOutcomeCreated ErrorSubmitOutcome = "created"
	// ErrorOutcomeDuplicate: a node with this signature already existed; the
	// submitter is a witness.
	ErrorOutcomeDuplicate ErrorSubmitOutcome = "duplicate"
)

// ErrorSubmission is one report of a failure. SubmitterDVEID is empty for
// callers that are not DVEs (the internal createError and commit routes). Such
// a submission creates a node if none exists, but a repeat never raises
// failure_count (see submitterMayCount).
type ErrorSubmission struct {
	ErrorType      string
	Description    string
	Context        map[string]interface{}
	Severity       int
	Source         *SourceRef
	SubmitterDVEID string
	// Owner is the Cortex that owns the node. A submission with an owner is
	// private by default (15.1). Empty means no owner: a public node.
	Owner string
	// Visibility is set explicitly by the CLI or Forge. Empty means the default.
	Visibility Visibility
	// ContentBinding, when set on a private submission, binds the node ID to
	// the submission's full content (the commit's error_root) as well as to
	// owner and signature. Callers set it when Owner is not authenticated
	// (FINDINGS M3), so a third party cannot squat the owner's node ID with
	// different content. Empty keeps the owner+signature ID.
	ContentBinding string
}

// ErrorSubmitResult reports the node a submission resolved to.
type ErrorSubmitResult struct {
	Node            *ErrorNode
	Outcome         ErrorSubmitOutcome
	OriginatorDVEID string
	// CountIncremented is true when this submission raised failure_count.
	CountIncremented bool
	// SuspectedDuplicateOf is set only when the near-match hook flagged the
	// new node. Such a node is never merged.
	SuspectedDuplicateOf string
	SuspectedScore       float64
	// DistinctDVECount is how many distinct DVEs have a recorded sighting on the
	// node, counting the submission just made (E1b). The originator alone is 1;
	// one witness more is 2. A repeat by the same DVE does not raise it, and an
	// anonymous submission (no DVE id) records no sighting, so it never raises it.
	// It counts the node this submission resolved to, so a private submission
	// sees only its own owner's node. Zero on an error return.
	DistinctDVECount uint64
}

// NearMatch is a flagged near-duplicate reported by a NearMatchFunc.
type NearMatch struct {
	NodeID    string
	ClusterID string
	Score     float64
}

// NearMatchFunc reports whether a new signature is a near match of an existing
// node. It runs while errorsMutex is held, from inside SubmitErrorNode. A hook
// must not call back into the locator: no SubmitErrorNode, ErrorNodeDedup,
// SetNearMatchHook, or any other method that takes errorsMutex, or it
// deadlocks. A hook must not return or log private node data (owner decision
// Q413, artificial_identity_pivot.md 15.1). It is unset in production: the
// similarity threshold comes from the DRQ clustering config, which does not
// exist yet (plan D5a.3). Until then no near match is ever reported.
type NearMatchFunc func(signature string, sub ErrorSubmission) (NearMatch, bool)

// SetNearMatchHook installs the near-match hook. Passing nil disables it. The
// hook must not call back into the locator (see NearMatchFunc).
func (nrv *LocatorSystem) SetNearMatchHook(f NearMatchFunc) {
	nrv.errorsMutex.Lock()
	defer nrv.errorsMutex.Unlock()
	nrv.nearMatch = f
}

// errorDedupRecord is the sidecar for one ErrorNode: its originator and the
// time each DVE last counted. It lives beside the node, not inside it, so the
// public node shape does not change.
type errorDedupRecord struct {
	ErrorNodeID          string           `json:"error_node_id"`
	OriginatorDVEID      string           `json:"originator_dve_id,omitempty"`
	Sightings            map[string]int64 `json:"sightings,omitempty"`
	SuspectedDuplicateOf string           `json:"suspected_duplicate_of,omitempty"`
	SuspectedScore       float64          `json:"suspected_score,omitempty"`
	// OwnerDigest is hex(sha256(owner)) of a v2 private node (T-241 U2); the raw
	// owner is never stored here. IDScheme marks the node ID scheme ("v2"), so
	// a v1 node stays auditable. Neither is returned by any API.
	OwnerDigest string `json:"owner_digest,omitempty"`
	IDScheme    string `json:"id_scheme,omitempty"`
}

// submitterMayCount reports whether a sighting by submitter dve can raise
// failure_count at all. An empty submitter (the internal createError and CLI
// commit routes, which are not DVEs) never can: a repeat from it returns the
// existing node unchanged. This is the "star" rule for owner question Q6, so a
// non-DVE caller cannot inflate failure_count, which feeds bounty priority (plan
// D5a.5). This is the one place the rule lives; if the owner picks another rule,
// change only this function.
func submitterMayCount(dve string) bool {
	return dve != ""
}

// countsFor reports whether dve's sighting at now raises failure_count. A
// submitter that may not count never does. A DVE that already counted within
// the window does not count again.
func (rec *errorDedupRecord) countsFor(dve string, now time.Time) bool {
	if !submitterMayCount(dve) {
		return false
	}
	last, seen := rec.Sightings[dve]
	if !seen {
		return true
	}
	return now.Unix()-last >= int64(ErrorSightingWindow/time.Second)
}

// errorDedupLocked returns the duplicate record for id, loading it from the
// error store on first use. Only storageerr.ErrNotFound means "no record": a fresh
// record is then created and cached. Any other read or decode failure returns
// an error and caches nothing, so the caller fails closed and a transient store
// fault cannot blank the originator for the life of the process (plan D5a.1).
// Callers hold errorsMutex.
func (nrv *LocatorSystem) errorDedupLocked(id string) (*errorDedupRecord, error) {
	if rec, ok := nrv.errorDedup[id]; ok {
		return rec, nil
	}
	rec := &errorDedupRecord{ErrorNodeID: id, Sightings: map[string]int64{}}
	if nrv.errorStore != nil {
		raw, err := nrv.errorStore.Get([]byte(errorDedupKeyPrefix + id))
		switch {
		case errors.Is(err, storageerr.ErrNotFound):
			// No record yet: keep the fresh one.
		case err != nil:
			return nil, fmt.Errorf("read duplicate record for %s: %w", id, err)
		default:
			var stored errorDedupRecord
			if err := json.Unmarshal(raw, &stored); err != nil {
				return nil, fmt.Errorf("decode duplicate record for %s: %w", id, err)
			}
			if stored.Sightings == nil {
				stored.Sightings = map[string]int64{}
			}
			rec = &stored
		}
	}
	if nrv.errorDedup == nil {
		nrv.errorDedup = map[string]*errorDedupRecord{}
	}
	nrv.errorDedup[id] = rec
	return rec, nil
}

// persistErrorDedupLocked writes rec to the error store, if one is set.
func (nrv *LocatorSystem) persistErrorDedupLocked(rec *errorDedupRecord) error {
	if nrv.errorStore == nil {
		return nil
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return nrv.errorStore.Put([]byte(errorDedupKeyPrefix+rec.ErrorNodeID), raw)
}

// ErrorDedupView is the duplicate state of one node, as the owner sees it.
type ErrorDedupView struct {
	OriginatorDVEID      string
	SuspectedDuplicateOf string
	SuspectedScore       float64
}

// ErrorNodeDedup returns the originator and suspicion state of node id. The
// bool reports whether the node exists. The error is a failed record read.
func (nrv *LocatorSystem) ErrorNodeDedup(id string) (ErrorDedupView, bool, error) {
	nrv.errorsMutex.Lock()
	defer nrv.errorsMutex.Unlock()
	if _, ok := nrv.errorNodes[id]; !ok {
		return ErrorDedupView{}, false, nil
	}
	if vis, _, err := nrv.effectiveVisibilityLocked(id); err != nil || vis != VisibilityPublic {
		return ErrorDedupView{}, false, nil
	}
	rec, err := nrv.errorDedupLocked(id)
	if err != nil {
		return ErrorDedupView{}, true, err
	}
	return ErrorDedupView{
		OriginatorDVEID:      rec.OriginatorDVEID,
		SuspectedDuplicateOf: rec.SuspectedDuplicateOf,
		SuspectedScore:       rec.SuspectedScore,
	}, true, nil
}

// SubmitErrorNode records one sighting of a failure under the duplicate
// protocol (DVE plan D5a). It is the compare-and-set on the error signature.
func (nrv *LocatorSystem) SubmitErrorNode(sub ErrorSubmission) (ErrorSubmitResult, error) {
	if err := ValidateSourceRef(sub.Source); err != nil {
		return ErrorSubmitResult{}, fmt.Errorf("invalid source ref: %w", err)
	}
	if sub.SubmitterDVEID != "" && !dveSubmitterPattern.MatchString(sub.SubmitterDVEID) {
		return ErrorSubmitResult{}, ErrInvalidSubmitterDVE
	}
	vis, err := resolveSubmissionVisibility(sub)
	if err != nil {
		return ErrorSubmitResult{}, err
	}
	signature := ErrorSignature(sub.ErrorType, sub.Description)
	errorID := errorNodeIDForSignature(signature)
	legacyID := ""
	if vis == VisibilityPrivate {
		// Scoped per owner with the owner's secret salt (T-241 U2, ID v2): another
		// Cortex filing the same failure gets its own node, and an outsider who
		// knows owner and failure text cannot compute the ID. The salt is read
		// before errorsMutex is taken (lock order: ownerSaltMutex, released, then
		// errorsMutex). No salt, no submission: never the predictable v1 ID.
		salt, err := nrv.ownerSaltFor(sub.Owner)
		if err != nil {
			return ErrorSubmitResult{}, err
		}
		errorID = errorNodeIDForOwnerV2(salt, signature, sub.ContentBinding)
		legacyID = errorNodeIDForOwnerV1(sub.Owner, signature, sub.ContentBinding)
	}
	now := errorSightingNow()

	errorContext, err := NewErrorContextStruct(sub.Context)
	if err != nil {
		return ErrorSubmitResult{}, fmt.Errorf("encode error context for %s: %w", errorID, err)
	}
	candidate := &ErrorNode{
		Id:             errorID,
		ErrorType:      sub.ErrorType,
		ErrorSignature: signature,
		Description:    sub.Description,
		Context:        errorContext,
		Severity:       int32(sub.Severity),
		FailureCount:   1,
		Timestamp:      timestamppb.New(time.Now()),
	}
	if sub.Source != nil {
		candidate.Source = gproto.Clone(sub.Source).(*SourceRef)
	}
	// Resolution is derived from the candidate alone, so it is computed before
	// the lock as it always was. A duplicate discards it.
	if resolutionPath, err := nrv.findResolutionPath(candidate); err == nil {
		candidate.Resolution = resolutionPath
	}

	result, created, err := nrv.submitErrorLocked(sub, candidate, now, vis, legacyID)
	if err != nil {
		return ErrorSubmitResult{}, err
	}
	if created {
		coordinates := nrv.calculateErrorCoordinates(candidate)
		metadata := map[string]interface{}{
			"node_type": "error",
			"error_id":  errorID,
			"severity":  sub.Severity,
		}
		if _, err := nrv.CreateVector(errorID, coordinates, metadata); err != nil {
			log.Printf("Warning: Failed to create NRV for error node: %v", err)
		}
	}
	return result, nil
}

// namableLocked reports whether a near-match result that names node id may be
// returned to a submitter who holds no read grant. Only a public node that
// exists is namable. A private node is not, and an unreadable visibility record
// is treated as private (fail closed). Callers hold errorsMutex.
func (nrv *LocatorSystem) namableLocked(id string) bool {
	if _, ok := nrv.errorNodes[id]; !ok {
		return false
	}
	vis, _, err := nrv.effectiveVisibilityLocked(id)
	if err != nil {
		return false
	}
	return vis == VisibilityPublic
}

// submitErrorLocked is the compare-and-set. It holds errorsMutex from lookup to
// write, so no other submission can interleave. created reports whether the
// node is new. The stored node is replaced by a clone, so a failed write leaves
// memory unchanged.
//
// legacyID is the v1 private ID of the same owner and content (T-241 U2 §3.5).
// When a node with that ID exists and its visibility record names this same
// owner, the submission dedupes into it; otherwise the v2 ID is used. A v1 node
// of another owner is never looked up, and a v1 ID is never created.
func (nrv *LocatorSystem) submitErrorLocked(sub ErrorSubmission, candidate *ErrorNode, now time.Time, vis Visibility, legacyID string) (ErrorSubmitResult, bool, error) {
	nrv.errorsMutex.Lock()
	defer nrv.errorsMutex.Unlock()

	id := candidate.Id
	if vis == VisibilityPrivate && legacyID != "" && legacyID != id {
		if _, ok := nrv.errorNodes[id]; !ok {
			if _, ok := nrv.errorNodes[legacyID]; ok {
				rec, err := nrv.errorVisibilityLocked(legacyID)
				if err != nil {
					// Fail closed: an unreadable owner record is not this owner's.
					return ErrorSubmitResult{}, false, fmt.Errorf("read visibility for legacy node: %w", err)
				}
				if rec != nil && rec.OwnerCortexID == sub.Owner {
					id = legacyID
				}
			}
		}
	}
	if vis == VisibilityPublic {
		if _, ok := nrv.errorNodes[id]; !ok {
			// FINDINGS M7: an owner-scoped node that was published already is
			// the public node for this signature; count the submission there
			// instead of creating a second public node.
			if alt := nrv.publicNodeForSignatureLocked(candidate.ErrorSignature, id); alt != "" {
				id = alt
			}
		}
	}
	if existing, ok := nrv.errorNodes[id]; ok {
		rec, err := nrv.errorDedupLocked(id)
		if err != nil {
			// Fail closed: no count, no witness record, and the caller sees the error.
			return ErrorSubmitResult{}, false, err
		}
		res := ErrorSubmitResult{
			Node:            existing,
			Outcome:         ErrorOutcomeDuplicate,
			OriginatorDVEID: rec.OriginatorDVEID,
			// A sighting that does not count adds no DVE, so this is the stored count.
			DistinctDVECount: uint64(len(rec.Sightings)),
		}
		if !rec.countsFor(sub.SubmitterDVEID, now) {
			return res, false, nil
		}
		updated := gproto.Clone(existing).(*ErrorNode)
		updated.FailureCount++
		if err := nrv.persistErrorNodeLocked(updated); err != nil {
			return ErrorSubmitResult{}, false, fmt.Errorf("persist error node %s: %w", id, err)
		}
		nrv.errorNodes[id] = updated
		if sub.SubmitterDVEID != "" {
			rec.Sightings[sub.SubmitterDVEID] = now.Unix()
			if err := nrv.persistErrorDedupLocked(rec); err != nil {
				// The count is already applied. The window record is not, so
				// a retry may count again. The error is returned, not hidden.
				return ErrorSubmitResult{Node: updated, Outcome: ErrorOutcomeDuplicate, OriginatorDVEID: rec.OriginatorDVEID, CountIncremented: true, DistinctDVECount: uint64(len(rec.Sightings))},
					false, fmt.Errorf("persist duplicate record for %s: %w", id, err)
			}
		}
		res.Node = updated
		res.CountIncremented = true
		res.DistinctDVECount = uint64(len(rec.Sightings))
		return res, false, nil
	}

	// No exact match: a new node, originated by the submitter.
	rec := &errorDedupRecord{ErrorNodeID: id, OriginatorDVEID: sub.SubmitterDVEID, Sightings: map[string]int64{}}
	if vis == VisibilityPrivate {
		rec.OwnerDigest = ownerDigest(sub.Owner)
		rec.IDScheme = ErrorIDSchemeV2
	}
	if sub.SubmitterDVEID != "" {
		rec.Sightings[sub.SubmitterDVEID] = now.Unix()
	}
	res := ErrorSubmitResult{Outcome: ErrorOutcomeCreated, OriginatorDVEID: sub.SubmitterDVEID, CountIncremented: true, DistinctDVECount: uint64(len(rec.Sightings))}
	// The near-match hook is skipped for a private submission: its answer names
	// another node, and that could reveal a private node to the submitter.
	if nrv.nearMatch != nil && vis == VisibilityPublic {
		// A near match is named to this submitter only if the named node is
		// public. Submissions carry no read grant, so a private node is never named.
		if m, ok := nrv.nearMatch(candidate.ErrorSignature, sub); ok && m.NodeID != id && nrv.namableLocked(m.NodeID) {
			// Flagged in the same cluster, never merged.
			candidate.ClusterId = m.ClusterID
			rec.SuspectedDuplicateOf = m.NodeID
			rec.SuspectedScore = m.Score
			res.SuspectedDuplicateOf = m.NodeID
			res.SuspectedScore = m.Score
		}
	}
	// The record is written first. If the node write then fails, the record is
	// an orphan, and the next submission for this signature overwrites it. The
	// reverse order could leave a node with no originator.
	if err := nrv.persistErrorDedupLocked(rec); err != nil {
		return ErrorSubmitResult{}, false, fmt.Errorf("persist duplicate record for %s: %w", id, err)
	}
	// The visibility record is written before the node. A node with no record
	// reads as public, so a private node must never exist without its record.
	visRec := newCreationVisibility(id, sub.Owner, vis, now)
	if err := nrv.persistErrorVisibilityLocked(visRec); err != nil {
		return ErrorSubmitResult{}, false, fmt.Errorf("persist visibility for %s: %w", id, err)
	}
	if err := nrv.persistErrorNodeLocked(candidate); err != nil {
		return ErrorSubmitResult{}, false, fmt.Errorf("persist error node %s: %w", id, err)
	}
	nrv.errorNodes[id] = candidate
	if nrv.errorVisibility == nil {
		nrv.errorVisibility = map[string]*ErrorVisibilityRecord{}
	}
	nrv.errorVisibility[id] = visRec
	if nrv.errorDedup == nil {
		nrv.errorDedup = map[string]*errorDedupRecord{}
	}
	nrv.errorDedup[id] = rec
	res.Node = candidate
	return res, true, nil
}
