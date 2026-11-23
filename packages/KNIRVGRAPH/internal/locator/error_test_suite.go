package locator

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrorTestSuiteSize is the number of tests that seals an ErrorNode's suite.
//
// The tests are not authored separately from the work on the error: they are
// the tests KNIRVARENA developers and their agents write while resolving it,
// contributed to the node one at a time (ContributeTest). Once the node holds
// ErrorTestSuiteSize tests the suite is sealed, and those same tests serve
// two consumers:
//
//   - the KNIRVARENA developer-agent swarms, whose candidate resolutions for the
//     error are judged against them, and
//   - KNIRVSERVER's badge-credential benchmark, where an agent earns the badge
//     for the skill that resolves this error by passing all of them.
//
// One suite, one grader (GradeOutputs): a badge certifies an agent clears the
// exact bar the swarm's work was held to, not an approximation of it.
const ErrorTestSuiteSize = 8

// SuiteStatus is a suite's lifecycle state.
type SuiteStatus string

const (
	// SuiteCollecting: fewer than ErrorTestSuiteSize tests; not gradable.
	SuiteCollecting SuiteStatus = "collecting"
	// SuiteSealed: exactly ErrorTestSuiteSize tests; immutable except by a
	// versioned full replacement (Replace).
	SuiteSealed SuiteStatus = "sealed"
)

// AssertionKind is how a test's expected value is compared with an output.
// Every kind is deterministic, so a grade is reproducible by anyone holding
// the suite. Unset means exact, matching KNIRVARENA's DVETestCase semantics
// (input → expectedOutput).
type AssertionKind string

const (
	AssertExact       AssertionKind = "exact"        // trimmed output equals expected
	AssertContains    AssertionKind = "contains"     // output contains expected
	AssertNotContains AssertionKind = "not_contains" // output does not contain expected
	AssertRegex       AssertionKind = "regex"        // output matches expected (RE2)
)

func (k AssertionKind) valid() bool {
	switch k {
	case AssertExact, AssertContains, AssertNotContains, AssertRegex:
		return true
	}
	return false
}

// ErrorTestCase is one test on an ErrorNode. Field names follow the
// platform's existing test-case contract (backend objects.TestCase and
// KNIRVARENA's DVETestCase: input/expected). Expected is private: it is never
// returned by the public suite view and never included in a grade report.
type ErrorTestCase struct {
	ID            string        `json:"id"`
	Name          string        `json:"name,omitempty"`
	Description   string        `json:"description,omitempty"`
	Input         string        `json:"input"`
	Expected      string        `json:"expected"`
	Assertion     AssertionKind `json:"assertion,omitempty"`
	CaseSensitive bool          `json:"case_sensitive,omitempty"`
	// AuthorID is the KNIRVARENA developer or agent that contributed the test.
	AuthorID      string    `json:"author_id"`
	ContributedAt time.Time `json:"contributed_at"`
}

func (tc *ErrorTestCase) normalize() {
	if tc.Assertion == "" {
		tc.Assertion = AssertExact
	}
	if tc.Name == "" {
		tc.Name = tc.ID
	}
}

func (tc *ErrorTestCase) validate() error {
	if strings.TrimSpace(tc.ID) == "" {
		return errors.New("test id is required")
	}
	if strings.TrimSpace(tc.Input) == "" {
		return fmt.Errorf("test %q: input is required", tc.ID)
	}
	if strings.TrimSpace(tc.Expected) == "" {
		return fmt.Errorf("test %q: expected is required", tc.ID)
	}
	if strings.TrimSpace(tc.AuthorID) == "" {
		return fmt.Errorf("test %q: author_id is required", tc.ID)
	}
	if !tc.Assertion.valid() {
		return fmt.Errorf("test %q: unsupported assertion %q", tc.ID, tc.Assertion)
	}
	if tc.Assertion == AssertRegex {
		if _, err := compileAssertion(*tc); err != nil {
			return fmt.Errorf("test %q: invalid regex: %w", tc.ID, err)
		}
	}
	return nil
}

// ErrorTestSuite is the full, private suite for one ErrorNode.
type ErrorTestSuite struct {
	ErrorNodeID string          `json:"error_node_id"`
	Tests       []ErrorTestCase `json:"tests"`
	Status      SuiteStatus     `json:"status"`
	Version     int             `json:"version"`
	// SuiteHash is set when the suite seals; it identifies exactly which tests
	// a credential was earned against: the 8 brackets in position order and,
	// from version 2, a digest of every test's graded content including its
	// expected answer. See computeSuiteHash.
	SuiteHash string `json:"suite_hash,omitempty"`
	// HashVersion says how SuiteHash was derived. Absent or 0 means version 1
	// (H of the brackets only, suites sealed before the test digest existed).
	// New seals are version 2. A verifier must recompute with the stored version.
	HashVersion int `json:"suite_hash_version,omitempty"`
	// NRVIDs are the bracket IDs by position, set at sealing (see
	// ErrorNodeNRVIndex for the sidecar that tracks them while collecting).
	NRVIDs    []string   `json:"nrv_ids,omitempty"`
	SealedAt  *time.Time `json:"sealed_at,omitempty"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// Sealed reports whether the suite is complete and gradable.
func (s *ErrorTestSuite) Sealed() bool {
	return s.Status == SuiteSealed && len(s.Tests) == ErrorTestSuiteSize
}

// hashVersion is the suite_hash version in force for s. A row with no stored
// version predates the field and is version 1.
func (s *ErrorTestSuite) hashVersion() int {
	if s.HashVersion == 0 {
		return suiteHashV1
	}
	return s.HashVersion
}

// PublicErrorTestCase is what a test-taker may see: enough to attempt the
// test, nothing that reveals how it is graded.
type PublicErrorTestCase struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Input       string `json:"input"`
	AuthorID    string `json:"author_id"`
}

// PublicErrorTestSuite is the redacted suite view.
type PublicErrorTestSuite struct {
	ErrorNodeID string                `json:"error_node_id"`
	Tests       []PublicErrorTestCase `json:"tests"`
	Status      SuiteStatus           `json:"status"`
	Required    int                   `json:"required"`
	Version     int                   `json:"version"`
	SuiteHash   string                `json:"suite_hash,omitempty"`
	// SuiteHashVersion is set with SuiteHash so a client can recompute it.
	SuiteHashVersion int `json:"suite_hash_version,omitempty"`
}

// TestGrade is the verdict for one test. Reason explains a failure without
// disclosing the expected value.
type TestGrade struct {
	TestID string `json:"test_id"`
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Reason string `json:"reason,omitempty"`
}

// GradeReport is the verdict for a full set of outputs against a suite.
type GradeReport struct {
	ErrorNodeID string `json:"error_node_id"`
	SuiteHash   string `json:"suite_hash"`
	// SuiteHashVersion is the derivation of SuiteHash (see ErrorTestSuite).
	SuiteHashVersion int         `json:"suite_hash_version"`
	Version          int         `json:"version"`
	Results          []TestGrade `json:"results"`
	Passed           int         `json:"passed"`
	Total            int         `json:"total"`
	AllPassed        bool        `json:"all_passed"`
}

// ErrSuiteNotSealed is returned when grading is attempted before the node has
// collected all ErrorTestSuiteSize tests.
var ErrSuiteNotSealed = fmt.Errorf("this error node's test suite is not sealed yet (needs %d contributed tests)", ErrorTestSuiteSize)

// ErrSuiteSealed is returned when a contribution arrives after sealing.
var ErrSuiteSealed = errors.New("this error node's test suite is sealed; replace it with a new version instead")

// Public returns the redacted view of the suite.
func (s *ErrorTestSuite) Public() *PublicErrorTestSuite {
	out := &PublicErrorTestSuite{
		ErrorNodeID: s.ErrorNodeID,
		Tests:       make([]PublicErrorTestCase, 0, len(s.Tests)),
		Status:      s.Status,
		Required:    ErrorTestSuiteSize,
		Version:     s.Version,
		SuiteHash:   s.SuiteHash,
	}
	if s.SuiteHash != "" {
		out.SuiteHashVersion = s.hashVersion()
	}
	for _, tc := range s.Tests {
		out.Tests = append(out.Tests, PublicErrorTestCase{
			ID: tc.ID, Name: tc.Name, Description: tc.Description, Input: tc.Input, AuthorID: tc.AuthorID,
		})
	}
	return out
}

// GradeOutputs grades outputs (test ID → output) against a sealed suite. A
// test with no output fails. Unknown test IDs in outputs are ignored.
func (s *ErrorTestSuite) GradeOutputs(outputs map[string]string) (*GradeReport, error) {
	if !s.Sealed() {
		return nil, ErrSuiteNotSealed
	}
	report := &GradeReport{
		ErrorNodeID:      s.ErrorNodeID,
		SuiteHash:        s.SuiteHash,
		SuiteHashVersion: s.hashVersion(),
		Version:          s.Version,
		Results:          make([]TestGrade, 0, len(s.Tests)),
		Total:            len(s.Tests),
	}
	for _, tc := range s.Tests {
		grade := TestGrade{TestID: tc.ID, Name: tc.Name}
		output, ok := outputs[tc.ID]
		if !ok || strings.TrimSpace(output) == "" {
			grade.Reason = "no output was produced for this test"
		} else {
			grade.Passed, grade.Reason = gradeOne(tc, output)
		}
		if grade.Passed {
			report.Passed++
		}
		report.Results = append(report.Results, grade)
	}
	report.AllPassed = report.Passed == ErrorTestSuiteSize
	return report, nil
}

func gradeOne(tc ErrorTestCase, output string) (bool, string) {
	got := strings.TrimSpace(output)
	want := strings.TrimSpace(tc.Expected)
	if !tc.CaseSensitive && tc.Assertion != AssertRegex {
		got, want = strings.ToLower(got), strings.ToLower(want)
	}
	switch tc.Assertion {
	case AssertExact, "":
		if got == want {
			return true, ""
		}
		return false, "output did not exactly match the expected answer"
	case AssertContains:
		if strings.Contains(got, want) {
			return true, ""
		}
		return false, "output did not contain the required content"
	case AssertNotContains:
		if !strings.Contains(got, want) {
			return true, ""
		}
		return false, "output contained content this test forbids"
	case AssertRegex:
		re, err := compileAssertion(tc)
		if err != nil {
			return false, "test assertion is invalid"
		}
		if re.MatchString(got) {
			return true, ""
		}
		return false, "output did not match the required pattern"
	}
	return false, "unsupported assertion"
}

func compileAssertion(tc ErrorTestCase) (*regexp.Regexp, error) {
	pattern := tc.Expected
	if !tc.CaseSensitive {
		pattern = "(?i)" + pattern
	}
	return regexp.Compile(pattern)
}

// KV is the minimal persistence the suite store needs. KNIRVGRAPH's
// storage.Storage satisfies it; keeping the dependency this narrow avoids
// coupling nrv to the storage package.
type KV interface {
	Put(key, value []byte) error
	Get(key []byte) ([]byte, error)
}

// suite_hash versions. See computeSuiteHash.
const (
	suiteHashV1 = 1
	suiteHashV2 = 2

	// currentSuiteHashVersion is the version every new seal gets.
	currentSuiteHashVersion = suiteHashV2

	// suiteHashV2Domain and suiteTestsDomain separate the v2 hash and the test
	// digest from any other SHA-256 in the system.
	suiteHashV2Domain = "knirv.error_test_suite.hash.v2\x00"
	suiteTestsDomain  = "knirv.error_test_suite.tests.v1\x00"
)

// computeSuiteHash derives suite_hash for a suite of the given version.
//
//   - v1: H(b0 || ... || b7). Brackets carry each test's input and position but
//     not its expected answer, so v1 cannot tell two suites apart by expected.
//   - v2: H(domain || b0 || ... || b7 || suiteTestsDigest(tests)). The digest
//     adds every graded field, including expected, so changing any expected
//     answer (or assertion, or case sensitivity) changes the hash.
//
// Brackets stay in position order, so reordering the tests also changes v2.
// Any other version fails closed.
func computeSuiteHash(version int, brackets [][BracketSize]byte, tests []ErrorTestCase) (string, error) {
	switch version {
	case suiteHashV1:
		return suiteHashFromBrackets(brackets), nil
	case suiteHashV2:
		h := sha256.New()
		h.Write([]byte(suiteHashV2Domain))
		for i := range brackets {
			h.Write(brackets[i][:])
		}
		h.Write(suiteTestsDigest(tests))
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	return "", fmt.Errorf("unsupported suite_hash_version %d", version)
}

// suiteTestsDigest is SHA-256 over the graded content of every test, in
// canonical order (sorted by test ID, so the caller's order does not matter).
// Each field is length-prefixed, so two different test lists cannot share an
// encoding. The digest covers id, input, expected, assertion (an unset
// assertion counts as exact, matching normalize) and case_sensitive. Those are
// what the grader reads. name, description, author_id and contributed_at are
// left out: they do not change a grade.
func suiteTestsDigest(tests []ErrorTestCase) []byte {
	sorted := make([]ErrorTestCase, len(tests))
	copy(sorted, tests)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	h := sha256.New()
	writeDigestField(h, []byte(suiteTestsDomain))
	var count [8]byte
	binary.BigEndian.PutUint64(count[:], uint64(len(sorted)))
	writeDigestField(h, count[:])
	for _, tc := range sorted {
		assertion := string(tc.Assertion)
		if assertion == "" {
			assertion = string(AssertExact)
		}
		caseSensitive := []byte{0}
		if tc.CaseSensitive {
			caseSensitive = []byte{1}
		}
		writeDigestField(h, []byte(tc.ID))
		writeDigestField(h, []byte(tc.Input))
		writeDigestField(h, []byte(tc.Expected))
		writeDigestField(h, []byte(assertion))
		writeDigestField(h, caseSensitive)
	}
	return h.Sum(nil)
}

// writeDigestField writes a big-endian uint64 length and then the bytes.
func writeDigestField(h interface{ Write([]byte) (int, error) }, field []byte) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(field)))
	h.Write(n[:])
	h.Write(field)
}

// errorTestSuiteKeyPrefix is where test suites are written.
const errorTestSuiteKeyPrefix = "graph:error_tests:"

// legacyErrorTestSuiteKeyPrefix is the pre-rename prefix. It is read as a
// fallback only, so suites written before `migrate-announcement-ref` still load
// and can be sealed or replaced; nothing writes to it. Rows move to
// errorTestSuiteKeyPrefix when the migration runs.
const legacyErrorTestSuiteKeyPrefix = "nrv:error_tests:"

// ErrorTestSuiteStore persists ErrorTestSuites keyed by ErrorNode ID.
type ErrorTestSuiteStore struct {
	mu      sync.Mutex
	kv      KV
	now     func() time.Time
	enc     BracketEncoder
	indexes *ErrorNodeNRVIndexStore
}

// NewErrorTestSuiteStore builds a store over kv. Without a BracketEncoder the
// store accepts contributions but cannot seal a suite (ErrNoBracketEncoder).
func NewErrorTestSuiteStore(kv KV) *ErrorTestSuiteStore {
	return &ErrorTestSuiteStore{kv: kv, now: time.Now, indexes: NewErrorNodeNRVIndexStore(kv)}
}

// WithBracketEncoder sets the encoder used to derive brackets, nrv ids and
// suite_hash. Call it before the store serves requests.
func (st *ErrorTestSuiteStore) WithBracketEncoder(enc BracketEncoder) *ErrorTestSuiteStore {
	st.enc = enc
	return st
}

// ErrTestSuiteNotFound is returned when no test has been contributed yet.
var ErrTestSuiteNotFound = errors.New("no tests have been contributed to this error node")

// ContributeTest adds one KNIRVARENA-authored test to errorNodeID's suite.
// The suite seals automatically when it reaches ErrorTestSuiteSize tests.
func (st *ErrorTestSuiteStore) ContributeTest(errorNodeID string, tc ErrorTestCase) (*ErrorTestSuite, error) {
	if strings.TrimSpace(errorNodeID) == "" {
		return nil, errors.New("error_node_id is required")
	}
	tc.normalize()
	if err := tc.validate(); err != nil {
		return nil, err
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	suite, err := st.getLocked(errorNodeID)
	if errors.Is(err, ErrTestSuiteNotFound) {
		suite = &ErrorTestSuite{ErrorNodeID: errorNodeID, Status: SuiteCollecting, Version: 1}
	} else if err != nil {
		return nil, err
	}
	if suite.Status == SuiteSealed {
		return nil, ErrSuiteSealed
	}
	for _, existing := range suite.Tests {
		if existing.ID == tc.ID {
			return nil, fmt.Errorf("test %q is already on this error node", tc.ID)
		}
	}

	now := st.now().UTC()
	tc.ContributedAt = now
	suite.Tests = append(suite.Tests, tc)
	suite.UpdatedAt = now
	if len(suite.Tests) == ErrorTestSuiteSize {
		if err := st.sealLocked(suite, now); err != nil {
			return nil, err
		}
	}
	return suite, st.persistLocked(suite)
}

// persistLocked writes the suite and, when an encoder is configured, its sidecar
// index. The index is built before anything is written, so a failed encode
// leaves storage unchanged.
func (st *ErrorTestSuiteStore) persistLocked(suite *ErrorTestSuite) error {
	var idx *ErrorNodeNRVIndex
	if st.enc != nil {
		built, err := buildNRVIndex(st.enc, suite)
		if err != nil {
			return err
		}
		idx = built
	}
	if err := st.putLocked(suite); err != nil {
		return err
	}
	if idx != nil {
		return st.indexes.Put(idx)
	}
	return nil
}

// Replace installs a complete ErrorTestSuiteSize-test suite as a new version,
// e.g. when a contributed test turns out to be wrong after sealing. Every
// test must still carry its author.
func (st *ErrorTestSuiteStore) Replace(errorNodeID string, tests []ErrorTestCase) (*ErrorTestSuite, error) {
	if len(tests) != ErrorTestSuiteSize {
		return nil, fmt.Errorf("a replacement suite needs exactly %d tests, got %d", ErrorTestSuiteSize, len(tests))
	}
	seen := make(map[string]bool, len(tests))
	normalized := make([]ErrorTestCase, 0, len(tests))
	now := st.now().UTC()
	for _, tc := range tests {
		tc.normalize()
		if err := tc.validate(); err != nil {
			return nil, err
		}
		if seen[tc.ID] {
			return nil, fmt.Errorf("duplicate test id %q", tc.ID)
		}
		seen[tc.ID] = true
		if tc.ContributedAt.IsZero() {
			tc.ContributedAt = now
		}
		normalized = append(normalized, tc)
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	version := 1
	if prev, err := st.getLocked(errorNodeID); err == nil {
		version = prev.Version + 1
	} else if !errors.Is(err, ErrTestSuiteNotFound) {
		return nil, err
	}
	suite := &ErrorTestSuite{ErrorNodeID: errorNodeID, Tests: normalized, Version: version, UpdatedAt: now}
	if err := st.sealLocked(suite, now); err != nil {
		return nil, err
	}
	return suite, st.persistLocked(suite)
}

// sealLocked seals suite at exactly ErrorTestSuiteSize tests. suite_hash is
// H(the 8 brackets in position order), and NRVIDs are the bracket IDs. It fails
// closed: with no encoder, or with the wrong test count, the suite stays as it was.
func (st *ErrorTestSuiteStore) sealLocked(suite *ErrorTestSuite, at time.Time) error {
	if len(suite.Tests) != ErrorTestSuiteSize {
		return fmt.Errorf("cannot seal %d tests; a suite seals at exactly %d", len(suite.Tests), ErrorTestSuiteSize)
	}
	if st.enc == nil {
		return ErrNoBracketEncoder
	}
	brackets, ids, err := encodeSuiteBrackets(st.enc, suite)
	if err != nil {
		return err
	}
	hash, err := computeSuiteHash(currentSuiteHashVersion, brackets, suite.Tests)
	if err != nil {
		return err
	}
	suite.Status = SuiteSealed
	suite.SealedAt = &at
	suite.HashVersion = currentSuiteHashVersion
	suite.SuiteHash = hash
	suite.NRVIDs = ids
	return nil
}

// Get returns the full, private suite for errorNodeID.
func (st *ErrorTestSuiteStore) Get(errorNodeID string) (*ErrorTestSuite, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.getLocked(errorNodeID)
}

func (st *ErrorTestSuiteStore) getLocked(errorNodeID string) (*ErrorTestSuite, error) {
	raw, err := st.kv.Get([]byte(errorTestSuiteKeyPrefix + errorNodeID))
	if err != nil || len(raw) == 0 {
		// The current prefix wins. Fall back to the legacy row only when no
		// current row exists. Both KNIRVGRAPH storage backends report a missing
		// key as an error.
		raw, err = st.kv.Get([]byte(legacyErrorTestSuiteKeyPrefix + errorNodeID))
		if err != nil || len(raw) == 0 {
			return nil, ErrTestSuiteNotFound
		}
	}
	var suite ErrorTestSuite
	if err := json.Unmarshal(raw, &suite); err != nil {
		return nil, fmt.Errorf("decode test suite for %s: %w", errorNodeID, err)
	}
	return &suite, nil
}

func (st *ErrorTestSuiteStore) putLocked(suite *ErrorTestSuite) error {
	raw, err := json.Marshal(suite)
	if err != nil {
		return fmt.Errorf("marshal test suite: %w", err)
	}
	if err := st.kv.Put([]byte(errorTestSuiteKeyPrefix+suite.ErrorNodeID), raw); err != nil {
		return fmt.Errorf("persist test suite: %w", err)
	}
	return nil
}
