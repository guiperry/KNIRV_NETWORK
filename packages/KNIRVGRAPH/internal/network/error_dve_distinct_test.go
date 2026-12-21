package network

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// E1b on the wire: the submit reply carries distinct_dve_count, 1 for the
// originator alone and 2 once a second DVE has hit the same signature.
func TestDVESubmitReplyCarriesDistinctDVECount(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h, _ := dveSubmitRouter(t)

	rec := postDVE(t, h, "secret", strings.Replace(dveBody, "%s", "a", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("first: %d %s", rec.Code, rec.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if got := string(raw["distinct_dve_count"]); got != "1" {
		t.Fatalf("originator reply distinct_dve_count = %q, want 1 (body %s)", got, rec.Body.String())
	}

	rec = postDVE(t, h, "secret", strings.Replace(dveBody, "%s", "b", 1))
	var second dveErrorSubmitResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	if second.DistinctDVECount != 2 || second.FailureCount != 2 || second.Role != "witness" {
		t.Fatalf("witness reply: %+v, want distinct 2, failure_count 2, role witness", second)
	}

	// The same DVE again: failure_count may not move inside the window and the
	// distinct count stays 2.
	rec = postDVE(t, h, "secret", strings.Replace(dveBody, "%s", "b", 1))
	var repeat dveErrorSubmitResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &repeat); err != nil {
		t.Fatal(err)
	}
	if repeat.DistinctDVECount != 2 {
		t.Fatalf("repeat reply distinct = %d, want 2", repeat.DistinctDVECount)
	}
	if repeat.FailureCount != 2 {
		t.Fatalf("same-DVE repeat inside window: failure_count = %d, want 2 (unchanged)", repeat.FailureCount)
	}
}
