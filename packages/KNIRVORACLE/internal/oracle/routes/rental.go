package routes

// Lease (rental) routes on the root (M8-1, OR side). They mount the persisted
// rental store (rental/store.go, Q409) and the token's rental primitives
// (token/bond.go RentalDepositHold, token/spendhold.go SpendHold, token/rental.go
// EndRental) over HTTP:
//
//	POST /oracle/v3/rental/open  open a lease: escrow the renter-signed deposit,
//	                             optionally open the lease's spend hold, then
//	                             record the lease
//	POST /oracle/v3/rental/end   end a lease: return the deposit to the renter,
//	                             close the spend hold (uncaptured remainder back to
//	                             the renter), then record the lease as ended
//	GET  /oracle/v3/rental/{id}  read a lease record
//
// Usage is charged against the lease's spend hold through the existing
// /oracle/v3/spend/capture route, which needs a well-formed delivery receipt id
// (Q487: one capture per call id, a receipt id cannot be reused). These routes add
// no fee, price or split: ending a lease collects nothing (token/rental.go).
//
// All three are gated by the internal service token, like the spend routes. The
// renter's own signature on each hold is still verified by the token, so the
// service cannot escrow funds the renter did not sign for. Every refusal happens
// before money moves where it can (unknown lease, reused hold, mismatched
// renter), and a store that cannot be opened or written fails the request
// (fail closed); a failed open leaves only idempotent, retryable holds.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	signing "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/rental"
)

// rentalStoreHolder opens the rental store once per OracleRoutes.
type rentalStoreHolder struct {
	mu    sync.Mutex
	store *rental.Store
}

// rentalStore returns the persisted rental store, opening it on first use. An
// error is returned (and the route fails closed) when the file cannot be read.
func (r *OracleRoutes) rentalStore() (*rental.Store, error) {
	r.rentals.mu.Lock()
	defer r.rentals.mu.Unlock()
	if r.rentals.store != nil {
		return r.rentals.store, nil
	}
	s, err := rental.Open(r.oracle.RentalStorePath())
	if err != nil {
		return nil, err
	}
	r.rentals.store = s
	return s, nil
}

// rentalView is the JSON form of a lease record.
type rentalView struct {
	RentalID    string        `json:"rental_id"`
	HoldID      string        `json:"deposit_hold_id"`
	SpendHoldID string        `json:"spend_hold_id,omitempty"`
	Operator    string        `json:"operator"`
	Status      rental.Status `json:"status"`
	CreatedAt   int64         `json:"created_at"`
	ReleasedAt  int64         `json:"released_at"`
}

func viewRental(rec *rental.Rental) rentalView {
	return rentalView{
		RentalID:    rec.ID,
		HoldID:      rec.HoldID,
		SpendHoldID: rec.SpendHoldID,
		Operator:    rec.Operator,
		Status:      rec.Status,
		CreatedAt:   rec.CreatedAt,
		ReleasedAt:  rec.ReleasedAt,
	}
}

// handleRentalOpen opens a lease. The body carries the lease id, the renter-signed
// deposit hold (its id must carry the token's "rental:" prefix) and, optionally,
// the lease's spend hold (connection id, hold id = the connection's derived nonce,
// renter-signed hold). Order: refusals that need no money first, then the deposit,
// then the spend hold, then the record. Repeating the same open is idempotent.
func (r *OracleRoutes) handleRentalOpen(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !r.checkInternalServiceToken(w, req) {
		return
	}
	var body struct {
		RentalID         string           `json:"rental_id"`
		DepositHoldID    string           `json:"deposit_hold_id"`
		DepositHold      signing.BondHold `json:"deposit_hold"`
		DepositSignature string           `json:"deposit_signature"`
		ConnectionID     string           `json:"connection_id,omitempty"`
		SpendHoldID      string           `json:"spend_hold_id,omitempty"`
		SpendHold        signing.BondHold `json:"spend_hold"`
		SpendSignature   string           `json:"spend_signature,omitempty"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		http.Error(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.RentalID) == "" {
		http.Error(w, "rental_id is required", http.StatusBadRequest)
		return
	}
	if body.DepositHoldID == "" {
		http.Error(w, "deposit_hold_id is required", http.StatusBadRequest)
		return
	}
	var depositSigned signing.SignedMessage
	if err := json.Unmarshal([]byte(body.DepositSignature), &depositSigned); err != nil {
		http.Error(w, fmt.Sprintf("Invalid deposit signature: %v", err), http.StatusBadRequest)
		return
	}
	withSpend := body.SpendHoldID != "" || body.ConnectionID != ""
	var spendSigned signing.SignedMessage
	if withSpend {
		if strings.TrimSpace(body.ConnectionID) == "" || body.SpendHoldID == "" {
			http.Error(w, "connection_id and spend_hold_id are required together", http.StatusBadRequest)
			return
		}
		if body.SpendHold.Operator != body.DepositHold.Operator {
			http.Error(w, "spend hold and deposit hold must belong to the same renter", http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal([]byte(body.SpendSignature), &spendSigned); err != nil {
			http.Error(w, fmt.Sprintf("Invalid spend signature: %v", err), http.StatusBadRequest)
			return
		}
	}

	store, err := r.rentalStore()
	if err != nil {
		http.Error(w, fmt.Sprintf("rental store unavailable: %v", err), http.StatusServiceUnavailable)
		return
	}
	// A repeat of the same open answers with the recorded lease; a different lease
	// under the same id, or a hold that already backed a lease, is refused before
	// any escrow moves.
	if rec, err := store.Get(body.RentalID); err == nil {
		if rec.HoldID == body.DepositHoldID && rec.SpendHoldID == body.SpendHoldID && rec.Operator == body.DepositHold.Operator {
			respondJSON(w, http.StatusOK, viewRental(rec))
			return
		}
		http.Error(w, "rental_id already records a different lease", http.StatusConflict)
		return
	}
	if store.HoldUsed(body.DepositHoldID) || (withSpend && store.HoldUsed(body.SpendHoldID)) {
		http.Error(w, "hold already backs a lease", http.StatusConflict)
		return
	}

	tok := r.oracle.GetNRNToken()
	// A new lease opens its own spend hold (T-235 v2.1-R6): a spend hold id the
	// token already knows under another class was opened by another path, so it is
	// refused before any escrow moves. A stem_rental hold with this id is a retry
	// after a failed lease write (holds opened, record not written): the token's
	// exact-replay rule below accepts it only for the same signed terms.
	if withSpend {
		if sh, err := tok.GetSpendHold(body.SpendHoldID); err == nil && sh.Class != ledger.SpendClassStemRental {
			http.Error(w, "spend hold already exists and was not opened by this lease", http.StatusConflict)
			return
		}
	}
	now := time.Now()
	if err := tok.RentalDepositHold(body.DepositHoldID, body.DepositHold, depositSigned, now); err != nil {
		http.Error(w, fmt.Sprintf("Rental deposit failed: %v", err), http.StatusBadRequest)
		return
	}
	if withSpend {
		if err := tok.SpendHoldForClass(body.ConnectionID, body.SpendHoldID, ledger.SpendClassStemRental, body.SpendHold, spendSigned, now); err != nil {
			http.Error(w, fmt.Sprintf("Rental spend hold failed: %v", err), spendHoldStatus(err))
			return
		}
	}
	spendID := ""
	if withSpend {
		spendID = body.SpendHoldID
	}
	if err := store.CreateWithSpendHold(body.RentalID, body.DepositHoldID, spendID, body.DepositHold.Operator, now); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, rental.ErrRentalExists) || errors.Is(err, rental.ErrHoldInUse) {
			status = http.StatusConflict
		}
		http.Error(w, fmt.Sprintf("Rental record failed: %v", err), status)
		return
	}
	rec, err := store.Get(body.RentalID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Rental record failed: %v", err), http.StatusInternalServerError)
		return
	}
	respondJSON(w, http.StatusOK, viewRental(rec))
}

// handleRentalEnd ends a lease: the token returns the deposit and closes the spend
// hold as one atomic, idempotent batch, then the record is marked ended. Repeating
// it is a no-op. An unknown lease is not found and moves nothing.
func (r *OracleRoutes) handleRentalEnd(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !r.checkInternalServiceToken(w, req) {
		return
	}
	var body struct {
		RentalID string `json:"rental_id"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		http.Error(w, fmt.Sprintf("Invalid request: %v", err), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.RentalID) == "" {
		http.Error(w, "rental_id is required", http.StatusBadRequest)
		return
	}
	store, err := r.rentalStore()
	if err != nil {
		http.Error(w, fmt.Sprintf("rental store unavailable: %v", err), http.StatusServiceUnavailable)
		return
	}
	if err := store.End(body.RentalID, r.oracle.GetNRNToken(), time.Now()); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, rental.ErrUnknownRental) {
			status = http.StatusNotFound
		}
		http.Error(w, fmt.Sprintf("Rental end failed: %v", err), status)
		return
	}
	rec, err := store.Get(body.RentalID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Rental record failed: %v", err), http.StatusInternalServerError)
		return
	}
	respondJSON(w, http.StatusOK, viewRental(rec))
}

// handleRentalGet returns one lease record.
func (r *OracleRoutes) handleRentalGet(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !r.checkInternalServiceToken(w, req) {
		return
	}
	id := strings.TrimPrefix(req.URL.Path, "/oracle/v3/rental/")
	if id == "" || strings.Contains(id, "/") {
		http.Error(w, "rental id is required", http.StatusBadRequest)
		return
	}
	store, err := r.rentalStore()
	if err != nil {
		http.Error(w, fmt.Sprintf("rental store unavailable: %v", err), http.StatusServiceUnavailable)
		return
	}
	rec, err := store.Get(id)
	if err != nil {
		if errors.Is(err, rental.ErrUnknownRental) {
			http.Error(w, "unknown rental", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	respondJSON(w, http.StatusOK, viewRental(rec))
}
