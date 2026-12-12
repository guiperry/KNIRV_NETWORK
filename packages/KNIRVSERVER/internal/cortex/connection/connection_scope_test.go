package connection

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Q508 W1: the Connection persists the verified Resources/Actions with the hash of
// the presented grant (X1), re-verifies only when a presented grant's hash differs,
// and carries the Proctor's committed spend so a restart cannot re-open the cap (X5).

// countingVerifier counts VerifyGrant calls so a test can prove "no re-verify".
type countingVerifier struct {
	refs  fakeVerifier
	calls int
}

func (c *countingVerifier) VerifyGrant(presented []byte, now time.Time) (GrantRef, error) {
	c.calls++
	return c.refs.VerifyGrant(presented, now)
}

func scoped(id, cortexID, stemID string, resources, actions []string) GrantRef {
	g := grant(id, cortexID, stemID)
	g.Resources = resources
	g.Actions = actions
	return g
}

func hashOf(b string) string {
	sum := sha256.Sum256([]byte(b))
	return hex.EncodeToString(sum[:])
}

// scopeService builds a Service over store with ids "<prefix>-1", "<prefix>-2", ...
func scopeService(t *testing.T, store Store, v GrantVerifier, prefix string) *Service {
	t.Helper()
	s, err := NewServiceWithStore("server-1", v, nil, store)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	s.newID = func() (string, error) {
		n++
		return fmt.Sprintf("%s-%d", prefix, n), nil
	}
	return s
}

var (
	res12 = []string{"knirv://skill/lint", "record:note"}
	actI  = []string{"invoke"}
)

func bindScoped(t *testing.T, s *Service, presented string) Connection {
	t.Helper()
	c, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte(presented)}, testNow)
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	return c
}

func TestBindPersistsVerifiedScopeAndGrantHash(t *testing.T) {
	v := &countingVerifier{refs: fakeVerifier{"G1": scoped("g1", "cortex-a", "stem-1", res12, actI)}}
	s := scopeService(t, NewMemoryStore(), v, "m")
	c := bindScoped(t, s, "G1")
	if strings.Join(c.Resources, ",") != "knirv://skill/lint,record:note" || strings.Join(c.Actions, ",") != "invoke" {
		t.Fatalf("scope not persisted: %v %v", c.Resources, c.Actions)
	}
	if c.GrantHash != hashOf("G1") {
		t.Fatalf("grant hash = %s, want sha256(G1) = %s", c.GrantHash, hashOf("G1"))
	}
	// The returned copy is independent of the stored one.
	c.Resources[0] = "changed"
	got, _ := s.Get(c.ConnectionID)
	if got.Resources[0] != "knirv://skill/lint" {
		t.Fatalf("a caller edited the stored scope: %v", got.Resources)
	}
}

func TestScopeSurvivesRestartAndNeedsNoVerifyWhenHashMatches(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	refs := fakeVerifier{"G1": scoped("g1", "cortex-a", "stem-1", res12, actI)}
	st1, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	c := bindScoped(t, scopeService(t, st1, &countingVerifier{refs: refs}, "one"), "G1")

	st2, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	v2 := &countingVerifier{refs: refs}
	s2 := scopeService(t, st2, v2, "two")
	for name, presented := range map[string][]byte{"no grant presented": nil, "same grant bytes": []byte("G1")} {
		sc, err := s2.ScopeFor(c.ConnectionID, presented, testNow)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if sc.GrantID != "g1" || strings.Join(sc.Resources, ",") != strings.Join(res12, ",") || strings.Join(sc.Actions, ",") != "invoke" {
			t.Fatalf("%s: scope after restart = %+v", name, sc)
		}
	}
	if v2.calls != 0 {
		t.Fatalf("verifier called %d times for a matching hash, want 0", v2.calls)
	}
}

func TestScopeForReVerifiesOnlyOnADifferentHashAndNeverWidens(t *testing.T) {
	same := scoped("g1", "cortex-a", "stem-1", res12, actI)
	wider := scoped("g1", "cortex-a", "stem-1", append(append([]string{}, res12...), "knirv://skill/deploy"), actI)
	moreActs := scoped("g1", "cortex-a", "stem-1", res12, []string{"invoke", "admin"})
	otherID := scoped("g9", "cortex-a", "stem-1", res12, actI)
	otherExp := scoped("g1", "cortex-a", "stem-1", res12, actI)
	otherExp.ExpiresAtUnix++
	capN := uint64(9)
	otherCap := scoped("g1", "cortex-a", "stem-1", res12, actI)
	otherCap.SpendingCapNRN = &capN
	otherStem := scoped("g1", "cortex-a", "stem-2", res12, actI)
	v := &countingVerifier{refs: fakeVerifier{
		"G1": same, "G1-reissued": same, "G1-wider": wider, "G1-acts": moreActs,
		"G9": otherID, "G1-exp": otherExp, "G1-cap": otherCap, "G1-stem": otherStem,
	}}
	s := scopeService(t, NewMemoryStore(), v, "m")
	c := bindScoped(t, s, "G1")
	base := v.calls

	// A different hash, same content: one re-verification, stored scope returned.
	if _, err := s.ScopeFor(c.ConnectionID, []byte("G1-reissued"), testNow); err != nil || v.calls != base+1 {
		t.Fatalf("reissued grant: err=%v calls=%d, want nil and %d", err, v.calls, base+1)
	}
	for name, presented := range map[string]string{
		"wider resources": "G1-wider", "more actions": "G1-acts", "other grant id": "G9",
		"other expiry": "G1-exp", "other cap": "G1-cap", "other stem": "G1-stem",
	} {
		if _, err := s.ScopeFor(c.ConnectionID, []byte(presented), testNow); !errors.Is(err, ErrScopeChanged) {
			t.Errorf("%s: %v, want ErrScopeChanged", name, err)
		}
	}
	if _, err := s.ScopeFor(c.ConnectionID, []byte("forged"), testNow); !errors.Is(err, ErrGrantRejected) {
		t.Errorf("unverifiable grant: %v, want ErrGrantRejected", err)
	}
	// None of that changed the stored scope.
	got, _ := s.Get(c.ConnectionID)
	if len(got.Resources) != 2 || len(got.Actions) != 1 || got.GrantHash != hashOf("G1") {
		t.Fatalf("stored scope changed: %+v", got)
	}
}

func TestScopeForRefusals(t *testing.T) {
	v := &countingVerifier{refs: fakeVerifier{"G1": scoped("g1", "cortex-a", "stem-1", res12, actI)}}
	s := scopeService(t, NewMemoryStore(), v, "m")
	c := bindScoped(t, s, "G1")
	if _, err := s.ScopeFor("nope", nil, testNow); !errors.Is(err, ErrUnknownConnection) {
		t.Errorf("unknown: %v", err)
	}
	if _, err := s.ScopeFor(c.ConnectionID, nil, testNow.Add(2*time.Hour)); !errors.Is(err, ErrGrantExpired) {
		t.Errorf("expired: %v", err)
	}
	if err := s.Disconnect(c.ConnectionID, testNow); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ScopeFor(c.ConnectionID, nil, testNow); !errors.Is(err, ErrDisconnected) {
		t.Errorf("disconnected: %v", err)
	}
	bad, _ := NewServiceWithStore("server-1", v, nil, failingStore{err: errors.New("disk gone")})
	if _, err := bad.ScopeFor("x", nil, testNow); !errors.Is(err, ErrStore) {
		t.Errorf("unreadable store: %v, want ErrStore", err)
	}
}

// A row written before this field existed has no scope and no hash: it grants
// nothing and never matches a presented grant.
func TestLegacyRowWithoutScopeFailsClosed(t *testing.T) {
	st := NewMemoryStore()
	if err := st.Put(storedConn("old-1", "cortex-a", "stem-1", "g1")); err != nil {
		t.Fatal(err)
	}
	v := &countingVerifier{refs: fakeVerifier{"G1": scoped("g1", "cortex-a", "stem-1", res12, actI)}}
	s := scopeService(t, st, v, "m")
	sc, err := s.ScopeFor("old-1", nil, testNow)
	if err != nil || len(sc.Resources) != 0 || len(sc.Actions) != 0 {
		t.Fatalf("legacy row without a grant: %+v, %v; want an empty scope (allows nothing)", sc, err)
	}
	if _, err := s.ScopeFor("old-1", []byte("G1"), testNow); !errors.Is(err, ErrScopeChanged) {
		t.Fatalf("legacy row with a grant presented: %v, want ErrScopeChanged (no silent upgrade)", err)
	}
}

func TestBindRefusesABadVerifiedScope(t *testing.T) {
	long := strings.Repeat("x", maxScopeEntryLen+1)
	many := make([]string, maxScopeEntries+1)
	for i := range many {
		many[i] = fmt.Sprintf("r%d", i)
	}
	for name, ref := range map[string]GrantRef{
		"empty resource":  scoped("g1", "cortex-a", "stem-1", []string{"ok", ""}, actI),
		"empty action":    scoped("g1", "cortex-a", "stem-1", res12, []string{""}),
		"oversized entry": scoped("g1", "cortex-a", "stem-1", []string{long}, actI),
		"too many":        scoped("g1", "cortex-a", "stem-1", many, actI),
	} {
		s := scopeService(t, NewMemoryStore(), &countingVerifier{refs: fakeVerifier{"G1": ref}}, "m")
		if _, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow); !errors.Is(err, ErrBadScope) {
			t.Errorf("%s: %v, want ErrBadScope", name, err)
		}
	}
	// An empty list is allowed and allows nothing.
	s := scopeService(t, NewMemoryStore(), &countingVerifier{refs: fakeVerifier{"G1": scoped("g1", "cortex-a", "stem-1", nil, nil)}}, "m")
	if c := bindScoped(t, s, "G1"); len(c.Resources) != 0 || len(c.Actions) != 0 {
		t.Fatalf("empty scope became %v %v", c.Resources, c.Actions)
	}
}

func bothStores(t *testing.T) map[string]Store {
	t.Helper()
	return map[string]Store{"memory": NewMemoryStore(), "file": durableStore(t)}
}

func TestStoreKeepsScopeFixedAndCommittedMonotonic(t *testing.T) {
	for name, st := range bothStores(t) {
		c := storedConn("c1", "cortex-a", "stem-1", "g1")
		c.Resources, c.Actions, c.GrantHash = []string{"r1"}, []string{"a1"}, hashOf("G1")
		if err := st.Put(c); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		widen := c
		widen.Resources = []string{"r1", "r2"}
		rehash := c
		rehash.GrantHash = hashOf("other")
		wipe := c
		wipe.Actions = nil
		for what, bad := range map[string]Connection{"widened resources": widen, "new hash": rehash, "wiped actions": wipe} {
			if err := st.Put(bad); !errors.Is(err, ErrStoreConflict) {
				t.Errorf("%s %s: %v, want ErrStoreConflict", name, what, err)
			}
		}
		up := c
		up.CommittedBaseUnits = "100"
		if err := st.Put(up); err != nil {
			t.Fatalf("%s: raise committed: %v", name, err)
		}
		down := c
		down.CommittedBaseUnits = "99"
		if err := st.Put(down); !errors.Is(err, ErrStoreConflict) {
			t.Errorf("%s: shrinking committed: %v, want ErrStoreConflict", name, err)
		}
		back := c // an update that does not carry the field = 0 < 100
		if err := st.Put(back); !errors.Is(err, ErrStoreConflict) {
			t.Errorf("%s: dropping committed: %v, want ErrStoreConflict", name, err)
		}
		for _, junk := range []string{"-1", "01", "1.5", "abc", " 1", strings.Repeat("9", 79)} {
			j := storedConn("c2-"+junk, "cortex-b", "stem-1", "gj-"+junk)
			j.CommittedBaseUnits = junk
			if err := st.Put(j); !errors.Is(err, ErrStoreConflict) {
				t.Errorf("%s: committed %q: %v, want ErrStoreConflict", name, junk, err)
			}
		}
		got, _, _ := st.Get("c1")
		if got.CommittedBaseUnits != "100" || got.GrantHash != hashOf("G1") {
			t.Errorf("%s: stored row changed: %+v", name, got)
		}
	}
}

func TestRaiseCommittedGrowsPersistsAndNeverShrinks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	refs := fakeVerifier{"G1": scoped("g1", "cortex-a", "stem-1", res12, actI)}
	st1, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s1 := scopeService(t, st1, &countingVerifier{refs: refs}, "one")
	c := bindScoped(t, s1, "G1")
	if cur, err := s1.Committed(c.ConnectionID); err != nil || cur.Sign() != 0 {
		t.Fatalf("fresh committed = %v, %v; want 0", cur, err)
	}
	// 19 NRN in base units does not fit a uint64: it must round-trip exactly.
	nineteen, _ := new(big.Int).SetString("19000000000000000000", 10)
	if nineteen.IsUint64() {
		t.Fatal("test value must exceed a uint64")
	}
	if err := s1.RaiseCommitted(c.ConnectionID, big.NewInt(5)); err != nil {
		t.Fatal(err)
	}
	if err := s1.RaiseCommitted(c.ConnectionID, nineteen); err != nil {
		t.Fatal(err)
	}
	if err := s1.RaiseCommitted(c.ConnectionID, nineteen); err != nil {
		t.Fatalf("equal value must be a no-op: %v", err)
	}
	if err := s1.RaiseCommitted(c.ConnectionID, big.NewInt(7)); !errors.Is(err, ErrCommittedLower) {
		t.Fatalf("lower value: %v, want ErrCommittedLower", err)
	}
	if err := s1.RaiseCommitted(c.ConnectionID, big.NewInt(-1)); !errors.Is(err, ErrBadCommitted) {
		t.Fatalf("negative: %v", err)
	}
	if err := s1.RaiseCommitted(c.ConnectionID, nil); !errors.Is(err, ErrBadCommitted) {
		t.Fatalf("nil: %v", err)
	}
	if err := s1.RaiseCommitted("nope", big.NewInt(1)); !errors.Is(err, ErrUnknownConnection) {
		t.Fatalf("unknown: %v", err)
	}

	// Restart: the committed amount is still there, so the cap stays used.
	st2, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s2 := scopeService(t, st2, &countingVerifier{refs: refs}, "two")
	cur, err := s2.Committed(c.ConnectionID)
	if err != nil || cur.Cmp(nineteen) != 0 {
		t.Fatalf("committed after restart = %v, %v; want %s", cur, err, nineteen)
	}
	cur.SetInt64(0) // the returned value is a copy
	if again, _ := s2.Committed(c.ConnectionID); again.Cmp(nineteen) != 0 {
		t.Fatal("editing the returned value changed the stored amount")
	}
	// Disconnect keeps the amount and the scope; then raising is refused.
	if err := s2.Disconnect(c.ConnectionID, testNow); err != nil {
		t.Fatal(err)
	}
	got, _ := s2.Get(c.ConnectionID)
	if got.CommittedBaseUnits != nineteen.String() || len(got.Resources) != 2 || got.GrantHash != hashOf("G1") {
		t.Fatalf("disconnect changed the row: %+v", got)
	}
	if err := s2.RaiseCommitted(c.ConnectionID, new(big.Int).Add(nineteen, big.NewInt(1))); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("raise on a disconnected connection: %v, want ErrDisconnected", err)
	}
}

// A file written by the code before W1 (no new keys) still loads; the new keys
// are omitted when empty so the old file layout is unchanged.
func TestOldFileLayoutLoadsAndEmptyNewKeysAreOmitted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connections.json")
	raw, err := json.Marshal(fileDoc{Version: fileStoreVersion, Connections: []Connection{storedConn("old-1", "cortex-a", "stem-1", "g1")}})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"resources", "actions", "grant_hash", "committed_base_units"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Fatalf("empty %s was written; the old layout must stay unchanged", key)
		}
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := OpenFileStore(path)
	if err != nil {
		t.Fatalf("old layout refused: %v", err)
	}
	if c, ok, err := st.Get("old-1"); err != nil || !ok || c.GrantID != "g1" {
		t.Fatalf("old row = %+v, %v, %v", c, ok, err)
	}
}
