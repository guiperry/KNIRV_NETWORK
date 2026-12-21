package routes

// T-232 I1a: public, doubly signed relay-ticket route and the boot-node
// attester enrollment route (owner OQ-47 = B).
//
//	POST /oracle/v3/spend/ticket/signed  {payer_message, attestation}
//	POST /oracle/v3/bootnode/attester    {enrollment}
//	POST /oracle/v3/bootnode/attester/revoke {revocation}   (T-354)
//
// Neither route reads or accepts the internal service token: the payer's and
// the node's SDK signatures (ticket) and the root's countersignature
// (enrollment) are the authorisation. Both sign or write, so a standby refuses
// them (route table). The checks live in token.IssueRelayTicketSigned and
// token.EnrollBootnodeAttester; these handlers only decode, wire the root
// signer and the attester policy, and map errors to statuses.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	signing "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// signedRouteMaxBody caps both request bodies.
const signedRouteMaxBody = 64 << 10

// decodeStrict decodes one JSON object of at most signedRouteMaxBody bytes with
// no unknown fields.
func decodeStrict(w http.ResponseWriter, req *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, signedRouteMaxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}

// relayTicketSignedStatus maps an IssueRelayTicketSigned error to a status.
func relayTicketSignedStatus(err error) int {
	switch {
	case errors.Is(err, token.ErrRelayTicketAttester),
		errors.Is(err, token.ErrRelayTicketPayer),
		errors.Is(err, token.ErrRelayTicketBinding),
		errors.Is(err, token.ErrRelayTicketScope):
		return http.StatusForbidden
	case errors.Is(err, token.ErrRelayTicketMessage):
		return http.StatusUnauthorized
	case errors.Is(err, token.ErrSignedNonceUsed):
		return http.StatusConflict
	default:
		return spendTicketStatus(err)
	}
}

func (r *OracleRoutes) handleSpendTicketSigned(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		PayerMessage *signing.SignedMessage `json:"payer_message"`
		Attestation  *signing.SignedMessage `json:"attestation"`
	}
	if err := decodeStrict(w, req, &body); err != nil {
		http.Error(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
		return
	}
	if body.PayerMessage == nil || body.Attestation == nil {
		http.Error(w, "payer_message and attestation are both required", http.StatusBadRequest)
		return
	}
	signer := r.oracle.RootSigner()
	if signer == nil {
		http.Error(w, "Root signer unavailable (fail closed)", http.StatusServiceUnavailable)
		return
	}
	epoch, err := r.oracle.RootEpoch()
	if err != nil {
		http.Error(w, fmt.Sprintf("Root epoch unavailable: %v", err), http.StatusServiceUnavailable)
		return
	}
	nrn := r.oracle.GetNRNToken()
	if nrn == nil {
		http.Error(w, "Token unavailable", http.StatusServiceUnavailable)
		return
	}
	gs := r.oracle.GetGovernanceSystem()
	activeValidator := func(a types.Address) bool {
		if gs == nil {
			return false
		}
		v, err := gs.GetValidator(a)
		return err == nil && v != nil && v.Active && !v.Jailed
	}
	policy := nrn.NewAttesterPolicy(signer.Address(), activeValidator)
	rec, err := nrn.IssueRelayTicketSigned(req.Context(), signer, r.oracle.ChainID(), epoch, *body.PayerMessage, *body.Attestation, policy, time.Now())
	if err != nil {
		http.Error(w, fmt.Sprintf("Relay ticket refused: %v", err), relayTicketSignedStatus(err))
		return
	}
	respondJSON(w, http.StatusOK, rec)
}

// bootnodeAttesterStatus maps an EnrollBootnodeAttester error to a status.
func bootnodeAttesterStatus(err error) int {
	switch {
	case errors.Is(err, token.ErrAttesterRootUnset):
		return http.StatusServiceUnavailable
	case errors.Is(err, token.ErrAttesterEnrollment),
		errors.Is(err, token.ErrAttesterChain):
		return http.StatusForbidden
	case errors.Is(err, token.ErrAttesterNonceUsed),
		errors.Is(err, token.ErrAttesterRevoked):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func (r *OracleRoutes) handleBootnodeAttester(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Enrollment *signing.BootnodeEnrollment `json:"enrollment"`
	}
	if err := decodeStrict(w, req, &body); err != nil {
		http.Error(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
		return
	}
	if body.Enrollment == nil {
		http.Error(w, "enrollment is required", http.StatusBadRequest)
		return
	}
	signer := r.oracle.RootSigner()
	if signer == nil {
		http.Error(w, "Root signer unavailable (fail closed)", http.StatusServiceUnavailable)
		return
	}
	nrn := r.oracle.GetNRNToken()
	if nrn == nil {
		http.Error(w, "Token unavailable", http.StatusServiceUnavailable)
		return
	}
	view, err := nrn.EnrollBootnodeAttester(*body.Enrollment, signer.PublicKey(), r.oracle.ChainID(), time.Now())
	if err != nil {
		http.Error(w, fmt.Sprintf("Enrollment refused: %v", err), bootnodeAttesterStatus(err))
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"address": view.Address, "operator": view.Operator, "enrolled": true})
}

// bootnodeRevokeStatus maps a RevokeBootnodeAttester error to a status.
func bootnodeRevokeStatus(err error) int {
	switch {
	case errors.Is(err, token.ErrAttesterRootUnset):
		return http.StatusServiceUnavailable
	case errors.Is(err, token.ErrAttesterRevocation):
		return http.StatusForbidden
	default:
		return http.StatusInternalServerError
	}
}

// handleBootnodeAttesterRevoke serves POST /oracle/v3/bootnode/attester/revoke
// (T-354): a root-signed revocation drops an enrolled boot node for good. The
// root's signature is the authorisation; no token is read.
func (r *OracleRoutes) handleBootnodeAttesterRevoke(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Revocation *signing.SignedMessage `json:"revocation"`
	}
	if err := decodeStrict(w, req, &body); err != nil {
		http.Error(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
		return
	}
	if body.Revocation == nil {
		http.Error(w, "revocation is required", http.StatusBadRequest)
		return
	}
	signer := r.oracle.RootSigner()
	if signer == nil {
		http.Error(w, "Root signer unavailable (fail closed)", http.StatusServiceUnavailable)
		return
	}
	nrn := r.oracle.GetNRNToken()
	if nrn == nil {
		http.Error(w, "Token unavailable", http.StatusServiceUnavailable)
		return
	}
	view, already, err := nrn.RevokeBootnodeAttester(*body.Revocation, signer.PublicKey(), r.oracle.ChainID(), time.Now())
	if err != nil {
		http.Error(w, fmt.Sprintf("Revocation refused: %v", err), bootnodeRevokeStatus(err))
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"address": view.Address, "revoked": true, "already_revoked": already, "revoked_at_unix": view.RevokedAtUnix,
	})
}
