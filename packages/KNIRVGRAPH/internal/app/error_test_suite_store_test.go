package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/grading"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
)

// suiteStoreKV is an in-memory locator.KV. A missing key is an error, as in
// both KNIRVGRAPH storage backends.
type suiteStoreKV struct{ m map[string][]byte }

func (k *suiteStoreKV) Put(key, value []byte) error {
	k.m[string(key)] = append([]byte(nil), value...)
	return nil
}

func (k *suiteStoreKV) Get(key []byte) ([]byte, error) {
	v, ok := k.m[string(key)]
	if !ok {
		return nil, errors.New("key not found")
	}
	return v, nil
}

func newSuiteStoreKV() *suiteStoreKV { return &suiteStoreKV{m: map[string][]byte{}} }

// suiteStoreTest is a synthetic contribution; no key or secret is involved.
func suiteStoreTest(i int) locator.ErrorTestCase {
	return locator.ErrorTestCase{
		ID:        fmt.Sprintf("t212-%d", i),
		Input:     fmt.Sprintf("t212 input %d", i),
		Expected:  fmt.Sprintf("t212 answer %d", i),
		Assertion: locator.AssertExact,
		AuthorID:  "t212-author",
	}
}

// contributeN contributes tests 0..n-1 to nodeID and returns the last reply.
func contributeN(t *testing.T, st *locator.ErrorTestSuiteStore, nodeID string, n int) *locator.ErrorTestSuite {
	t.Helper()
	var last *locator.ErrorTestSuite
	for i := 0; i < n; i++ {
		s, err := st.ContributeTest(nodeID, suiteStoreTest(i))
		if err != nil {
			t.Fatalf("contribute %d: %v", i, err)
		}
		last = s
	}
	return last
}

// TestNewErrorTestSuiteStoreSealsAtEight: the store app.go builds seals at
// exactly locator.ErrorTestSuiteSize contributions (D8.1, T-212).
func TestNewErrorTestSuiteStoreSealsAtEight(t *testing.T) {
	st := newErrorTestSuiteStore(newSuiteStoreKV())
	const node = "t212-node-seal"

	seven := contributeN(t, st, node, locator.ErrorTestSuiteSize-1)
	if seven.Status != locator.SuiteCollecting || seven.SuiteHash != "" {
		t.Fatalf("after %d contributions: status %q hash %q, want collecting and no hash", locator.ErrorTestSuiteSize-1, seven.Status, seven.SuiteHash)
	}

	sealed, err := st.ContributeTest(node, suiteStoreTest(locator.ErrorTestSuiteSize-1))
	if err != nil {
		t.Fatalf("contribution %d (the seal): %v", locator.ErrorTestSuiteSize, err)
	}
	if sealed.Status != locator.SuiteSealed {
		t.Fatalf("status = %q, want sealed", sealed.Status)
	}
	if sealed.SuiteHash == "" {
		t.Fatalf("sealed suite has no suite_hash")
	}
	if sealed.HashVersion == 0 {
		t.Fatalf("sealed suite has no suite_hash_version")
	}
	if len(sealed.Tests) != locator.ErrorTestSuiteSize {
		t.Fatalf("sealed suite holds %d tests, want %d", len(sealed.Tests), locator.ErrorTestSuiteSize)
	}

	stored, err := st.Get(node)
	if err != nil {
		t.Fatalf("Get after seal: %v", err)
	}
	if stored.Status != locator.SuiteSealed || stored.SuiteHash != sealed.SuiteHash {
		t.Fatalf("persisted suite = %q/%q, want sealed/%q", stored.Status, stored.SuiteHash, sealed.SuiteHash)
	}
}

// otherBracketEncoder is a deterministic encoder that differs from the
// production one, so the cross-check below can show that verification depends
// on the encoder actually used to seal.
type otherBracketEncoder struct{}

func (otherBracketEncoder) EncodeTestBracket(errorNodeID string, position int, tc locator.ErrorTestCase) ([locator.BracketSize]byte, error) {
	var b [locator.BracketSize]byte
	b[0] = byte(position + 1)
	copy(b[1:], tc.Input)
	return b, nil
}

// TestErrorTestSuiteStoreSealVerifiesOnBackendPath is the seal/verify
// cross-check: a suite sealed by the store app.go builds is accepted by the
// exact call backend_server makes to verify and grade sealed suites
// (cmd/backend_server/candidate_grading_wiring.go:
// grading.GradeVerified(grading.NewNRVBracketEncoder(), sealedSuite, outputs)).
func TestErrorTestSuiteStoreSealVerifiesOnBackendPath(t *testing.T) {
	st := newErrorTestSuiteStore(newSuiteStoreKV())
	const node = "t212-node-verify"
	contributeN(t, st, node, locator.ErrorTestSuiteSize)

	suite, err := st.Get(node)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	raw, err := json.Marshal(suite)
	if err != nil {
		t.Fatalf("marshal sealed suite: %v", err)
	}

	outputs := map[string]string{}
	for i := 0; i < locator.ErrorTestSuiteSize; i++ {
		tc := suiteStoreTest(i)
		outputs[tc.ID] = tc.Expected
	}
	report, err := grading.GradeVerified(grading.NewNRVBracketEncoder(), raw, outputs)
	if err != nil {
		t.Fatalf("backend verify path refused a KNIRVGRAPH-sealed suite: %v", err)
	}
	if !report.AllPassed || report.Passed != locator.ErrorTestSuiteSize || report.SuiteHash != suite.SuiteHash {
		t.Fatalf("grade report = passed %d/%d all=%v hash %q, want %d/%d all=true hash %q",
			report.Passed, report.Total, report.AllPassed, report.SuiteHash,
			locator.ErrorTestSuiteSize, locator.ErrorTestSuiteSize, suite.SuiteHash)
	}

	// The check is real: a different encoder refuses the same suite.
	if _, err := grading.GradeVerified(otherBracketEncoder{}, raw, outputs); !errors.Is(err, locator.ErrSuiteHashMismatch) {
		t.Fatalf("verify with a different encoder: err = %v, want ErrSuiteHashMismatch", err)
	}
}

// TestErrorTestSuiteStoreWithoutEncoderStillRefuses: a store built without
// WithBracketEncoder keeps failing closed (nil-encoder behaviour unchanged):
// the seal is refused and the first seven tests stay persisted, collecting.
func TestErrorTestSuiteStoreWithoutEncoderStillRefuses(t *testing.T) {
	st := locator.NewErrorTestSuiteStore(newSuiteStoreKV())
	const node = "t212-node-noenc"
	contributeN(t, st, node, locator.ErrorTestSuiteSize-1)

	if _, err := st.ContributeTest(node, suiteStoreTest(locator.ErrorTestSuiteSize-1)); !errors.Is(err, locator.ErrNoBracketEncoder) {
		t.Fatalf("seal without an encoder: err = %v, want ErrNoBracketEncoder", err)
	}
	stored, err := st.Get(node)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stored.Status != locator.SuiteCollecting || stored.SuiteHash != "" || len(stored.Tests) != locator.ErrorTestSuiteSize-1 {
		t.Fatalf("suite without encoder = %q, hash %q, %d tests; want collecting, no hash, %d tests",
			stored.Status, stored.SuiteHash, len(stored.Tests), locator.ErrorTestSuiteSize-1)
	}
}
