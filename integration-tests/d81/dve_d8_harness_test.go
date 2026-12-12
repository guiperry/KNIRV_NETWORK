package d81

// This package is the self-contained D8.1 harness. It exercises the backend's
// D8 HTTP contract against an in-process fake (fake_backend_test.go) served by
// httptest, so it compiles and runs ALONE:
//
//	cd KNIRV_NETWORK/integration-tests && go test -count=1 ./d81/
//
// stdlib only, no env vars, no external ports and no localhost services, and
// go.mod is untouched. It moves the harness of
// scratch/T209_U29_v3/b/integration-tests/dve_d8_harness_test.go out of the
// integration_tests package, which does not compile (cross_component_test.go:394).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// d8Env is the D8 harness environment: an HTTP client for the in-process fake.
type d8Env struct {
	backend string
	token   string
	dveA    string
	dveB    string
	client  *http.Client
}

func d8NewEnv(t *testing.T, fb *fakeBackend) *d8Env {
	t.Helper()
	return &d8Env{
		backend: fb.server.URL,
		token:   fakeToken,
		dveA:    fb.dveA,
		dveB:    fb.dveB,
		client:  &http.Client{Timeout: 10 * time.Second},
	}
}

func (e *d8Env) do(t *testing.T, method, path string, body []byte) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, e.backend+path, rdr)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		t.Fatalf("%s %s: read: %v", method, path, err)
	}
	return resp.StatusCode, out
}

type d8NodeReply struct {
	DVEID       string `json:"dve_id"`
	ErrorNodeID string `json:"error_node_id"`
	Role        string `json:"role"`
	ErrorNodes  []struct {
		DVEID       string `json:"dve_id"`
		ErrorNodeID string `json:"error_node_id"`
		Role        string `json:"role"`
		NodeStatus  string `json:"node_status,omitempty"`
	} `json:"error_nodes"`
}

// d8Envelope is the SupervisorTeamAPIResponse shape every sendJSON reply uses
// (supervisor_team_handlers.go:32-36): {success, data, message, timestamp}.
type d8Envelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error,omitempty"`
	Message string          `json:"message,omitempty"`
}

type d8SuiteReply struct {
	ErrorNodeID string `json:"error_node_id"`
	Status      string `json:"status"`
	Required    int    `json:"required"`
	Version     int    `json:"version"`
	SuiteHash   string `json:"suite_hash,omitempty"`
	Tests       []struct {
		ID string `json:"id"`
	} `json:"tests"`
}

// d8DecodeData unwraps the sendJSON envelope and decodes data into v.
// R1: the live suite reply is {success, data:<suite>}, so a direct decode into
// the suite struct would leave Status "".
func d8DecodeData(t *testing.T, body []byte, v interface{}) {
	t.Helper()
	var env d8Envelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("envelope: %v (%s)", err, body)
	}
	if !env.Success {
		t.Fatalf("envelope success=false: %s", body)
	}
	if len(env.Data) == 0 {
		t.Fatalf("envelope has no data: %s", body)
	}
	if err := json.Unmarshal(env.Data, v); err != nil {
		t.Fatalf("data: %v (%s)", err, body)
	}
}

// d8RunTag is the per-run suffix. The graph signature covers error_type +
// description only (error_signature.go:46-53), so a per-run description avoids
// rerun collisions (sealed suite, pre-existing B row). Base36 keeps it out of
// the long-hex normalisation.
func d8RunTag() string {
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}

func d8SubmitBody(runTag string) []byte {
	return []byte(fmt.Sprintf(`{"error_type":"d8-harness","description":"synthetic D8 harness error run-%s","severity":1,"context":{"harness":"d8"}}`, runTag))
}

// d8SubmitNode submits one synthetic error for DVE A and checks the reply.
func d8SubmitNode(t *testing.T, e *d8Env, submit []byte) d8NodeReply {
	t.Helper()
	code, body := e.do(t, http.MethodPost, "/api/dves/"+e.dveA+"/error-nodes", submit)
	if code != http.StatusOK {
		t.Fatalf("submit for DVE A: status %d body %s", code, body)
	}
	var created d8NodeReply
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("submit reply: %v (%s)", err, body)
	}
	if created.ErrorNodeID == "" || created.DVEID == "" {
		t.Fatalf("submit reply has no node/dve id: %s", body)
	}
	if created.Role != "originator" && created.Role != "witness" {
		t.Fatalf("submit role = %q, want originator or witness", created.Role)
	}
	return created
}

// d8Contribute posts n accepted test contributions and returns the count and
// the last suite reply. Anything but 201 fails here first.
func d8Contribute(t *testing.T, e *d8Env, nodeID, runTag string, n int) (int, d8SuiteReply) {
	t.Helper()
	var last d8SuiteReply
	for i := 0; i < n; i++ {
		tc := []byte(fmt.Sprintf(`{"id":"d8-%s-%02d","name":"d8 %02d","input":"in-%02d","expected":"out-%02d","assertion":"exact"}`, runTag, i, i, i, i))
		code, body := e.do(t, http.MethodPost, "/api/error-node-tests/"+nodeID, tc)
		if code != http.StatusCreated {
			t.Fatalf("contribute %d: status %d body %s", i+1, code, body)
		}
		d8DecodeData(t, body, &last)
	}
	return n, last
}

// TestD81_Visibility_R4_Negatives covers steps 1-4: DVE A submits and reads
// back its OWN row; DVE B is uniformly empty before hitting it, then sees the
// SAME ErrorNode after the same failure (R4); malformed 400 / oversized 413.
func TestD81_Visibility_R4_Negatives(t *testing.T) {
	e := d8NewEnv(t, newFakeBackend(t))
	submit := d8SubmitBody(d8RunTag())

	// 1. DVE A submits (stages/promotes) one synthetic error.
	created := d8SubmitNode(t, e, submit)

	// 2. A reads the node back: exactly its own row.
	code, body := e.do(t, http.MethodGet, "/api/dves/"+e.dveA+"/error-nodes/"+created.ErrorNodeID, nil)
	if code != http.StatusOK {
		t.Fatalf("DVE A read: status %d body %s", code, body)
	}
	var own d8NodeReply
	if err := json.Unmarshal(body, &own); err != nil {
		t.Fatalf("DVE A read reply: %v (%s)", err, body)
	}
	if len(own.ErrorNodes) != 1 || own.ErrorNodes[0].DVEID != created.DVEID || own.ErrorNodes[0].ErrorNodeID != created.ErrorNodeID {
		t.Fatalf("DVE A own row = %+v, want one row for %s on %s", own.ErrorNodes, created.DVEID, created.ErrorNodeID)
	}

	// 3. DVE B must not see A's row yet: uniform 200 with an empty list.
	//    N2: resolve B's canonical id first; KNIRV_TEST_D8_DVE_B may be a
	//    creation id, another string for the same DVE
	//    (dve_error_node_handlers.go:43-45).
	//    N1: in the live backend B must be owned by the token's user, else
	//    403 (dve_error_node_handlers.go:107-110); the fake registers both.
	bCode, bBody := e.do(t, http.MethodGet, "/api/dves/"+e.dveB+"/error-nodes", nil)
	if bCode != http.StatusOK {
		t.Fatalf("DVE B list: status %d body %s", bCode, bBody)
	}
	var bList d8NodeReply
	if err := json.Unmarshal(bBody, &bList); err != nil {
		t.Fatalf("DVE B list reply: %v (%s)", err, bBody)
	}
	if bList.DVEID == "" {
		t.Fatalf("DVE B list reply has no canonical dve_id: %s", bBody)
	}
	if bList.DVEID == created.DVEID {
		t.Fatalf("DVE B resolves to A's DVE %s: use two different DVEs", bList.DVEID)
	}
	code, body = e.do(t, http.MethodGet, "/api/dves/"+bList.DVEID+"/error-nodes/"+created.ErrorNodeID, nil)
	if code != http.StatusOK {
		t.Fatalf("DVE B read (before): status %d body %s", code, body)
	}
	var other d8NodeReply
	if err := json.Unmarshal(body, &other); err != nil {
		t.Fatalf("DVE B read reply: %v (%s)", err, body)
	}
	// N4: no per-row loop is needed; the per-node list reply holds only B's own
	// dve_id and the path node id, never another DVE's id
	// (dve_error_node_handlers.go:160-170, :190).
	if len(other.ErrorNodes) != 0 {
		t.Fatalf("DVE B saw %d rows before hitting it, want 0 (leak)", len(other.ErrorNodes))
	}

	// 3b. R4: DVE B hits the SAME failure ("DVE B's session sees the
	//     ErrorNode after it hits the same failure", DVE_Connection.md:345).
	//     Same error_type + description = same ErrorNode
	//     (error_signature.go:46-53); B is now a witness on A's node.
	code, body = e.do(t, http.MethodPost, "/api/dves/"+bList.DVEID+"/error-nodes", submit)
	if code != http.StatusOK {
		t.Fatalf("submit for DVE B: status %d body %s", code, body)
	}
	var bCreated d8NodeReply
	if err := json.Unmarshal(body, &bCreated); err != nil {
		t.Fatalf("DVE B submit reply: %v (%s)", err, body)
	}
	if bCreated.ErrorNodeID != created.ErrorNodeID {
		t.Fatalf("DVE B submit got node %s, want the same node %s", bCreated.ErrorNodeID, created.ErrorNodeID)
	}
	if bCreated.Role != "witness" {
		t.Fatalf("DVE B role = %q, want witness (A hit it first)", bCreated.Role)
	}
	code, body = e.do(t, http.MethodGet, "/api/dves/"+bList.DVEID+"/error-nodes/"+created.ErrorNodeID, nil)
	if code != http.StatusOK {
		t.Fatalf("DVE B read (after): status %d body %s", code, body)
	}
	var bAfter d8NodeReply
	if err := json.Unmarshal(body, &bAfter); err != nil {
		t.Fatalf("DVE B read reply (after): %v (%s)", err, body)
	}
	if len(bAfter.ErrorNodes) != 1 || bAfter.ErrorNodes[0].DVEID != bList.DVEID || bAfter.ErrorNodes[0].ErrorNodeID != created.ErrorNodeID {
		t.Fatalf("DVE B own row after = %+v, want one row for %s on %s", bAfter.ErrorNodes, bList.DVEID, created.ErrorNodeID)
	}

	// 4. Negative: a malformed body is 400, an oversized body is 413.
	if code, body = e.do(t, http.MethodPost, "/api/dves/"+e.dveA+"/error-nodes", []byte(`{"error_type":`)); code != http.StatusBadRequest {
		t.Fatalf("malformed submit: status %d, want 400 (%s)", code, body)
	}
	oversized := []byte(`{"error_type":"d8-harness","description":"` + strings.Repeat("x", 70<<10) + `"}`)
	if code, _ = e.do(t, http.MethodPost, "/api/dves/"+e.dveA+"/error-nodes", oversized); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized submit: status %d, want 413", code)
	}
}

// TestD81_SealsAtEight is the T-212 flip of the former known-gap test
// (TestD81_KnownGap_NoBracketEncoder_SealRefused, SUP 12:22 decision (c)).
// KNIRVGRAPH now builds the test-suite store with the NRV bracket encoder
// (internal/app/app.go newErrorTestSuiteStore), so the suite seals at exactly
// 8 contributions (error_test_suite.go:455-458). One author may seal it (no
// distinct-author rule) and every reply is the sendJSON envelope, 201.
func TestD81_SealsAtEight(t *testing.T) {
	e := d8NewEnv(t, newFakeBackend(t))
	runTag := d8RunTag()
	created := d8SubmitNode(t, e, d8SubmitBody(runTag))

	// 5. Contribute 8 tests. Contributions 1-7 stay collecting with no
	//    suite_hash; the 8th seals. N6: every reply is recorded, the 8th
	//    included, so the suite read below compares against the sealed reply.
	var lastSuite d8SuiteReply
	for i := 0; i < 8; i++ {
		tc := []byte(fmt.Sprintf(`{"id":"d8-%s-%02d","name":"d8 %02d","input":"in-%02d","expected":"out-%02d","assertion":"exact"}`, runTag, i, i, i, i))
		code, body := e.do(t, http.MethodPost, "/api/error-node-tests/"+created.ErrorNodeID, tc)
		if code != http.StatusCreated {
			t.Fatalf("contribute %d: status %d body %s", i+1, code, body)
		}
		d8DecodeData(t, body, &lastSuite)
		if i < 7 && (lastSuite.Status != "collecting" || lastSuite.SuiteHash != "") {
			t.Fatalf("after contribution %d: status %q hash %q, want collecting and no hash", i+1, lastSuite.Status, lastSuite.SuiteHash)
		}
	}
	if lastSuite.Status != "sealed" {
		t.Fatalf("after contribution 8: status %q, want sealed", lastSuite.Status)
	}
	if lastSuite.SuiteHash == "" {
		t.Fatalf("sealed suite has no suite_hash after contribution 8")
	}
	if len(lastSuite.Tests) != 8 {
		t.Fatalf("sealed reply holds %d tests, want 8", len(lastSuite.Tests))
	}

	// The suite read returns the same sealed suite and hash.
	code, body := e.do(t, http.MethodGet, "/api/error-node-tests/"+created.ErrorNodeID, nil)
	if code != http.StatusOK {
		t.Fatalf("suite read after the seal: status %d body %s", code, body)
	}
	var suite d8SuiteReply
	d8DecodeData(t, body, &suite)
	if suite.Status != "sealed" || len(suite.Tests) != 8 {
		t.Fatalf("suite read: status %q with %d tests, want sealed with 8", suite.Status, len(suite.Tests))
	}
	if suite.SuiteHash != lastSuite.SuiteHash {
		t.Fatalf("suite read hash %q != sealing reply hash %q", suite.SuiteHash, lastSuite.SuiteHash)
	}

	// A sealed suite takes no 9th contribution.
	tc := []byte(fmt.Sprintf(`{"id":"d8-%s-08","name":"d8 08","input":"in-08","expected":"out-08","assertion":"exact"}`, runTag))
	if code, body = e.do(t, http.MethodPost, "/api/error-node-tests/"+created.ErrorNodeID, tc); code != http.StatusConflict {
		t.Fatalf("contribute 9 to a sealed suite: status %d, want 409: %s", code, body)
	}
}

// TestD81_SuiteRead matches the contributed state: 200 (not 404 once tests
// exist), status equal to the last contribution reply, 7 tests, no suite_hash.
// N3: it is strict, no log-and-continue. TestD81_SealsAtEight covers the
// sealed read; the sealed branch here stays for any caller that seals.
func TestD81_SuiteRead(t *testing.T) {
	e := d8NewEnv(t, newFakeBackend(t))
	runTag := d8RunTag()
	created := d8SubmitNode(t, e, d8SubmitBody(runTag))
	contributed, lastSuite := d8Contribute(t, e, created.ErrorNodeID, runTag, 7)

	code, body := e.do(t, http.MethodGet, "/api/error-node-tests/"+created.ErrorNodeID, nil)
	if code == http.StatusNotFound {
		t.Fatalf("suite read: 404 although %d tests were contributed", contributed)
	}
	if code != http.StatusOK {
		t.Fatalf("suite read: status %d body %s", code, body)
	}
	var suite d8SuiteReply
	d8DecodeData(t, body, &suite)
	if suite.Status != lastSuite.Status {
		t.Fatalf("suite status = %q, want %q (the last contribution reply)", suite.Status, lastSuite.Status)
	}
	if len(suite.Tests) != contributed {
		t.Fatalf("suite holds %d tests, want %d", len(suite.Tests), contributed)
	}
	if suite.Status == "sealed" {
		if suite.SuiteHash == "" {
			t.Fatalf("sealed suite has no suite_hash: %s", body)
		}
		if suite.SuiteHash != lastSuite.SuiteHash {
			t.Fatalf("suite read hash %q != contribution reply hash %q", suite.SuiteHash, lastSuite.SuiteHash)
		}
	} else if suite.SuiteHash != "" {
		t.Fatalf("collecting suite has a suite_hash %q", suite.SuiteHash)
	}
	t.Logf("suite: status=%s required=%d version=%d suite_hash=%q tests=%d", suite.Status, suite.Required, suite.Version, suite.SuiteHash, len(suite.Tests))
}
