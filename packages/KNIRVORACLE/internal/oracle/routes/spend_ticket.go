package routes

// Spend-backed resource-ticket route on the root (M4b, PREP_next_units4 unit 4):
//
//	POST /oracle/v3/spend/ticket  sign a resource ticket against an open spend hold
//
// Gated by the internal service token like the other spend routes. The root
// signer comes from Oracle.RootSigner and the root epoch from Oracle.RootEpoch
// (Q459b: the Oracle's replication / root-signer epoch). Either one missing
// fails closed with 503; nothing is signed. The hold checks (open, max spend
// within the remainder, Connection binding, hold expiry) live in
// token.IssueSpendTicket, which signs through IssueResourceTicket: the route adds
// no second signing path.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	signing "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
)

// spendTicketStatus maps a spend-ticket error to an HTTP status.
func spendTicketStatus(err error) int {
	switch {
	case errors.Is(err, token.ErrTicketIssuerNil),
		errors.Is(err, token.ErrSpendTicketRootEpoch),
		errors.Is(err, token.ErrSpendTicketChainID):
		return http.StatusServiceUnavailable
	case errors.Is(err, token.ErrSpendHoldUnknown):
		return http.StatusNotFound
	case errors.Is(err, token.ErrSpendHoldClosed),
		errors.Is(err, token.ErrSpendTicketNoOpenHold),
		errors.Is(err, token.ErrSpendTicketOverHold),
		errors.Is(err, token.ErrSpendHoldMismatch),
		errors.Is(err, token.ErrSpendTicketIDUsed):
		return http.StatusConflict
	case errors.Is(err, token.ErrSpendTicketFieldWidth):
		// Well formed, but above what the signed ticket field can carry.
		return http.StatusUnprocessableEntity
	case errors.Is(err, token.ErrSpendTicketShape),
		errors.Is(err, signing.ErrTicketSchema),
		errors.Is(err, signing.ErrTicketID),
		errors.Is(err, signing.ErrTicketNoExpiry),
		errors.Is(err, signing.ErrTicketExpired),
		errors.Is(err, signing.ErrTicketLifetime):
		return http.StatusBadRequest
	default:
		// A root-signer failure is a server fault, not a bad request.
		return http.StatusInternalServerError
	}
}

// handleSpendTicket signs a resource ticket backed by an open spend hold. The
// body names the hold and the ticket's subject; the response is the signed
// ResourceTicketRecord the gateway verifies.
func (r *OracleRoutes) handleSpendTicket(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !r.checkInternalServiceToken(w, req) {
		return
	}
	var body struct {
		HoldID       string `json:"hold_id"`
		TicketID     string `json:"ticket_id"`
		Resource     string `json:"resource"`
		Action       string `json:"action"`
		CortexID     string `json:"cortex_id,omitempty"`
		GrantID      string `json:"grant_id,omitempty"`
		ConnectionID string `json:"connection_id,omitempty"`
		HolderPubKey string `json:"holder_pubkey"`
		Audience     string `json:"audience"`
		// MaxSpendNRN is the OLD field: a uint64 read as BASE UNITS (1 NRN =
		// 10^18 base units), whatever its name says. MaxSpendBaseUnits is the new
		// field: a decimal string of base units (Q506 T1). Both present must be
		// equal, otherwise the request is refused.
		MaxSpendNRN       *uint64 `json:"max_spend_nrn"`
		MaxSpendBaseUnits *string `json:"max_spend_base_units"`
		MaxUses           uint32  `json:"max_uses"`
		TTLSeconds        int64   `json:"ttl_seconds,omitempty"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		http.Error(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
		return
	}
	if body.HoldID == "" {
		http.Error(w, "hold_id is required", http.StatusBadRequest)
		return
	}
	if body.TTLSeconds < 0 || body.TTLSeconds > int64(signing.MaxResourceTicketLifetime/time.Second) {
		http.Error(w, fmt.Sprintf("ttl_seconds must be between 0 and %d", int64(signing.MaxResourceTicketLifetime/time.Second)), http.StatusBadRequest)
		return
	}
	ttl := signing.MaxResourceTicketLifetime
	if body.TTLSeconds > 0 {
		ttl = time.Duration(body.TTLSeconds) * time.Second
	}

	maxSpend, err := token.ResolveSpendTicketMaxSpend(body.MaxSpendNRN, body.MaxSpendBaseUnits)
	if err != nil {
		http.Error(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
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

	ticket := signing.ResourceTicket{
		TicketID:     body.TicketID,
		Resource:     body.Resource,
		Action:       body.Action,
		CortexID:     body.CortexID,
		GrantID:      body.GrantID,
		ConnectionID: body.ConnectionID,
		HolderPubKey: body.HolderPubKey,
		Audience:     body.Audience,
		MaxUses:      body.MaxUses,
	}
	rec, err := nrn.IssueSpendTicketBig(req.Context(), signer, r.oracle.ChainID(), epoch, body.HoldID, ticket, maxSpend, time.Now(), ttl)
	if err != nil {
		http.Error(w, fmt.Sprintf("Spend ticket failed: %v", err), spendTicketStatus(err))
		return
	}
	respondJSON(w, http.StatusOK, rec)
}
