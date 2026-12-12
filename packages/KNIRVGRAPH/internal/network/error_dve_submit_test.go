package network

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"

	"github.com/gorilla/mux"
	"go.uber.org/zap"
)

func dveSubmitRouter(t *testing.T) (http.Handler, *locator.LocatorSystem) {
	t.Helper()
	sys := locator.NewLocatorSystem("peer", nil)
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: sys}
	r := mux.NewRouter()
	r.HandleFunc("/graph/errors/dve", rpc.submitDVEError).Methods("POST")
	return r, sys
}

func postDVE(t *testing.T, h http.Handler, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/graph/errors/dve", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-KNIRV-Internal-Token", token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const dveBody = `{"dve_id":"dve-%s","error_type":"crash","description":"nil pointer in parser.go","severity":2}`

func TestDVESubmitOriginatorThenWitness(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h, sys := dveSubmitRouter(t)

	rec := postDVE(t, h, "secret", strings.Replace(dveBody, "%s", "a", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("first: %d %s", rec.Code, rec.Body.String())
	}
	var first dveErrorSubmitResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if first.Role != "originator" || first.Outcome != "created" || first.FailureCount != 1 {
		t.Fatalf("first response: %+v", first)
	}

	rec = postDVE(t, h, "secret", strings.Replace(dveBody, "%s", "b", 1))
	var second dveErrorSubmitResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	if second.Role != "witness" || second.FailureCount != 2 || second.OriginatorDVEID != "dve-a" {
		t.Fatalf("witness response: %+v", second)
	}
	if second.ErrorNode.Id != first.ErrorNode.Id {
		t.Fatal("witness resolved to a different node")
	}
	if len(sys.GetAllErrorNodes()) != 1 {
		t.Fatal("two DVEs must share one node")
	}
}

func TestDVESubmitRefusesWithoutTokenOrDVE(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h, sys := dveSubmitRouter(t)
	if rec := postDVE(t, h, "", strings.Replace(dveBody, "%s", "a", 1)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d, want 401", rec.Code)
	}
	if rec := postDVE(t, h, "secret", `{"error_type":"crash","description":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("no dve_id: %d, want 400", rec.Code)
	}
	if rec := postDVE(t, h, "secret", strings.Replace(dveBody, "%s", "a b", 1)); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed dve_id: %d, want 400", rec.Code)
	}
	if len(sys.GetAllErrorNodes()) != 0 {
		t.Fatal("refused submissions must not create nodes")
	}
}

func TestDVESubmitRefusesSourceWithUnknownField(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h, _ := dveSubmitRouter(t)
	body := `{"dve_id":"dve-a","error_type":"crash","description":"x","source_ref":{"path":"a.go","code":"secret()"}}`
	if rec := postDVE(t, h, "secret", body); rec.Code != http.StatusBadRequest {
		t.Fatalf("source with a free-text field: %d, want 400", rec.Code)
	}
}

func TestDVESubmitResponseHasNoSourceOrPrivateFields(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h, _ := dveSubmitRouter(t)
	body := `{"dve_id":"dve-a","error_type":"crash","description":"x","source_ref":{"project_id":"proj-private","path":"secret/a.go"}}`
	rec := postDVE(t, h, "secret", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("submit: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "proj-private") || strings.Contains(rec.Body.String(), "secret/a.go") {
		t.Fatalf("private source leaked in response: %s", rec.Body.String())
	}
}

func TestDVESubmitStripsEveryResolverClaimFromStoredContext(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h, sys := dveSubmitRouter(t)
	claims := map[string]interface{}{"exit_code": float64(1)}
	for _, k := range locator.ResolverContextKeys {
		claims[k] = "attacker"
	}
	payload := map[string]interface{}{
		"dve_id": "dve-claim", "error_type": "dve-claim-crash", "description": "segfault",
		"severity": 1, "context": claims,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if rec := postDVE(t, h, "secret", string(raw)); rec.Code != http.StatusOK {
		t.Fatalf("submit: %d %s", rec.Code, rec.Body.String())
	}
	ctx := storedContext(t, sys, "dve-claim-crash")
	for _, k := range locator.ResolverContextKeys {
		if _, ok := ctx[k]; ok {
			t.Fatalf("resolver claim %q must be stripped on the DVE route: %v", k, ctx)
		}
	}
	if ctx["exit_code"] != float64(1) {
		t.Fatalf("ordinary context must survive on the DVE route: %v", ctx)
	}
}
