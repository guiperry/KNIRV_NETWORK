package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/economics"
	"go.uber.org/zap"
)

// The internal fee route passes the caller's reason through to the collector,
// so the stored fee receipt carries the metered reference (rental hour).
func TestInternalFeeCollectStoresReasonAsReceiptReference(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "internal-tok")
	oracleInstance := newTestOracle(t)
	router := NewOracleRoutes(oracleInstance, zap.NewNop())
	mux := http.NewServeMux()
	router.RegisterRoutes(mux)

	payer := oracleInstance.GetNRNToken().Owner().String()
	reason := "dve_rental_hour:rental-1:start:1767225600"
	body := `{"from":"` + payer + `","fee_type":"dve_rental_hour","amount":"1000000","reason":"` + reason + `"}`
	req := httptest.NewRequest(http.MethodPost, "/oracle/v3/token/fee/internal", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-KNIRV-Internal-Token", "internal-tok")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}

	history := oracleInstance.GetEconomicsEngine().GetFeeCollector().GetFeeHistory(0)
	if len(history) != 1 {
		t.Fatalf("collector history has %d entries, want 1", len(history))
	}
	if history[0].Reference != reason || history[0].FeeType != economics.FeeTypeDVERentalHour {
		t.Fatalf("entry = %+v, want reference %q and fee type %q", history[0], reason, economics.FeeTypeDVERentalHour)
	}
}
