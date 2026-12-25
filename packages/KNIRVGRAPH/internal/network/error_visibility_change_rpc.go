package network

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
	"github.com/gorilla/mux"
)

// Visibility change routes (T-241 U1, design DESIGN_T241_VISIBILITY_t20.md §2.5, v2.2).
//
//	POST /graph/errors/{errorID}/visibility  owner-signed change; no internal-token shortcut
//	GET  /graph/errors/{errorID}/visibility  the owner's history (internal token + owner header)
//
// A missing node and a node the caller does not own answer the same 404, so
// the routes never confirm that someone else's node exists.

// maxVisibilityChangeBody caps a change request body.
const maxVisibilityChangeBody = 16 << 10

// legacyCLISignerLabel is the retired shared signer (design v2.1.5). Its
// private nodes have no owner key, so no owner read is served for it.
const legacyCLISignerLabel = "knirv-cli"

// publicPermanentMessage is the exact refusal text (design v2.2 / v2.3).
const publicPermanentMessage = "This error node is public. Public is permanent: it cannot be made private again, and copies already made cannot be recalled."

// visibilityChangeBody is the wire form of a signed change.
type visibilityChangeBody struct {
	Seq       int                `json:"seq"`
	From      locator.Visibility `json:"from"`
	To        locator.Visibility `json:"to"`
	Signer    string             `json:"signer"`
	PrevHash  string             `json:"prev_hash"`
	Ack       string             `json:"ack"`
	Signature string             `json:"signature"`
}

func (rpc *RPCServer) registerErrorVisibilityRoutes(router *mux.Router) {
	handleLocatorRoute(router, rpc.logger, "/errors/{errorID}/visibility", rpc.getErrorVisibility, "GET", "OPTIONS")
	handleLocatorRoute(router, rpc.logger, "/errors/{errorID}/visibility", rpc.changeErrorVisibility, "POST")
}

func writeVisibilityError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": code, "message": message})
}

func writeVisibilityNotFound(w http.ResponseWriter) {
	writeVisibilityError(w, http.StatusNotFound, "not_found", "error node not found")
}

// changeErrorVisibility applies an owner-signed change. Authority comes only
// from the signature: the internal token and the owner header are ignored.
func (rpc *RPCServer) changeErrorVisibility(w http.ResponseWriter, r *http.Request) {
	if rpc.nrvSystem == nil {
		writeVisibilityError(w, http.StatusServiceUnavailable, "unavailable", "error graph is not available")
		return
	}
	id := mux.Vars(r)["errorID"]
	var body visibilityChangeBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxVisibilityChangeBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.More() {
		writeVisibilityError(w, http.StatusBadRequest, "bad_request", "malformed visibility change")
		return
	}
	vis, err := rpc.nrvSystem.ChangeErrorNodeVisibility(id, locator.VisibilityChangeRequest{
		Seq: body.Seq, From: body.From, To: body.To, Signer: body.Signer,
		PrevHash: body.PrevHash, Ack: body.Ack, Signature: body.Signature,
	}, time.Now())
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]string{"error_node_id": id, "visibility": string(vis)})
	case errors.Is(err, locator.ErrErrorNodeNotFound), errors.Is(err, locator.ErrVisibilityNotOwner):
		writeVisibilityNotFound(w)
	case errors.Is(err, locator.ErrVisibilityPublicPermanent):
		writeVisibilityError(w, http.StatusConflict, "public_permanent", publicPermanentMessage)
	case errors.Is(err, locator.ErrVisibilityPublishNoAck):
		writeVisibilityError(w, http.StatusBadRequest, "publish_needs_ack",
			`Publishing needs the acknowledgement "`+locator.PublishAck+`" inside the signed change.`)
	case errors.Is(err, locator.ErrInvalidVisibility):
		writeVisibilityError(w, http.StatusBadRequest, "invalid_visibility", "visibility must be private or public")
	case errors.Is(err, locator.ErrVisibilityNoChange):
		writeVisibilityError(w, http.StatusConflict, "no_change", "the change keeps the current visibility")
	case errors.Is(err, locator.ErrVisibilityVerifyUnavailable), errors.Is(err, locator.ErrVisibilityNoVerifier):
		writeVisibilityError(w, http.StatusServiceUnavailable, "verifier_unavailable", "the signature cannot be checked now; nothing was changed")
	case errors.Is(err, locator.ErrVisibilityUnsigned):
		writeVisibilityError(w, http.StatusUnauthorized, "unsigned", "the change is not signed by the owner's registered key")
	// After Unsigned: a NEW change from an unregistered signer stays 401; only
	// the stored history of an owner whose key is not registered now lands here.
	case errors.Is(err, locator.ErrVisibilitySignerNotRegistered):
		writeVisibilityError(w, http.StatusServiceUnavailable, "owner_key_not_registered", "the owner's key is not registered now; the node reads private and nothing was changed")
	case errors.Is(err, locator.ErrVisibilityStale):
		writeVisibilityError(w, http.StatusConflict, "stale", "the change does not follow the node's current history")
	case errors.Is(err, locator.ErrVisibilityDuplicatePublic):
		writeVisibilityError(w, http.StatusConflict, "duplicate_public", "a public error node with the same signature already exists")
	case errors.Is(err, locator.ErrVisibilityChainBroken):
		writeVisibilityError(w, http.StatusConflict, "chain_broken", "the node's visibility history does not verify; it reads private")
	default:
		writeVisibilityError(w, http.StatusInternalServerError, "internal", "visibility change failed; nothing was changed")
	}
}

// getErrorVisibility serves a node's history to its owner only: a request with
// the internal service token and X-KNIRV-Cortex-ID equal to the node's owner
// (the backend forwarding a verified session). Everything else gets 404.
func (rpc *RPCServer) getErrorVisibility(w http.ResponseWriter, r *http.Request) {
	if rpc.nrvSystem == nil || !internalTokenOK(r) {
		writeVisibilityNotFound(w)
		return
	}
	values := r.Header[http.CanonicalHeaderKey(ownerCortexHeader)]
	if len(values) != 1 {
		writeVisibilityNotFound(w)
		return
	}
	owner := strings.TrimSpace(values[0])
	if owner == "" || owner == legacyCLISignerLabel {
		writeVisibilityNotFound(w)
		return
	}
	hist, err := rpc.nrvSystem.ErrorNodeVisibilityHistory(mux.Vars(r)["errorID"], owner)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, hist)
	case errors.Is(err, locator.ErrErrorNodeNotFound):
		writeVisibilityNotFound(w)
	case errors.Is(err, locator.ErrVisibilityChainBroken):
		writeVisibilityError(w, http.StatusConflict, "chain_broken", "the node's visibility history does not verify; it reads private")
	default:
		writeVisibilityError(w, http.StatusServiceUnavailable, "unavailable", "visibility history cannot be read now")
	}
}
