package routes

import (
	"net/http"
	"strings"
	"testing"
)

// M3-3 (b) follow-up: the ticket route must never sign a ticket whose max spend
// or max uses is zero, whether the field is sent as 0 or left out (the JSON
// default). Each request is refused with 400 and the response is not a signed
// ticket. The hold id is unknown, so a 400 (not 404) also shows that the shape
// check runs before the hold is read.
func TestSpendTicketRefusesZeroOrAbsentMaxSpendAndUses(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", spendTestToken)
	mux := spendTestMux(t)
	const head = `"hold_id":"spend:nope","ticket_id":"tkt-1","resource":"knirv://cortex/c1/stem/s1","action":"invoke","holder_pubkey":"02aa","audience":"gateway"`
	bad := map[string]string{
		"max_spend_nrn zero":     `{` + head + `,"max_spend_nrn":0,"max_uses":1}`,
		"max_spend_nrn absent":   `{` + head + `,"max_uses":1}`,
		"max_uses zero":          `{` + head + `,"max_spend_nrn":10,"max_uses":0}`,
		"max_uses absent":        `{` + head + `,"max_spend_nrn":10}`,
		"both absent":            `{` + head + `}`,
		"both zero":              `{` + head + `,"max_spend_nrn":0,"max_uses":0}`,
		"max_spend_nrn negative": `{` + head + `,"max_spend_nrn":-1,"max_uses":1}`,
		"max_spend_nrn string":   `{` + head + `,"max_spend_nrn":"10","max_uses":1}`,
	}
	for name, body := range bad {
		rec := spendPost(mux, spendTicketPath, body, spendTestToken)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400 (%s)", name, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), `"signature"`) || strings.Contains(rec.Body.String(), `"ticket"`) {
			t.Errorf("%s: refused request returned a signed ticket: %s", name, rec.Body.String())
		}
	}
	// A positive max spend and max uses on the same unknown hold gets past the
	// shape check and is refused as an unknown hold (404), so the 400s above are
	// from the zero/absent fields and nothing else.
	good := `{` + head + `,"max_spend_nrn":10,"max_uses":1}`
	if rec := spendPost(mux, spendTicketPath, good, spendTestToken); rec.Code != http.StatusNotFound {
		t.Fatalf("positive max spend and uses on an unknown hold: status %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
}
