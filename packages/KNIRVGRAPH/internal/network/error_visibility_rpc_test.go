package network

import (
	"encoding/json"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"go.uber.org/zap"
)

// visRouter serves the commit route, the public error listing, and the vector
// route, backed by one locator system.
func visRouter(t *testing.T) (http.Handler, *locator.LocatorSystem) {
	t.Helper()
	return visRouterWith(t, acceptTestCommitSignature)
}

// visRouterWith is visRouter with the error-commit verifier chosen by the test.
func visRouterWith(t *testing.T, verify ErrorCommitVerifyFunc) (http.Handler, *locator.LocatorSystem) {
	t.Helper()
	sys := locator.NewLocatorSystem("test-peer", nil)
	sys.SetVisibilityVerifier(acceptTestCommitSignature)
	rpc := &RPCServer{logger: zap.NewNop(), nrvSystem: sys}
	rpc.SetErrorCommitVerifier(verify)
	r := mux.NewRouter()
	handleLocatorRoute(r, zap.NewNop(), "/errors/commit", rpc.createErrorCommit, "POST")
	handleLocatorRoute(r, zap.NewNop(), "/errors", rpc.getAllErrors, "GET")
	handleLocatorRoute(r, zap.NewNop(), "/vectors", rpc.getAllVectors, "GET")
	return r, sys
}

// visCommit is a commit with an optional visibility, signed as "cli".
func visCommit(t *testing.T, desc, visibility string) map[string]interface{} {
	t.Helper()
	errCtx := map[string]interface{}{"exit_code": float64(1)}
	claim := errorNodeCommitClaim{ErrorType: "crash", Description: desc, Context: errCtx, Severity: 1, Visibility: visibility}
	root, err := errorNodeCommitRoot(claim)
	if err != nil {
		t.Fatal(err)
	}
	commit := map[string]interface{}{
		"schema_version": ErrorNodeCommitSchema, "error_type": "crash", "description": desc,
		"context": errCtx, "severity": 1, "error_root": root,
		"signer_id": "cortex-a", "signing_key_id": "cortex-a", "signature": testCommitSignature,
	}
	if visibility != "" {
		commit["visibility"] = visibility
	}
	return commit
}

func get(t *testing.T, h http.Handler, path string, headers map[string]string) string {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// The default for a commit is private: the public listing leaves it out, and the
// commit reply does not echo the node.
func TestCommitDefaultPrivateHiddenFromPublicListingAndReply(t *testing.T) {
	h, _ := visRouter(t)
	rec := doJSON(t, h, "POST", "/graph/errors/commit", "", visCommit(t, "private failure", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("commit: %d %s", rec.Code, rec.Body.String())
	}
	var reply map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if _, echoed := reply["error_node"]; echoed {
		t.Fatalf("private node echoed to the committer: %s", rec.Body.String())
	}
	if strings.Contains(get(t, h, "/graph/errors", nil), "private failure") {
		t.Fatal("private node listed publicly")
	}
}

// An explicit public commit is listed, and its reply carries the node.
func TestCommitExplicitPublicListedAndEchoed(t *testing.T) {
	h, _ := visRouter(t)
	rec := doJSON(t, h, "POST", "/graph/errors/commit", "", visCommit(t, "public failure", "public"))
	if rec.Code != http.StatusOK {
		t.Fatalf("commit: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "error_node") {
		t.Fatalf("public node not echoed: %s", rec.Body.String())
	}
	if !strings.Contains(get(t, h, "/graph/errors", nil), "public failure") {
		t.Fatal("public node missing from the public listing")
	}
}

// An unknown visibility is refused at the commit.
func TestCommitBadVisibilityRefused(t *testing.T) {
	h, _ := visRouter(t)
	rec := doJSON(t, h, "POST", "/graph/errors/commit", "", visCommit(t, "bad vis", "secret"))
	if rec.Code == http.StatusOK {
		t.Fatalf("bad visibility accepted: %s", rec.Body.String())
	}
}

// The internal token reads the full record, private nodes included.
func TestInternalTokenSeesPrivateNode(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "test-internal-token-value")
	h, _ := visRouter(t)
	doJSON(t, h, "POST", "/graph/errors/commit", "", visCommit(t, "internal only failure", ""))
	body := get(t, h, "/graph/errors", map[string]string{"X-KNIRV-Internal-Token": "test-internal-token-value"})
	if !strings.Contains(body, "internal only failure") {
		t.Fatalf("internal caller did not see the private node: %s", body)
	}
	if strings.Contains(get(t, h, "/graph/errors", map[string]string{"X-KNIRV-Internal-Token": "wrong"}), "internal only failure") {
		t.Fatal("a wrong token read a private node")
	}
}

// The vector index does not hand out a vector for a private node to a public caller.
func TestVectorRouteHidesPrivateNode(t *testing.T) {
	h, sys := visRouter(t)
	doJSON(t, h, "POST", "/graph/errors/commit", "", visCommit(t, "vector probe private", ""))
	doJSON(t, h, "POST", "/graph/errors/commit", "", visCommit(t, "vector probe public", "public"))
	var privID, pubID string
	for _, n := range sys.GetAllErrorNodes() {
		switch n.Description {
		case "vector probe private":
			privID = n.Id
		case "vector probe public":
			pubID = n.Id
		}
	}
	if privID == "" || pubID == "" {
		t.Fatalf("setup: ids private=%q public=%q", privID, pubID)
	}
	if !strings.Contains(get(t, h, "/graph/vectors", nil), pubID) {
		t.Fatal("setup: no vector returned for the public node")
	}
	if strings.Contains(get(t, h, "/graph/vectors", nil), privID) {
		t.Fatal("vector route leaked a private node's id")
	}
	if !strings.Contains(get(t, h, "/graph/vectors", map[string]string{"X-KNIRV-Internal-Token": "x"}), pubID) {
		t.Fatal("public vector hidden from a caller")
	}
}
