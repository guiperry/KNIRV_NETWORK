package routes

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"github.com/knirvcorp/knirvoracle/internal/oracle/promotion"
)

// T-222 E3a promotion routes (design §3.3, §10.1).
//
//   - GET  /oracle/v3/failover/promotion         read-only status (public; a
//     standby serves it): the record state, the resume decision, the veto
//     deadline and ready_to_swap. No key material.
//   - POST /oracle/v3/failover/promotion/submit  internal socket only, operator
//     token: store a quorum-signed pending record on a standby.
//   - POST /oracle/v3/failover/promotion/cancel  internal socket only, operator
//     token: abort the pending record before the swap.

const (
	promotionStatusPath = "/oracle/v3/failover/promotion"
	promotionSubmitPath = "/oracle/v3/failover/promotion/submit"
	promotionCancelPath = "/oracle/v3/failover/promotion/cancel"

	maxPromotionCancelBytes = 4096
)

func (r *OracleRoutes) handlePromotionStatus(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	respondJSON(w, http.StatusOK, r.oracle.PromotionStatus())
}

func (r *OracleRoutes) handlePromotionSubmit(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !requireOperatorToken(w, req) {
		return
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, promotion.MaxRecordBytes+1))
	if err != nil {
		respondJSON(w, http.StatusBadRequest, map[string]interface{}{"error": "read body"})
		return
	}
	rec, err := promotion.Decode(body)
	if err != nil {
		respondJSON(w, http.StatusBadRequest, map[string]interface{}{"error": err.Error()})
		return
	}
	if err := r.oracle.SubmitPromotion(rec); err != nil {
		respondJSON(w, promotionErrorStatus(err), map[string]interface{}{"error": err.Error()})
		return
	}
	respondJSON(w, http.StatusOK, r.oracle.PromotionStatus())
}

func (r *OracleRoutes) handlePromotionCancel(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !requireOperatorToken(w, req) {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	dec := json.NewDecoder(io.LimitReader(req.Body, maxPromotionCancelBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		respondJSON(w, http.StatusBadRequest, map[string]interface{}{"error": "invalid cancel body"})
		return
	}
	if err := r.oracle.CancelPromotion(body.Reason); err != nil {
		respondJSON(w, promotionErrorStatus(err), map[string]interface{}{"error": err.Error()})
		return
	}
	respondJSON(w, http.StatusOK, r.oracle.PromotionStatus())
}

// promotionErrorStatus maps a refusal to an HTTP status. Anything unknown is a
// 500 and still refuses: nothing is stored on any error.
func promotionErrorStatus(err error) int {
	switch {
	case errors.Is(err, oracle.ErrNoValidatorSet):
		return http.StatusServiceUnavailable
	case errors.Is(err, oracle.ErrPromotionNotStandby),
		errors.Is(err, oracle.ErrPromotionDiverged),
		errors.Is(err, oracle.ErrPromotionNothingPending),
		errors.Is(err, promotion.ErrPromotionPending):
		return http.StatusConflict
	case errors.Is(err, promotion.ErrInvalidRecord),
		errors.Is(err, promotion.ErrReplay),
		errors.Is(err, promotion.ErrStaleRecord),
		errors.Is(err, promotion.ErrWrongNetwork),
		errors.Is(err, promotion.ErrEpochZero):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}
