package network

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"go.uber.org/zap"
)

// testBracketEncoder is a deterministic stand-in for the KNIRVBASE bracket
// encoder. The store needs one to seal a suite; these tests only need sealing to
// succeed and be deterministic.
type testBracketEncoder struct{}

func (testBracketEncoder) EncodeTestBracket(errorNodeID string, position int, tc locator.ErrorTestCase) ([locator.BracketSize]byte, error) {
	var b [locator.BracketSize]byte
	copy(b[0:], []byte(tc.Input))
	b[locator.BracketSize-1] = byte(position)
	copy(b[40:], []byte(errorNodeID))
	return b, nil
}

type testKV struct{ m map[string][]byte }

func (k *testKV) Put(key, value []byte) error { k.m[string(key)] = value; return nil }
func (k *testKV) Get(key []byte) ([]byte, error) {
	if v, ok := k.m[string(key)]; ok {
		return v, nil
	}
	return nil, errors.New("not found")
}

func errorTestRouter() http.Handler {
	rpc := &RPCServer{logger: zap.NewNop()}
	rpc.SetErrorTestSuiteStore(locator.NewErrorTestSuiteStore(&testKV{m: map[string][]byte{}}).WithBracketEncoder(testBracketEncoder{}))
	r := mux.NewRouter()
	rpc.registerErrorTestRoutes(r)
	return r
}

func doJSON(t *testing.T, h http.Handler, method, path, token string, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	if token != "" {
		req.Header.Set("X-KNIRV-Internal-Token", token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestErrorTestRoutesContributeSealGrade(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	h := errorTestRouter()

	tc := map[string]string{"id": "t1", "input": "in", "expected": "out", "author_id": "dev-1"}
	if rec := doJSON(t, h, "POST", "/graph/errors/e1/tests", "", tc); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}
	for i := 1; i <= locator.ErrorTestSuiteSize; i++ {
		tc := map[string]string{"id": fmt.Sprintf("t%d", i), "input": fmt.Sprintf("in %d", i), "expected": fmt.Sprintf("out %d", i), "author_id": "dev-1"}
		if rec := doJSON(t, h, "POST", "/graph/errors/e1/tests", "secret", tc); rec.Code != http.StatusCreated {
			t.Fatalf("contribution %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}

	rec := doJSON(t, h, "GET", "/graph/errors/e1/tests", "", nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "out 1") {
		t.Fatalf("public view must succeed and omit expected values: %d %s", rec.Code, rec.Body.String())
	}
	var pub locator.PublicErrorTestSuite
	_ = json.Unmarshal(rec.Body.Bytes(), &pub)
	if pub.Status != locator.SuiteSealed || pub.SuiteHash == "" {
		t.Fatalf("expected a sealed suite, got %+v", pub)
	}

	outputs := map[string]string{}
	for i := 1; i <= locator.ErrorTestSuiteSize; i++ {
		outputs[fmt.Sprintf("t%d", i)] = fmt.Sprintf("out %d", i)
	}
	if rec := doJSON(t, h, "POST", "/graph/errors/e1/tests/grade", "", map[string]interface{}{"outputs": outputs}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("grading must be internal-only, got %d", rec.Code)
	}
	rec = doJSON(t, h, "POST", "/graph/errors/e1/tests/grade", "secret", map[string]interface{}{"suite_hash": "stale", "outputs": outputs})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected a stale suite hash to conflict, got %d", rec.Code)
	}
	rec = doJSON(t, h, "POST", "/graph/errors/e1/tests/grade", "secret", map[string]interface{}{"suite_hash": pub.SuiteHash, "outputs": outputs})
	var report locator.GradeReport
	_ = json.Unmarshal(rec.Body.Bytes(), &report)
	if rec.Code != http.StatusOK || !report.AllPassed {
		t.Fatalf("expected all 8 to pass: %d %s", rec.Code, rec.Body.String())
	}
}
