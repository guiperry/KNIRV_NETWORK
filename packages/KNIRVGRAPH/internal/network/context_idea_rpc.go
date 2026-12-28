package network

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"

	"github.com/gorilla/mux"
	"go.uber.org/zap"
)

// Context and Idea node routes (arena_fixes.md §3.6). LocatorSystem already
// implements CreateContextNode / CreateIdeaNode; these expose them the same way
// /graph/errors is exposed: creation is internal-only (KNIRVSERVER registers
// nodes for a signed-in user), reads are public like the rest of /graph/*.
//
// Promotion (Context → Capability on KNIRVCHAIN's MCP registry, Idea → Property
// via KNIRVCHAIN's PropertyMaker) is a separate step and is not done here.

const maxNodeDescription = 4000

var (
	allowedContextTypes = map[string]bool{"mcp_server": true, "api_endpoint": true, "tool": true}
	allowedIdeaTypes    = map[string]bool{
		"asset": true, "characteristic": true, "attribute": true,
		"innovation": true, "improvement": true, "feature": true,
	}
)

func (rpc *RPCServer) registerContextIdeaRoutes(router *mux.Router) {
	handleLocatorRoute(router, rpc.logger, "/contexts", rpc.getAllContexts, "GET", "OPTIONS")
	handleLocatorRoute(router, rpc.logger, "/contexts", rpc.createContext, "POST")
	handleLocatorRoute(router, rpc.logger, "/contexts/{id}", rpc.getContext, "GET", "OPTIONS")
	handleLocatorRoute(router, rpc.logger, "/ideas", rpc.getAllIdeas, "GET", "OPTIONS")
	handleLocatorRoute(router, rpc.logger, "/ideas", rpc.createIdea, "POST")
	// T-349 I3: the literal /ideas/match route must be registered before /ideas/{id}.
	handleLocatorRoute(router, rpc.logger, "/ideas/match", rpc.matchIdeas, "GET", "OPTIONS")
	handleLocatorRoute(router, rpc.logger, "/ideas/{id}/linked", rpc.getIdeaLinked, "GET", "OPTIONS")
	handleLocatorRoute(router, rpc.logger, "/ideas/{id}", rpc.getIdea, "GET", "OPTIONS")
}

func (rpc *RPCServer) requireNRV(w http.ResponseWriter) bool {
	if rpc.nrvSystem == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "the NRV system is not running on this node")
		return false
	}
	return true
}

func (rpc *RPCServer) refuseWhilePaused(w http.ResponseWriter) bool {
	if rpc.app != nil && rpc.app.IsNetworkPaused() {
		writeJSONError(w, http.StatusServiceUnavailable, "network is paused, node creation not allowed")
		return true
	}
	return false
}

func validDescription(d string) bool {
	d = strings.TrimSpace(d)
	return d != "" && len(d) <= maxNodeDescription
}

func (rpc *RPCServer) createContext(w http.ResponseWriter, r *http.Request) {
	if !requireInternalToken(w, r) || !rpc.requireNRV(w) || rpc.refuseWhilePaused(w) {
		return
	}
	var req struct {
		ContextType   string                 `json:"context_type"`
		Description   string                 `json:"description"`
		Schema        map[string]interface{} `json:"schema"`
		LocationHints []string               `json:"location_hints"`
		GasFeeNRN     uint64                 `json:"gas_fee_nrn"`
		SubmittedBy   string                 `json:"submitted_by"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid context node")
		return
	}
	if !allowedContextTypes[req.ContextType] {
		writeJSONError(w, http.StatusBadRequest, "context_type must be one of mcp_server, api_endpoint, tool")
		return
	}
	if !validDescription(req.Description) {
		writeJSONError(w, http.StatusBadRequest, "description is required (at most 4000 characters)")
		return
	}
	schema := req.Schema
	if schema == nil {
		schema = map[string]interface{}{}
	}
	if req.SubmittedBy != "" {
		schema["submitted_by"] = req.SubmittedBy
	}
	node, err := rpc.nrvSystem.CreateContextNode(req.ContextType, strings.TrimSpace(req.Description), schema, req.LocationHints, req.GasFeeNRN)
	if err != nil {
		if errors.Is(err, locator.ErrInexactRequirement) {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if rpc.logger != nil {
		rpc.logger.Info("Context node created", zap.String("id", node.GetId()), zap.String("type", node.GetContextType()))
	}
	writeJSON(w, http.StatusCreated, locator.ContextWireFromProto(node))
}

func (rpc *RPCServer) createIdea(w http.ResponseWriter, r *http.Request) {
	if !requireInternalToken(w, r) || !rpc.requireNRV(w) || rpc.refuseWhilePaused(w) {
		return
	}
	var req struct {
		IdeaType        string                 `json:"idea_type"`
		Description     string                 `json:"description"`
		FeasibilityData map[string]interface{} `json:"feasibility_data"`
		SubmittedBy     string                 `json:"submitted_by"`
		RepoPath        string                 `json:"repo_path"`
		Visibility      string                 `json:"visibility"`
		Symbols         []string               `json:"symbols"`
		RepoID          string                 `json:"repo_id"`
		// Accepted only to be checked against the caller's DVE header; never trusted.
		CapturedByDVEID string `json:"captured_by_stem_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid idea node")
		return
	}
	if !allowedIdeaTypes[req.IdeaType] {
		writeJSONError(w, http.StatusBadRequest, "idea_type must be one of asset, characteristic, attribute, innovation, improvement, feature")
		return
	}
	if !validDescription(req.Description) {
		writeJSONError(w, http.StatusBadRequest, "description is required (at most 4000 characters)")
		return
	}
	owner := strings.TrimSpace(req.SubmittedBy)
	if owner == "" {
		writeJSONError(w, http.StatusBadRequest, "submitted_by (the owner cortex) is required")
		return
	}
	// T-348 / design n1, R3: the owner must be the caller's Cortex, and the partition DVE
	// comes from the caller's DVE header. A body value is only checked, never used.
	cortexHeader := strings.TrimSpace(r.Header.Get("X-KNIRV-Cortex-ID"))
	if cortexHeader == "" || cortexHeader != owner {
		writeJSONError(w, http.StatusBadRequest, "submitted_by must match X-KNIRV-Cortex-ID")
		return
	}
	dveID, ok := callerDVE(w, r)
	if !ok {
		return
	}
	if req.CapturedByDVEID != "" && req.CapturedByDVEID != dveID {
		writeJSONError(w, http.StatusBadRequest, "captured_by_stem_id does not match X-KNIRV-DVE-ID")
		return
	}
	if req.Visibility != "" && req.Visibility != locator.IdeaVisibilityPrivate && req.Visibility != locator.IdeaVisibilityPublic {
		writeJSONError(w, http.StatusBadRequest, "visibility must be private or public")
		return
	}
	feasibility := req.FeasibilityData
	if feasibility == nil {
		feasibility = map[string]interface{}{}
	}
	feasibility["submitted_by"] = owner
	node, err := rpc.nrvSystem.CreateIdeaNode(req.IdeaType, strings.TrimSpace(req.Description), feasibility, locator.IdeaOwnership{
		OwnerCortexID:   owner,
		RepoPath:        req.RepoPath,
		Visibility:      req.Visibility,
		Symbols:         req.Symbols,
		CapturedByDVEID: dveID,
		RepoID:          strings.TrimSpace(req.RepoID),
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if rpc.logger != nil {
		rpc.logger.Info("Idea node created", zap.String("id", node.GetId()), zap.String("type", node.GetIdeaType()))
	}
	writeJSON(w, http.StatusCreated, locator.IdeaWireFromProto(node))
}

func (rpc *RPCServer) getAllContexts(w http.ResponseWriter, _ *http.Request) {
	if !rpc.requireNRV(w) {
		return
	}
	nodes := rpc.nrvSystem.GetAllContextNodes()
	out := make([]*locator.ContextWire, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, locator.ContextWireFromProto(n))
	}
	writeJSON(w, http.StatusOK, out)
}

func (rpc *RPCServer) getContext(w http.ResponseWriter, r *http.Request) {
	if !rpc.requireNRV(w) {
		return
	}
	node, ok := rpc.nrvSystem.GetContextNode(mux.Vars(r)["id"])
	if !ok {
		writeJSONError(w, http.StatusNotFound, "context node not found")
		return
	}
	writeJSON(w, http.StatusOK, locator.ContextWireFromProto(node))
}

// callerCortex authenticates an idea read: the internal token, plus the
// caller's Cortex in X-KNIRV-Cortex-ID. Reads return only that Cortex's ideas,
// so an anonymous caller is refused and a caller with no Cortex is refused.
func callerCortex(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !requireInternalToken(w, r) {
		return "", false
	}
	cortex := strings.TrimSpace(r.Header.Get("X-KNIRV-Cortex-ID"))
	if cortex == "" {
		writeJSONError(w, http.StatusBadRequest, "X-KNIRV-Cortex-ID header is required")
		return "", false
	}
	return cortex, true
}

// callerDVE reads the caller's capturing DVE from X-KNIRV-DVE-ID. Idea partitions are
// (owner Cortex, DVE), so a request without a valid DVE is refused.
func callerDVE(w http.ResponseWriter, r *http.Request) (string, bool) {
	dve := strings.TrimSpace(r.Header.Get("X-KNIRV-DVE-ID"))
	// Read-fallback: pre-rename clients still send X-KNIRV-Stem-ID (write new, accept old).
	if dve == "" {
		dve = strings.TrimSpace(r.Header.Get("X-KNIRV-Stem-ID"))
	}
	if dve == "" {
		writeJSONError(w, http.StatusBadRequest, "X-KNIRV-DVE-ID header is required")
		return "", false
	}
	if !locator.ValidIdeaPartitionID(dve) {
		writeJSONError(w, http.StatusBadRequest, "X-KNIRV-DVE-ID is not a valid DVE id")
		return "", false
	}
	return dve, true
}

func (rpc *RPCServer) getAllIdeas(w http.ResponseWriter, r *http.Request) {
	cortex, ok := callerCortex(w, r)
	if !ok {
		return
	}
	dve, ok := callerDVE(w, r)
	if !ok || !rpc.requireNRV(w) {
		return
	}
	nodes := rpc.nrvSystem.ListIdeaNodesForReader(cortex, dve, callerCrossDVE(r))
	out := make([]*locator.IdeaWire, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, locator.IdeaWireFromProto(n))
	}
	writeJSON(w, http.StatusOK, out)
}

func (rpc *RPCServer) getIdea(w http.ResponseWriter, r *http.Request) {
	cortex, ok := callerCortex(w, r)
	if !ok {
		return
	}
	dve, ok := callerDVE(w, r)
	if !ok || !rpc.requireNRV(w) {
		return
	}
	node, ok := rpc.nrvSystem.GetIdeaNodeForReader(cortex, dve, mux.Vars(r)["id"], callerCrossDVE(r))
	if !ok {
		writeJSONError(w, http.StatusNotFound, "idea node not found")
		return
	}
	writeJSON(w, http.StatusOK, locator.IdeaWireFromProto(node))
}
