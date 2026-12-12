package routes

import (
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle"
)

// Q506 T1: the ticket request's max spend as max_spend_base_units (decimal string)
// next to the old max_spend_nrn (a uint64 read as BASE UNITS). Every request here
// names an UNKNOWN hold, so the status shows how far it got: 400 = refused while
// reading the request, 422 = refused at the signed-field width, 404 = it passed
// every request check and only the hold lookup failed.

const baseUnitsHead = `"hold_id":"spend:nope","ticket_id":"tkt-1","resource":"knirv://cortex/c1/stem/s1","action":"invoke","holder_pubkey":"02aa","audience":"gateway","max_uses":1`

func ticketWith(extra string) string { return `{` + baseUnitsHead + extra + `}` }

func wholeNRNInBaseUnits(t *testing.T, whole int64) string {
	t.Helper()
	dec := newTestOracleWithMode(t, oracle.ModeActive).GetNRNToken().Decimals()
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(dec)), nil)
	return new(big.Int).Mul(big.NewInt(whole), scale).String()
}

func TestSpendTicketBaseUnitsFieldsAgreeOrAreRefused(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	cases := []struct {
		name  string
		extra string
		want  int
	}{
		{"legacy only (unchanged)", `,"max_spend_nrn":10`, http.StatusNotFound},
		{"string only", `,"max_spend_base_units":"10"`, http.StatusNotFound},
		{"both agree", `,"max_spend_nrn":10,"max_spend_base_units":"10"`, http.StatusNotFound},
		{"both disagree", `,"max_spend_nrn":10,"max_spend_base_units":"11"`, http.StatusBadRequest},
		{"explicit legacy zero vs 5", `,"max_spend_nrn":0,"max_spend_base_units":"5"`, http.StatusBadRequest},
		{"legacy 5 vs explicit zero string", `,"max_spend_nrn":5,"max_spend_base_units":"0"`, http.StatusBadRequest},
		{"string zero", `,"max_spend_base_units":"0"`, http.StatusBadRequest},
		{"neither present", ``, http.StatusBadRequest},
		{"string as a JSON number", `,"max_spend_base_units":10`, http.StatusBadRequest},
		{"string as a JSON bool", `,"max_spend_base_units":true`, http.StatusBadRequest},
	}
	for _, c := range cases {
		rec := spendPost(mux, spendTicketPath, ticketWith(c.extra), spendTestToken)
		if rec.Code != c.want {
			t.Errorf("%s: status %d, want %d (%s)", c.name, rec.Code, c.want, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), `"signature"`) {
			t.Errorf("%s: a refused request returned a signed ticket", c.name)
		}
	}
}

func TestSpendTicketBaseUnitsMalformedStringsAreRefused(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	for _, s := range []string{
		"", "abc", "-1", "+5", " 5", "5 ", "0x10", "1e3", "01", "00", "1.5", "١٢",
		strings.Repeat("9", 79),
	} {
		body := ticketWith(fmt.Sprintf(`,"max_spend_base_units":%q`, s))
		rec := spendPost(mux, spendTicketPath, body, spendTestToken)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%q: status %d, want 400 (%s)", s, rec.Code, rec.Body.String())
		}
	}
}

// 18 NRN fits the signed ticket's uint64 and reaches the hold lookup; 19 NRN, 2^64
// and 78 digits are well formed but refused with 422 before the hold is read.
func TestSpendTicketBaseUnits18And19NRNBoundary(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	post := func(s string) *httptest.ResponseRecorder {
		return spendPost(mux, spendTicketPath, ticketWith(fmt.Sprintf(`,"max_spend_base_units":%q`, s)), spendTestToken)
	}
	if rec := post(wholeNRNInBaseUnits(t, 18)); rec.Code != http.StatusNotFound {
		t.Fatalf("18 NRN: status %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
	for name, s := range map[string]string{
		"19 NRN":    wholeNRNInBaseUnits(t, 19),
		"100 NRN":   wholeNRNInBaseUnits(t, 100),
		"2^64":      new(big.Int).Add(new(big.Int).SetUint64(1<<63), new(big.Int).SetUint64(1<<63)).String(),
		"78 digits": strings.Repeat("9", 78),
	} {
		rec := post(s)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: status %d, want 422 (%s)", name, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), `"signature"`) {
			t.Errorf("%s: a refused request returned a signed ticket", name)
		}
	}
	// The same 19 NRN sent in the OLD field cannot even be written as a uint64.
	if rec := spendPost(mux, spendTicketPath, ticketWith(`,"max_spend_nrn":`+wholeNRNInBaseUnits(t, 19)), spendTestToken); rec.Code != http.StatusBadRequest {
		t.Errorf("19 NRN in the uint64 field: status %d, want 400", rec.Code)
	}
}
