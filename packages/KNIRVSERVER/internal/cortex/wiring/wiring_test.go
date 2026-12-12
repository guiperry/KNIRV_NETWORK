package wiring

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/guiperry/knirv-inference-go/stemgrant"

	"knirv-server/internal/cortex/connection"
	"knirv-server/internal/proctor"
)

const testChain = "knirv-test-1"

var base = time.Unix(1790000000, 0).UTC()

func testKey(b byte) []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = b
	}
	return k
}

func sampleGrant() stemgrant.Grant {
	capNRN := uint64(500)
	return stemgrant.Grant{
		GrantID:        "grant-1",
		CortexID:       "cortex-1",
		StemID:         "stem-1",
		Scopes:         stemgrant.Scope{ResourcePointers: []string{"knirv://skill/lint", "knirv://repo/main"}, RecordTypes: []string{"note"}},
		CapabilityIDs:  []string{"lint", "invoke"},
		ExpiresAtUnix:  uint64(base.Add(time.Hour).Unix()),
		SpendingCapNRN: &capNRN,
	}
}

func signRecord(t *testing.T, key []byte, g stemgrant.Grant) stemgrant.Record {
	t.Helper()
	rec, err := stemgrant.SignGrant(key, testChain, "nonce-1", g, base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatalf("SignGrant: %v", err)
	}
	return rec
}

func rawOf(t *testing.T, rec stemgrant.Record) []byte {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// signedGrant returns the presented bytes and the owner public key a verifier pins.
func signedGrant(t *testing.T, g stemgrant.Grant) ([]byte, []byte) {
	t.Helper()
	rec := signRecord(t, testKey(0x11), g)
	return rawOf(t, rec), rec.OwnerSignature.PublicKey
}

func newVerifier(t *testing.T, pub []byte) *GrantVerifier {
	t.Helper()
	v, err := NewGrantVerifier(testChain, pub)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMapScopeTable(t *testing.T) {
	g := stemgrant.Grant{
		Scopes:        stemgrant.Scope{ResourcePointers: []string{"b", "a", "a"}, RecordTypes: []string{"task", "note", "note", "record:note"}},
		CapabilityIDs: []string{"z", "a", "a"},
	}
	res, acts, err := MapScope(g)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res, "|"); got != "a|b|record:note|record:record:note|record:task" {
		t.Fatalf("resources = %s", got)
	}
	if got := strings.Join(acts, "|"); got != "a|z" {
		t.Fatalf("actions = %s", got)
	}
	res, acts, err = MapScope(stemgrant.Grant{})
	if err != nil || len(res) != 0 || len(acts) != 0 {
		t.Fatalf("empty grant = %v %v %v; want empty lists (they allow nothing)", res, acts, err)
	}
	long := strings.Repeat("x", 513)
	for name, bad := range map[string]stemgrant.Grant{
		"empty pointer":         {Scopes: stemgrant.Scope{ResourcePointers: []string{"ok", ""}}},
		"pointer with prefix":   {Scopes: stemgrant.Scope{ResourcePointers: []string{"record:note"}}},
		"empty record type":     {Scopes: stemgrant.Scope{RecordTypes: []string{""}}},
		"empty capability":      {CapabilityIDs: []string{""}},
		"oversized pointer":     {Scopes: stemgrant.Scope{ResourcePointers: []string{long}}},
		"oversized record type": {Scopes: stemgrant.Scope{RecordTypes: []string{strings.Repeat("x", 506)}}},
		"oversized capability":  {CapabilityIDs: []string{long}},
	} {
		if _, _, err := MapScope(bad); !errors.Is(err, ErrBadGrantScope) {
			t.Errorf("%s: %v, want ErrBadGrantScope", name, err)
		}
	}
}

func TestVerifyGrantAcceptsAnOwnerSignedGrantAndMapsIt(t *testing.T) {
	raw, pub := signedGrant(t, sampleGrant())
	v := newVerifier(t, pub)
	ref, err := v.VerifyGrant(raw, base)
	if err != nil {
		t.Fatal(err)
	}
	if ref.GrantID != "grant-1" || ref.CortexID != "cortex-1" || ref.StemID != "stem-1" || ref.ExpiresAtUnix != uint64(base.Add(time.Hour).Unix()) {
		t.Fatalf("ref = %+v", ref)
	}
	if ref.SpendingCapNRN == nil || *ref.SpendingCapNRN != 500 {
		t.Fatalf("cap = %v", ref.SpendingCapNRN)
	}
	if got := strings.Join(ref.Resources, "|"); got != "knirv://repo/main|knirv://skill/lint|record:note" {
		t.Fatalf("resources = %s", got)
	}
	if got := strings.Join(ref.Actions, "|"); got != "invoke|lint" {
		t.Fatalf("actions = %s", got)
	}
	// The pinned key is copied: editing the caller's slice later changes nothing.
	pub[0] ^= 0xff
	if _, err := v.VerifyGrant(raw, base); err != nil {
		t.Fatalf("pinned key aliased the caller's slice: %v", err)
	}
}

func TestVerifyGrantRefusesAnythingItCannotVerify(t *testing.T) {
	rec := signRecord(t, testKey(0x11), sampleGrant())
	raw := rawOf(t, rec)
	pub := rec.OwnerSignature.PublicKey
	otherPub := signRecord(t, testKey(0x22), sampleGrant()).OwnerSignature.PublicKey

	if _, err := newVerifier(t, otherPub).VerifyGrant(raw, base); !errors.Is(err, stemgrant.ErrWrongSigner) {
		t.Errorf("wrong pinned key: %v, want ErrWrongSigner", err)
	}
	otherChain, err := NewGrantVerifier("another-chain", pub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := otherChain.VerifyGrant(raw, base); !errors.Is(err, stemgrant.ErrBadSignature) {
		t.Errorf("wrong chain: %v, want ErrBadSignature", err)
	}
	v := newVerifier(t, pub)

	widened := rec
	widened.Grant.Scopes.ResourcePointers = append(append([]string{}, rec.Grant.Scopes.ResourcePointers...), "knirv://skill/deploy")
	if _, err := v.VerifyGrant(rawOf(t, widened), base); !errors.Is(err, stemgrant.ErrBadSignature) {
		t.Errorf("edited scope: %v, want ErrBadSignature", err)
	}
	uncapped := rec
	uncapped.Grant.SpendingCapNRN = nil
	if _, err := v.VerifyGrant(rawOf(t, uncapped), base); !errors.Is(err, stemgrant.ErrBadSignature) {
		t.Errorf("removed cap: %v, want ErrBadSignature", err)
	}
	unsigned := rec
	var zero stemgrant.Record
	unsigned.OwnerSignature = zero.OwnerSignature
	if _, err := v.VerifyGrant(rawOf(t, unsigned), base); !errors.Is(err, stemgrant.ErrUnsigned) {
		t.Errorf("unsigned: %v, want ErrUnsigned", err)
	}
	schema := rec
	schema.Schema = "knirv.stem_grant.v0"
	if _, err := v.VerifyGrant(rawOf(t, schema), base); !errors.Is(err, stemgrant.ErrSchema) {
		t.Errorf("schema: %v, want ErrSchema", err)
	}
	if _, err := v.VerifyGrant(raw, base.Add(2*time.Hour)); err == nil {
		t.Error("an expired grant verified")
	}

	for name, in := range map[string][]byte{
		"nil":           nil,
		"empty":         {},
		"not json":      []byte("not json"),
		"trailing data": append(append([]byte{}, raw...), []byte(` {}`)...),
		"unknown field": bytes.Replace(raw, []byte("{"), []byte(`{"bogus":1,`), 1),
		"oversized":     bytes.Repeat([]byte(" "), maxGrantBytes+1),
	} {
		if _, err := v.VerifyGrant(in, base); !errors.Is(err, ErrBadGrantEncoding) {
			t.Errorf("%s: %v, want ErrBadGrantEncoding", name, err)
		}
	}
	if _, err := NewGrantVerifier("", pub); !errors.Is(err, ErrNoChainID) {
		t.Errorf("no chain: %v", err)
	}
	if _, err := NewGrantVerifier(testChain, nil); !errors.Is(err, ErrNoOwnerKey) {
		t.Errorf("no key: %v", err)
	}
}

func sha(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func bindReal(t *testing.T, g stemgrant.Grant, holdID string, rel connection.AllowanceReleaser) (*connection.Service, connection.Connection, []byte) {
	t.Helper()
	raw, pub := signedGrant(t, g)
	s, err := connection.NewServiceWithStore("server-1", newVerifier(t, pub), rel, connection.NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Bind(connection.BindRequest{CortexID: g.CortexID, StemID: g.StemID, Grant: raw, HoldID: holdID}, base)
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	return s, c, raw
}

func TestBindThroughTheRealVerifierPersistsTheMappedScope(t *testing.T) {
	s, c, raw := bindReal(t, sampleGrant(), "", nil)
	if got := strings.Join(c.Resources, "|"); got != "knirv://repo/main|knirv://skill/lint|record:note" {
		t.Fatalf("stored resources = %s", got)
	}
	if strings.Join(c.Actions, "|") != "invoke|lint" || c.GrantHash != sha(raw) {
		t.Fatalf("stored actions/hash = %v %s", c.Actions, c.GrantHash)
	}
	if sc, err := s.ScopeFor(c.ConnectionID, raw, base); err != nil || len(sc.Resources) != 3 {
		t.Fatalf("ScopeFor same grant = %+v, %v", sc, err)
	}
	// A grant signed by another key, or naming another cortex, never binds.
	forged := rawOf(t, signRecord(t, testKey(0x33), sampleGrant()))
	if _, err := s.Bind(connection.BindRequest{CortexID: "cortex-1", StemID: "stem-1", Grant: forged}, base); !errors.Is(err, connection.ErrGrantRejected) {
		t.Fatalf("forged grant: %v, want ErrGrantRejected", err)
	}
	if _, err := s.Bind(connection.BindRequest{CortexID: "cortex-2", StemID: "stem-1", Grant: raw}, base); err == nil {
		t.Fatal("a grant bound to a cortex it does not name")
	}
}

type brokenStore struct{}

func (brokenStore) Put(connection.Connection) error { return errors.New("disk") }
func (brokenStore) Get(string) (connection.Connection, bool, error) {
	return connection.Connection{}, false, errors.New("disk")
}
func (brokenStore) ByGrant(string) (string, bool, error)        { return "", false, errors.New("disk") }
func (brokenStore) ByPair(string, string) (string, bool, error) { return "", false, errors.New("disk") }

func TestProctorFactsComeFromTheVerifiedConnectionOnly(t *testing.T) {
	conns, c, _ := bindReal(t, sampleGrant(), "hold-9", nil)
	at := base
	facts, err := NewProctorFacts(conns, func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	g, ok := facts.GrantRefFor(c.ConnectionID)
	if !ok {
		t.Fatal("no facts for an active connection")
	}
	if g.GrantID != "grant-1" || g.ConnectionID != c.ConnectionID || g.ProctorID != c.Proctor.ProctorID || g.StemID != "stem-1" ||
		g.CortexID != "cortex-1" || g.HoldID != "hold-9" || !g.ExpiresAt.Equal(base.Add(time.Hour)) ||
		g.CapNRN == nil || *g.CapNRN != 500 || len(g.Resources) != 3 || len(g.Actions) != 2 {
		t.Fatalf("facts = %+v", g)
	}
	g.Resources[0] = "tampered"
	*g.CapNRN = 1
	if again, _ := facts.GrantRefFor(c.ConnectionID); again.Resources[0] == "tampered" || *again.CapNRN != 500 {
		t.Fatal("a caller edited the stored scope or cap through the facts")
	}
	if _, ok := facts.GrantRefFor("conn-nope"); ok {
		t.Error("facts for an unknown connection")
	}
	at = base.Add(2 * time.Hour)
	if _, ok := facts.GrantRefFor(c.ConnectionID); ok {
		t.Error("facts for an expired grant")
	}
	at = base
	if err := conns.Disconnect(c.ConnectionID, base); err != nil {
		t.Fatal(err)
	}
	if _, ok := facts.GrantRefFor(c.ConnectionID); ok {
		t.Error("facts for a disconnected connection")
	}
	bad, err := connection.NewServiceWithStore("server-1", newVerifier(t, []byte{1}), nil, brokenStore{})
	if err != nil {
		t.Fatal(err)
	}
	badFacts, _ := NewProctorFacts(bad, nil)
	if _, ok := badFacts.GrantRefFor("x"); ok {
		t.Error("facts from an unreadable store")
	}
	if _, err := NewProctorFacts(nil, nil); !errors.Is(err, ErrNoConnections) {
		t.Errorf("nil service: %v", err)
	}
}

// The scope the Proctor enforces is the verified, mapped one, end to end.
func TestProctorEnforcesTheMappedScopeAndCap(t *testing.T) {
	conns, c, _ := bindReal(t, sampleGrant(), "", nil)
	facts, _ := NewProctorFacts(conns, func() time.Time { return base })
	svc, err := proctor.NewService(proctor.ServiceConfig{ServerID: "server-1", Facts: facts})
	if err != nil {
		t.Fatal(err)
	}
	p, err := svc.ProctorFor(c.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	req := func(id, resource, action string, spend uint64) proctor.Request {
		return proctor.Request{RequestID: id, ConnectionID: c.ConnectionID, StemID: "stem-1", Resource: resource, Action: action,
			MaxSpendNRN: spend, MaxUses: 2, TTL: 10 * time.Minute}
	}
	check := func(r proctor.Request) error {
		g, ok := facts.GrantRefFor(c.ConnectionID)
		if !ok {
			t.Fatal("facts vanished")
		}
		_, err := p.Check(g, r, base)
		return err
	}
	if err := check(req("r1", "record:note", "invoke", 5)); err != nil {
		t.Fatalf("a record-type resource under the grant: %v", err)
	}
	if err := check(req("r2", "knirv://skill/lint", "lint", 0)); err != nil {
		t.Fatalf("a resource pointer: %v", err)
	}
	if err := check(req("r3", "knirv://skill/deploy", "invoke", 0)); !errors.Is(err, proctor.ErrOutOfScope) {
		t.Errorf("resource outside the grant: %v, want ErrOutOfScope", err)
	}
	if err := check(req("r4", "record:note", "admin", 0)); !errors.Is(err, proctor.ErrOutOfScope) {
		t.Errorf("action outside the grant: %v, want ErrOutOfScope", err)
	}
	if err := check(req("r5", "record:secret", "invoke", 0)); !errors.Is(err, proctor.ErrOutOfScope) {
		t.Errorf("record type outside the grant: %v, want ErrOutOfScope", err)
	}
	if err := check(req("r6", "record:note", "invoke", 501)); !errors.Is(err, proctor.ErrOverCap) {
		t.Errorf("above the grant cap: %v, want ErrOverCap", err)
	}
	if err := check(req("r7", "record:note", "invoke", 495)); err != nil {
		t.Fatalf("5 + 495 = the cap exactly: %v", err)
	}
	if err := check(req("r8", "record:note", "invoke", 1)); !errors.Is(err, proctor.ErrOverCap) {
		t.Errorf("one past the cap: %v, want ErrOverCap", err)
	}
}

func TestConfigDefaultsAndLimits(t *testing.T) {
	pub := []byte{2, 3}
	r, err := Config{ChainID: testChain, OwnerPubKey: pub}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if r.MaxUses != 10 || r.TicketTTL != 15*time.Minute || DefaultMaxUses != 10 || DefaultTicketTTL != 15*time.Minute {
		t.Fatalf("defaults = %d / %s", r.MaxUses, r.TicketTTL)
	}
	pub[0] = 9
	if r.OwnerPubKey[0] != 2 {
		t.Fatal("resolved config aliases the caller's key slice")
	}
	o, err := Config{ChainID: testChain, OwnerPubKey: pub, MaxUses: 3, TicketTTL: time.Minute}.Resolve()
	if err != nil || o.MaxUses != 3 || o.TicketTTL != time.Minute {
		t.Fatalf("override = %+v, %v", o, err)
	}
	if _, err := (Config{OwnerPubKey: pub}).Resolve(); !errors.Is(err, ErrNoChainID) {
		t.Errorf("no chain id: %v", err)
	}
	if _, err := (Config{ChainID: testChain}).Resolve(); !errors.Is(err, ErrNoOwnerKey) {
		t.Errorf("no key: %v", err)
	}
	if _, err := (Config{ChainID: testChain, OwnerPubKey: pub, TicketTTL: -time.Second}).Resolve(); !errors.Is(err, ErrBadLimit) {
		t.Errorf("negative ttl: %v", err)
	}
	lim, err := Config{ChainID: testChain, OwnerPubKey: pub}.Limits()
	if err != nil {
		t.Fatal(err)
	}
	if err := lim.Check(10, 15*time.Minute); err != nil {
		t.Errorf("exactly at the limits: %v", err)
	}
	if err := lim.Check(11, time.Minute); !errors.Is(err, ErrOverMaxUses) {
		t.Errorf("11 uses: %v, want ErrOverMaxUses", err)
	}
	if err := lim.Check(1, 15*time.Minute+time.Nanosecond); !errors.Is(err, ErrOverTTL) {
		t.Errorf("ttl 15m+1ns: %v, want ErrOverTTL (refused, not clamped)", err)
	}
	if _, err := (Config{}).Limits(); err == nil {
		t.Error("limits from an empty config")
	}
}

type fakeHoldReleaser struct {
	fail  error
	holds []string
}

func (f *fakeHoldReleaser) ReleaseAllowance(string) error { return f.fail }
func (f *fakeHoldReleaser) ReleaseHold(conn, hold string) error {
	f.holds = append(f.holds, conn+"/"+hold)
	return f.fail
}

type allowanceOnly struct{ calls int }

func (a *allowanceOnly) ReleaseAllowance(string) error { a.calls++; return nil }

func TestReleaseMonitorCountsLogsOncePerHoldAndClearsOnSuccess(t *testing.T) {
	inner := &fakeHoldReleaser{fail: errors.New("oracle down")}
	var logs []string
	m, err := NewReleaseMonitor(inner, func(f string, a ...any) { logs = append(logs, f) })
	if err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); st.PendingHolds != 0 || st.FailuresTotal != 0 {
		t.Fatalf("fresh status = %+v", st)
	}
	for i := 0; i < 2; i++ {
		if err := m.ReleaseHold("c1", "h1"); err == nil {
			t.Fatal("the failure was swallowed")
		}
	}
	if err := m.ReleaseHold("c2", "h2"); err == nil {
		t.Fatal("the failure was swallowed")
	}
	st := m.Status()
	if st.PendingHolds != 2 || st.FailuresTotal != 3 || st.LastError != "oracle down" || len(logs) != 2 {
		t.Fatalf("status = %+v logs = %d; want 2 pending, 3 failures, 2 log lines (one per new hold)", st, len(logs))
	}
	inner.fail = nil
	if err := m.ReleaseHold("c1", "h1"); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); st.PendingHolds != 1 || st.FailuresTotal != 3 {
		t.Fatalf("after one success = %+v", st)
	}
	// A long error text is cut.
	inner.fail = errors.New(strings.Repeat("e", 1000))
	_ = m.ReleaseHold("c3", "h3")
	if got := m.Status().LastError; len(got) != maxLastError {
		t.Fatalf("last error length = %d, want %d", len(got), maxLastError)
	}
	// nil logger is fine; a nil releaser is refused.
	quiet, _ := NewReleaseMonitor(&fakeHoldReleaser{fail: errors.New("x")}, nil)
	_ = quiet.ReleaseHold("c", "h")
	if _, err := NewReleaseMonitor(nil, nil); !errors.Is(err, ErrNoReleaser) {
		t.Errorf("nil releaser: %v", err)
	}
}

func TestReleaseMonitorFallsBackToAllowanceWhenInnerCannotNameAHold(t *testing.T) {
	inner := &allowanceOnly{}
	m, _ := NewReleaseMonitor(inner, nil)
	if err := m.ReleaseHold("c1", "h1"); err != nil || inner.calls != 1 {
		t.Fatalf("fallback: err=%v calls=%d", err, inner.calls)
	}
	if err := m.ReleaseAllowance("c1"); err != nil || inner.calls != 2 {
		t.Fatalf("allowance: err=%v calls=%d", err, inner.calls)
	}
}

// Through a real Disconnect: a failing close is returned and shows as pending; the
// retry (Disconnect again) closes it and clears the signal.
func TestReleaseMonitorInsideDisconnectShowsPendingThenClears(t *testing.T) {
	inner := &fakeHoldReleaser{fail: errors.New("oracle 404")}
	m, _ := NewReleaseMonitor(inner, nil)
	conns, c, _ := bindReal(t, sampleGrant(), "hold-1", m)
	if err := conns.Disconnect(c.ConnectionID, base); err == nil {
		t.Fatal("a failed release was not reported")
	}
	if st := m.Status(); st.PendingHolds != 1 || st.FailuresTotal != 1 {
		t.Fatalf("status = %+v", st)
	}
	if len(inner.holds) != 1 || inner.holds[0] != c.ConnectionID+"/hold-1" {
		t.Fatalf("the releaser was called with %v, want exactly the stored hold id", inner.holds)
	}
	inner.fail = nil
	if err := conns.Disconnect(c.ConnectionID, base); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if st := m.Status(); st.PendingHolds != 0 {
		t.Fatalf("after the retry = %+v", st)
	}
}

// Tripwires: the package stays a library with no crypto, network, environment or
// goroutine, and no exported method that signs or mints.
func TestPackageStaysALibraryWithNoSigningOrMountSurface(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		checked++
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range af.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if strings.HasPrefix(p, "crypto") || p == "net/http" || p == "net" || p == "os" || p == "os/exec" {
				t.Errorf("%s imports %q: the wiring library must not sign, serve, read env or run programs", f, p)
			}
		}
		src, _ := readFile(f)
		for _, bad := range []string{"go func", "os.Getenv", "http.Handle", "ListenAndServe"} {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains %q", f, bad)
			}
		}
	}
	if checked < 4 {
		t.Fatalf("only %d source files checked", checked)
	}
	for _, typ := range []reflect.Type{reflect.TypeOf(&GrantVerifier{}), reflect.TypeOf(&ProctorFacts{}), reflect.TypeOf(&ReleaseMonitor{})} {
		for i := 0; i < typ.NumMethod(); i++ {
			name := strings.ToLower(typ.Method(i).Name)
			for _, bad := range []string{"sign", "mint", "ticket", "issue"} {
				if strings.Contains(name, bad) {
					t.Errorf("%s has exported method %s", typ, typ.Method(i).Name)
				}
			}
		}
	}
}

func readFile(name string) (string, error) {
	b, err := osReadFile(name)
	return string(b), err
}
