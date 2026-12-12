package network

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"

	"go.uber.org/zap"
)

// dveErrorSubmitRequest is the body of POST /graph/errors/dve. dve_id is set by
// the backend from the bound DVE session, never from the browser (plan D7.8).
type dveErrorSubmitRequest struct {
	DVEID       string                 `json:"dve_id"`
	ErrorType   string                 `json:"error_type"`
	Description string                 `json:"description"`
	Context     map[string]interface{} `json:"context"`
	Severity    int                    `json:"severity"`
	SourceRef   json.RawMessage        `json:"source_ref,omitempty"`
}

// dveErrorSubmitResponse reports the node and the role of the submitter. role is
// "originator" for the DVE that created the node and "witness" for any later
// DVE that hit the same signature.
type dveErrorSubmitResponse struct {
	ErrorNode        *locator.ErrorNode `json:"error_node"`
	Outcome          string             `json:"outcome"`
	Role             string             `json:"role"`
	OriginatorDVEID  string             `json:"originator_dve_id"`
	FailureCount     uint64             `json:"failure_count"`
	CountIncremented bool               `json:"count_incremented"`
	// DistinctDVECount is how many distinct DVEs have a sighting on the node,
	// including this one (E1b). It is in the reply to the submitter only.
	DistinctDVECount uint64 `json:"distinct_dve_count"`
}

// submitDVEError serves POST /graph/errors/dve. It is internal-only and is
// reached through the KNIRVGATEWAY-served Unix socket by the backend. It runs
// the duplicate protocol (DVE plan D5a) and answers with the node's public
// view, so no source reference or private context leaves this route.
func (rpc *RPCServer) submitDVEError(w http.ResponseWriter, r *http.Request) {
	if !requireInternalToken(w, r) {
		return
	}
	if rpc.app != nil && rpc.app.IsNetworkPaused() {
		http.Error(w, "network is paused, error creation not allowed", http.StatusServiceUnavailable)
		return
	}
	var req dveErrorSubmitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid error format", http.StatusBadRequest)
		return
	}
	if req.DVEID == "" {
		http.Error(w, "dve_id is required", http.StatusBadRequest)
		return
	}
	source, err := decodeCommitSource(req.SourceRef)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if rpc.nrvSystem == nil {
		http.Error(w, "error graph is not configured", http.StatusServiceUnavailable)
		return
	}
	errContext, stripped := locator.StripResolverClaims(req.Context)
	if len(stripped) > 0 {
		rpc.logger.Warn("Stripped resolver claims from DVE error context", zap.Strings("keys", stripped))
	}
	res, err := rpc.nrvSystem.SubmitErrorNode(locator.ErrorSubmission{
		ErrorType:      req.ErrorType,
		Description:    req.Description,
		Context:        errContext,
		Severity:       req.Severity,
		Source:         source,
		SubmitterDVEID: req.DVEID,
	})
	if err != nil {
		if errors.Is(err, locator.ErrInvalidSubmitterDVE) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	role := "witness"
	if res.Outcome == locator.ErrorOutcomeCreated {
		role = "originator"
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(dveErrorSubmitResponse{
		ErrorNode:        locator.PublicErrorNode(res.Node),
		Outcome:          string(res.Outcome),
		Role:             role,
		OriginatorDVEID:  res.OriginatorDVEID,
		FailureCount:     res.Node.FailureCount,
		CountIncremented: res.CountIncremented,
		DistinctDVECount: res.DistinctDVECount,
	})
}
