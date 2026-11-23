package locator

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"sort"
	"testing"
	"time"
)

// independentSuiteHashV2 restates the version-2 spec inside the test, so the
// production computeSuiteHash is not checked against itself:
//
//	H(domain || b0..b7 || D), D = H(tests-domain || count || per test sorted by id:
//	  id, input, expected, assertion(exact if unset), case_sensitive(0/1)),
//
// with every field written as a big-endian uint64 length followed by its bytes.
func independentSuiteHashV2(t *testing.T, nodeID string, tests []ErrorTestCase) string {
	t.Helper()
	field := func(h hash.Hash, b []byte) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(b)))
		h.Write(n[:])
		h.Write(b)
	}
	sorted := append([]ErrorTestCase(nil), tests...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	d := sha256.New()
	field(d, []byte("knirv.error_test_suite.tests.v1\x00"))
	field(d, binary.BigEndian.AppendUint64(nil, uint64(len(sorted))))
	for _, tc := range sorted {
		assertion := string(tc.Assertion)
		if assertion == "" {
			assertion = string(AssertExact)
		}
		cs := []byte{0}
		if tc.CaseSensitive {
			cs = []byte{1}
		}
		field(d, []byte(tc.ID))
		field(d, []byte(tc.Input))
		field(d, []byte(tc.Expected))
		field(d, []byte(assertion))
		field(d, cs)
	}
	h := sha256.New()
	h.Write([]byte("knirv.error_test_suite.hash.v2\x00"))
	for i, tc := range tests {
		b, err := testBracketEncoder{}.EncodeTestBracket(nodeID, i, tc)
		if err != nil {
			t.Fatal(err)
		}
		h.Write(b[:])
	}
	h.Write(d.Sum(nil))
	return hex.EncodeToString(h.Sum(nil))
}

func hashOfTests(t *testing.T, tests []ErrorTestCase) string {
	t.Helper()
	s, err := newStore().Replace("hash-node", tests)
	if err != nil {
		t.Fatal(err)
	}
	return s.SuiteHash
}

func TestNewSealsUseVersion2(t *testing.T) {
	s, err := newStore().Replace("v2-node", testSuiteTests())
	if err != nil {
		t.Fatal(err)
	}
	if s.HashVersion != suiteHashV2 {
		t.Fatalf("a new seal must be version 2, got %d", s.HashVersion)
	}
	if want := independentSuiteHashV2(t, "v2-node", testSuiteTests()); s.SuiteHash != want {
		t.Fatalf("v2 suite_hash does not match the spec: got %s want %s", s.SuiteHash, want)
	}
	pub := s.Public()
	if pub.SuiteHashVersion != suiteHashV2 {
		t.Fatalf("public view must carry the hash version, got %d", pub.SuiteHashVersion)
	}
	report, err := s.GradeOutputs(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if report.SuiteHashVersion != suiteHashV2 || report.SuiteHash != s.SuiteHash {
		t.Fatalf("grade report must carry the suite hash and its version: %+v", report)
	}
}

func TestSuiteHashCoversExpectedAnswers(t *testing.T) {
	base := hashOfTests(t, testSuiteTests())

	changedExpected := testSuiteTests()
	changedExpected[2].Expected = "a different golden answer"
	if got := hashOfTests(t, changedExpected); got == base {
		t.Fatal("changing one expected answer must change suite_hash")
	}

	changedAssertion := testSuiteTests()
	changedAssertion[2].Assertion = AssertContains
	if got := hashOfTests(t, changedAssertion); got == base {
		t.Fatal("changing an assertion must change suite_hash")
	}

	changedCase := testSuiteTests()
	changedCase[2].CaseSensitive = true
	if got := hashOfTests(t, changedCase); got == base {
		t.Fatal("changing case sensitivity must change suite_hash")
	}
}

func TestSuiteTestsDigestIsOrderIndependent(t *testing.T) {
	tests := testSuiteTests()
	rev := make([]ErrorTestCase, len(tests))
	for i := range tests {
		rev[i] = tests[len(tests)-1-i]
	}
	if string(suiteTestsDigest(tests)) != string(suiteTestsDigest(rev)) {
		t.Fatal("the test digest must not depend on the order the tests are passed in")
	}
	changed := testSuiteTests()
	changed[5].Expected = "x"
	if string(suiteTestsDigest(tests)) == string(suiteTestsDigest(changed)) {
		t.Fatal("the test digest must change when an expected answer changes")
	}
}

func TestSuiteHashIgnoresGradeNeutralMetadata(t *testing.T) {
	base := hashOfTests(t, testSuiteTests())
	meta := testSuiteTests()
	meta[0].Name = "renamed"
	meta[0].Description = "a new description"
	meta[0].AuthorID = "someone-else"
	meta[0].ContributedAt = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := hashOfTests(t, meta); got != base {
		t.Fatal("name, description, author and contribution time do not change a grade and must not change suite_hash")
	}
}

func TestLegacyVersion1SuiteStillVerifies(t *testing.T) {
	kv := &memKV{m: map[string][]byte{}}
	st := NewErrorTestSuiteStore(kv).WithBracketEncoder(testBracketEncoder{})
	tests := testSuiteTests()
	brackets, ids, err := encodeSuiteBrackets(testBracketEncoder{}, &ErrorTestSuite{ErrorNodeID: "legacy", Tests: tests})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	// A row sealed before the version field existed: no suite_hash_version, hash of the brackets only.
	v1 := &ErrorTestSuite{
		ErrorNodeID: "legacy", Tests: tests, Status: SuiteSealed, Version: 1,
		SealedAt: &now, UpdatedAt: now, NRVIDs: ids, SuiteHash: suiteHashFromBrackets(brackets),
	}
	if err := st.persistLocked(v1); err != nil {
		t.Fatalf("a version-1 suite must still persist and index: %v", err)
	}
	got, err := st.Get("legacy")
	if err != nil {
		t.Fatal(err)
	}
	if got.hashVersion() != suiteHashV1 || got.SuiteHash != v1.SuiteHash {
		t.Fatalf("a row with no version must read back as version 1: %+v", got)
	}
	idx, err := NewErrorNodeNRVIndexStore(kv).Get("legacy")
	if err != nil {
		t.Fatal(err)
	}
	if idx.SuiteHash != v1.SuiteHash || idx.Status != SuiteSealed {
		t.Fatalf("the sidecar of a version-1 suite must match it: %+v", idx)
	}

	bad := *v1
	bad.SuiteHash = "00"
	if _, err := buildNRVIndex(testBracketEncoder{}, &bad); err == nil {
		t.Fatal("a version-1 suite with a wrong stored hash must still be refused")
	}
}

func TestSealedSuiteTamperedExpectedIsRefused(t *testing.T) {
	s, err := newStore().Replace("tamper", testSuiteTests())
	if err != nil {
		t.Fatal(err)
	}
	s.Tests[2].Expected = "forged answer"
	if _, err := buildNRVIndex(testBracketEncoder{}, s); err == nil {
		t.Fatal("a version-2 suite whose expected answer changed must not be indexed")
	}
}

func TestUnknownHashVersionFailsClosed(t *testing.T) {
	s, err := newStore().Replace("unknown-v", testSuiteTests())
	if err != nil {
		t.Fatal(err)
	}
	s.HashVersion = 9
	if _, err := buildNRVIndex(testBracketEncoder{}, s); err == nil {
		t.Fatal("an unknown suite_hash_version must be refused")
	}
	brackets, _, err := encodeSuiteBrackets(testBracketEncoder{}, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := computeSuiteHash(9, brackets, s.Tests); err == nil {
		t.Fatal("computeSuiteHash must refuse an unknown version")
	}
}
