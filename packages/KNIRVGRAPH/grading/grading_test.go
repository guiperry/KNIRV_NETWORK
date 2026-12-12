package grading_test

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/grading"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
)

// fixedEncoder is a deterministic bracket encoder: it depends on the node ID,
// the position and the input, as the production encoder does.
type fixedEncoder struct{}

func (fixedEncoder) EncodeTestBracket(nodeID string, position int, tc locator.ErrorTestCase) ([locator.BracketSize]byte, error) {
	var b [locator.BracketSize]byte
	in := sha256.Sum256([]byte(tc.Input))
	copy(b[0:32], in[:])
	binary.BigEndian.PutUint32(b[32:36], uint32(position))
	node := sha256.Sum256([]byte(nodeID))
	copy(b[36:68], node[:])
	return b, nil
}

// sealedFixture returns a sealed suite as JSON, and the outputs that pass it.
func sealedFixture(t *testing.T) (json.RawMessage, map[string]string) {
	t.Helper()
	tests := make([]locator.ErrorTestCase, 0, locator.ErrorTestSuiteSize)
	outputs := map[string]string{}
	for i := 0; i < locator.ErrorTestSuiteSize; i++ {
		id := fmt.Sprintf("t%d", i+1)
		tests = append(tests, locator.ErrorTestCase{
			ID: id, Input: "input-" + id, Expected: "answer-" + id,
			Assertion: locator.AssertExact, AuthorID: "author-1",
			ContributedAt: time.Unix(1700000000, 0),
		})
		outputs[id] = "answer-" + id
	}
	s := &locator.ErrorTestSuite{ErrorNodeID: "node-grading", Tests: tests, Status: locator.SuiteCollecting, Version: 1}
	if err := locator.SealSuite(fixedEncoder{}, s, time.Unix(1700000100, 0)); err != nil {
		t.Fatalf("SealSuite: %v", err)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw, outputs
}

func TestGradeVerifiedPassingOutputs(t *testing.T) {
	raw, outputs := sealedFixture(t)
	report, err := grading.GradeVerified(fixedEncoder{}, raw, outputs)
	if err != nil {
		t.Fatalf("GradeVerified: %v", err)
	}
	if !report.AllPassed || report.Passed != locator.ErrorTestSuiteSize {
		t.Fatalf("want all %d passed, got passed=%d all=%v", locator.ErrorTestSuiteSize, report.Passed, report.AllPassed)
	}
}

func TestGradeVerifiedFailingOutput(t *testing.T) {
	raw, outputs := sealedFixture(t)
	outputs["t3"] = "wrong"
	report, err := grading.GradeVerified(fixedEncoder{}, raw, outputs)
	if err != nil {
		t.Fatalf("GradeVerified: %v", err)
	}
	if report.AllPassed || report.Passed != locator.ErrorTestSuiteSize-1 {
		t.Fatalf("want one failure, got passed=%d all=%v", report.Passed, report.AllPassed)
	}
	if report.Results[2].TestID != "t3" || report.Results[2].Passed {
		t.Fatalf("t3 must fail, got %+v", report.Results[2])
	}
}

func TestGradeVerifiedRefusesTamperedSuite(t *testing.T) {
	raw, outputs := sealedFixture(t)
	var s locator.ErrorTestSuite
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	s.Tests[0].Expected = "answer-t1-changed"
	tampered, err := json.Marshal(&s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Outputs that would pass the original suite must not be scored against
	// the tampered one.
	report, err := grading.GradeVerified(fixedEncoder{}, tampered, outputs)
	if !errors.Is(err, locator.ErrSuiteHashMismatch) {
		t.Fatalf("tampered suite: want ErrSuiteHashMismatch, got %v", err)
	}
	if report != nil {
		t.Fatalf("tampered suite must not produce a report, got %+v", report)
	}
}

// TestGradeVerifiedRefusesDowngradedHashVersion: a tampered suite re-hashed as
// version 1 (no expected in the hash) must not be graded, even with outputs
// that pass the original answers.
func TestGradeVerifiedRefusesDowngradedHashVersion(t *testing.T) {
	raw, outputs := sealedFixture(t)
	var s locator.ErrorTestSuite
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	s.Tests[0].Expected = "answer-t1-changed"
	// v1 suite_hash: H(b0 || ... || b7) over the tampered tests.
	h := sha256.New()
	for i, tc := range s.Tests {
		b, err := fixedEncoder{}.EncodeTestBracket(s.ErrorNodeID, i, tc)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		h.Write(b[:])
	}
	s.HashVersion = 1
	s.SuiteHash = hex.EncodeToString(h.Sum(nil))
	downgraded, err := json.Marshal(&s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	report, err := grading.GradeVerified(fixedEncoder{}, downgraded, outputs)
	if !errors.Is(err, locator.ErrSuiteHashMismatch) {
		t.Fatalf("downgraded suite: want ErrSuiteHashMismatch, got %v", err)
	}
	if report != nil {
		t.Fatalf("downgraded suite must not produce a report, got %+v", report)
	}
}

func TestGradeVerifiedRefusesUnsealed(t *testing.T) {
	raw, outputs := sealedFixture(t)
	var s locator.ErrorTestSuite
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	s.Status = locator.SuiteCollecting
	unsealed, err := json.Marshal(&s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := grading.GradeVerified(fixedEncoder{}, unsealed, outputs); !errors.Is(err, grading.ErrNotSealed) {
		t.Fatalf("unsealed: want ErrNotSealed, got %v", err)
	}
}

func TestGradeVerifiedRefusesNilEncoder(t *testing.T) {
	raw, outputs := sealedFixture(t)
	if _, err := grading.GradeVerified(nil, raw, outputs); !errors.Is(err, locator.ErrNoBracketEncoder) {
		t.Fatalf("nil encoder: want ErrNoBracketEncoder, got %v", err)
	}
}
