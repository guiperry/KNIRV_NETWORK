package routes

// Spend-hold routes on the root (M4, PREP_next_units4 unit 4). They expose the
// token-level spend-hold lifecycle in token/spendhold.go over HTTP:
//
//	POST /oracle/v3/spend/hold     open a per-Connection hold (operator-signed)
//	POST /oracle/v3/spend/capture  capture one call's cost against an open hold,
//	                               only with an accepted delivery receipt id
//	POST /oracle/v3/spend/close    settle a hold and refund the uncaptured remainder
//
// All three are gated by the internal service token, like the skill-economics
// routes: the caller is the platform service that meters the Connection. The
// operator's signature on the hold is still checked by SpendHold (through the
// bond-hold path), so the service cannot open escrow for an operator who did not
// sign it. The routes add no arithmetic: Capture and CloseSpendHold enforce the
// cap under the token lock, so parallel captures cannot overspend.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	signing "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
	"go.uber.org/zap"
)

// spendHoldStatus maps a token-level spend-hold error to an HTTP status.
func spendHoldStatus(err error) int {
	switch {
	case errors.Is(err, token.ErrSpendHoldUnknown),
		errors.Is(err, token.ErrSpendDisputeUnknown):
		return http.StatusNotFound
	case errors.Is(err, token.ErrSpendDisputeUnauthorized):
		return http.StatusForbidden
	case errors.Is(err, token.ErrDisputeWindowClosed):
		return http.StatusConflict
	case errors.Is(err, token.ErrSpendReceiptSignature),
		errors.Is(err, token.ErrSpendReceiptRecord),
		errors.Is(err, token.ErrSpendReceiptProvider),
		errors.Is(err, token.ErrSpendReceiptRollback),
		errors.Is(err, token.ErrSpendReceiptTicket),
		errors.Is(err, token.ErrSpendTicketUnknown),
		errors.Is(err, token.ErrSpendTicketNotIssued):
		return http.StatusForbidden
	case errors.Is(err, token.ErrProviderKeySourceUnset):
		return http.StatusServiceUnavailable
	case errors.Is(err, token.ErrSpendReceiptOverTicket),
		errors.Is(err, token.ErrSpendHoldExhausted),
		errors.Is(err, token.ErrSpendCaptureConflict),
		errors.Is(err, token.ErrSpendReceiptReused),
		errors.Is(err, token.ErrSpendHoldClosed):
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}

// handleSpendHold opens a spend hold. The body carries the Connection id, the hold
// id (which must be the Connection's derived nonce), the bond hold and the
// operator's signed message.
func (r *OracleRoutes) handleSpendHold(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !r.checkInternalServiceToken(w, req) {
		return
	}
	var body struct {
		ConnectionID string           `json:"connection_id"`
		HoldID       string           `json:"hold_id"`
		Hold         signing.BondHold `json:"hold"`
		Signature    string           `json:"signature"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		http.Error(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.ConnectionID) == "" {
		http.Error(w, "connection_id is required", http.StatusBadRequest)
		return
	}
	if body.HoldID == "" {
		http.Error(w, "hold_id is required", http.StatusBadRequest)
		return
	}
	var signed signing.SignedMessage
	if err := json.Unmarshal([]byte(body.Signature), &signed); err != nil {
		http.Error(w, fmt.Sprintf("Invalid signature: %v", err), http.StatusBadRequest)
		return
	}
	if err := r.oracle.GetNRNToken().SpendHold(body.ConnectionID, body.HoldID, body.Hold, signed, time.Now()); err != nil {
		http.Error(w, fmt.Sprintf("Spend hold failed: %v", err), spendHoldStatus(err))
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"status": "open", "hold_id": body.HoldID})
}

// handleSpendCapture captures one call's cost against an open hold. The cost is a
// base-10 integer string in the token's smallest unit.
func (r *OracleRoutes) handleSpendCapture(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !r.checkInternalServiceToken(w, req) {
		return
	}
	var body struct {
		HoldID    string `json:"hold_id"`
		CallID    string `json:"call_id"`
		ReceiptID string `json:"receipt_id"`
		Cost      string `json:"cost"`
		// Receipt is the provider-signed delivery receipt (T-235 K1) and
		// DirectoryRecord the resource's owner-signed directory record. With a
		// receipt, call_id, receipt_id and cost must be absent: the signed
		// payload is the only source of them.
		Receipt         *signing.SignedMessage `json:"receipt"`
		DirectoryRecord json.RawMessage        `json:"directory_record"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		http.Error(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
		return
	}
	if body.HoldID == "" {
		http.Error(w, "hold_id is required", http.StatusBadRequest)
		return
	}
	if body.Receipt != nil {
		if body.CallID != "" || body.ReceiptID != "" || body.Cost != "" {
			http.Error(w, "a signed receipt carries the call id, receipt id and cost; send none of them", http.StatusBadRequest)
			return
		}
		callID, err := r.oracle.GetNRNToken().CaptureWithSignedReceipt(body.HoldID, *body.Receipt, body.DirectoryRecord, time.Now())
		if err != nil {
			http.Error(w, fmt.Sprintf("Spend capture failed: %v", err), spendHoldStatus(err))
			return
		}
		respondJSON(w, http.StatusOK, map[string]string{"status": "captured", "hold_id": body.HoldID, "call_id": callID})
		return
	}
	if body.CallID == "" {
		http.Error(w, "call_id is required", http.StatusBadRequest)
		return
	}
	// No receipt, no charge: the receipt id is required and checked before the cost is
	// parsed or the hold is read (the internal token was already verified).
	if err := token.ValidateReceiptID(body.ReceiptID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cost, ok := new(big.Int).SetString(strings.TrimSpace(body.Cost), 10)
	if !ok || cost.Sign() < 0 {
		http.Error(w, "cost must be a non-negative base-10 integer", http.StatusBadRequest)
		return
	}
	if err := r.oracle.GetNRNToken().CaptureWithReceipt(body.HoldID, body.CallID, body.ReceiptID, cost, time.Now()); err != nil {
		http.Error(w, fmt.Sprintf("Spend capture failed: %v", err), spendHoldStatus(err))
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"status": "captured", "hold_id": body.HoldID, "call_id": body.CallID})
}

// handleSpendClose settles a hold: the uncaptured remainder returns to the
// operator (or the starter allowance that funded it), and the hold is closed.
func (r *OracleRoutes) handleSpendClose(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !r.checkInternalServiceToken(w, req) {
		return
	}
	var body struct {
		HoldID string `json:"hold_id"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		http.Error(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
		return
	}
	if body.HoldID == "" {
		http.Error(w, "hold_id is required", http.StatusBadRequest)
		return
	}
	var releaser token.AllowanceReleaser = r.oracle.GetNRNToken()
	if err := releaser.ReleaseUnspent(body.HoldID, time.Now()); err != nil {
		http.Error(w, fmt.Sprintf("Spend close failed: %v", err), spendHoldStatus(err))
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"status": "settled", "hold_id": body.HoldID})
}

// handleSpendDispute releases one two-phase reservation inside its dispute
// window (T-235 K2, design v2-R4). The internal service token is required for
// both kinds. A "payer" dispute must also carry the payer's SDK-signed envelope
// over the canonical SpendDisputeRequest; the Oracle verifies it and the signer
// must be the hold's operator, so the token alone can never file one. A
// "reconciler" dispute is the Expert Advisor's finding; it can only lower what the
// Expert Advisor is paid, and its finding id is logged.
func (r *OracleRoutes) handleSpendDispute(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !r.checkInternalServiceToken(w, req) {
		return
	}
	var body struct {
		Kind       string `json:"kind"`
		HoldID     string `json:"hold_id"`
		ReceiptID  string `json:"receipt_id"`
		CallID     string `json:"call_id"`
		ReasonCode string `json:"reason_code"`
		FindingID  string `json:"finding_id"`
		Signature  string `json:"signature"`
	}
	dec := json.NewDecoder(req.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		http.Error(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
		return
	}
	dreq := token.SpendDisputeRequest{HoldID: body.HoldID, ReceiptID: body.ReceiptID, CallID: body.CallID, ReasonCode: body.ReasonCode}
	tok := r.oracle.GetNRNToken()
	var err error
	switch body.Kind {
	case token.SpendDisputeKindPayer:
		if strings.TrimSpace(body.Signature) == "" {
			http.Error(w, "a payer dispute requires the payer's signature", http.StatusBadRequest)
			return
		}
		var signed signing.SignedMessage
		if uerr := json.Unmarshal([]byte(body.Signature), &signed); uerr != nil {
			http.Error(w, fmt.Sprintf("Invalid signature: %v", uerr), http.StatusBadRequest)
			return
		}
		err = tok.DisputeByPayer(dreq, signed, time.Now())
	case token.SpendDisputeKindReconciler:
		if body.Signature != "" {
			http.Error(w, "a reconciler dispute carries no signature", http.StatusBadRequest)
			return
		}
		if body.FindingID == "" {
			http.Error(w, "finding_id is required", http.StatusBadRequest)
			return
		}
		if r.logger != nil {
			r.logger.Info("spend dispute: reconciler finding",
				zap.String("finding_id", body.FindingID), zap.String("hold_id", body.HoldID),
				zap.String("receipt_id", body.ReceiptID), zap.String("reason_code", body.ReasonCode))
		}
		err = tok.DisputeByReconciler(dreq, time.Now())
	default:
		http.Error(w, `kind must be "payer" or "reconciler"`, http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, fmt.Sprintf("Spend dispute failed: %v", err), spendHoldStatus(err))
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"status": "disputed", "hold_id": body.HoldID, "receipt_id": body.ReceiptID})
}
