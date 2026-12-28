package stems

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Co-author tests (t2f) for T-674 part 1, merged in rev2. They use the harness and fakes in
// lifecycle_test.go. F1 (StopAll) and F2 (persist rollback) are fixed in rev2.

type countProcs struct {
	*fakeProcs
	starts, stops int
}

func (c *countProcs) Start(name string) error {
	c.starts++
	return c.fakeProcs.Start(name)
}

func (c *countProcs) Stop(name string) error {
	c.stops++
	return c.fakeProcs.Stop(name)
}

type failSaveStore struct {
	Store
	fail bool
}

func (f *failSaveStore) Save(r Record) error {
	if f.fail {
		return errors.New("disk full")
	}
	return f.Store.Save(r)
}

// newRootHarness is newHarness with a caller-chosen process double, a store
// wrapper, and the store root returned for direct file edits.
func newRootHarness(t *testing.T, procs Processes, base *fakeProcs, wrap func(Store) Store) (*harness, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "stems")
	var st Store = FileStore{Root: root}
	if wrap != nil {
		st = wrap(st)
	}
	h := &harness{t: t, procs: base, ver: &fakeVerifier{grants: map[string]Grant{}}, now: t0}
	reg, err := NewRegistry(Config{
		Store:    st,
		Verifier: h.ver,
		Procs:    procs,
		LocalOff: func() bool { return h.localOff },
		Clock:    func() time.Time { return h.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	h.reg = reg
	return h, root
}

func TestValidIDTable(t *testing.T) {
	cases := map[string]bool{
		"a": true, "alpha": true, "a-1": true, "0x": true,
		strings.Repeat("a", 63): true,
		"":                      false,
		"-a":                    false,
		"Alpha":                 false,
		"a_b":                   false,
		"a/b":                   false,
		"../x":                  false,
		"a b":                   false,
		strings.Repeat("a", 64): false,
	}
	for id, want := range cases {
		if got := ValidID(id); got != want {
			t.Errorf("ValidID(%q) = %v; want %v", id, got, want)
		}
	}
}

func TestCreateRefusesBadInputsAndDuplicate(t *testing.T) {
	h := newHarness(t)
	if _, err := h.reg.Create("alpha", "n", "", HandsLocal, "", false); !isRefused(err) {
		t.Fatalf("empty cortex id accepted: %v", err)
	}
	if _, err := h.reg.Create("alpha", "n", "cortex-1", "moon", "", false); !isRefused(err) {
		t.Fatalf("unknown hands source accepted: %v", err)
	}
	h.create("alpha")
	if _, err := h.reg.Create("alpha", "n", "cortex-1", HandsLocal, "", false); !isRefused(err) {
		t.Fatalf("duplicate stem id accepted: %v", err)
	}
	if len(h.procs.registered) != 1 {
		t.Fatalf("registered %v; refused creates must not register a process", h.procs.registered)
	}
}

func TestAttachRefusals(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	scope := scopeOf(HandsLocal, "")
	noNonce := h.grant("raw-nonce", "alpha", "", t0, t0.Add(time.Hour), scope)
	if _, err := h.reg.AttachGrant("alpha", []byte(noNonce)); !isRefused(err) {
		t.Fatalf("grant without nonce accepted: %v", err)
	}
	expired := h.grant("raw-exp", "alpha", "n9", t0.Add(-2*time.Hour), t0.Add(-time.Hour), scope)
	if _, err := h.reg.AttachGrant("alpha", []byte(expired)); !isRefused(err) {
		t.Fatalf("already-expired grant accepted at attach: %v", err)
	}
	wrongScope := h.grant("raw-scope", "alpha", "n8", t0, t0.Add(time.Hour), scopeOf(HandsCloud, ""))
	if _, err := h.reg.AttachGrant("alpha", []byte(wrongScope)); !isRefused(err) {
		t.Fatalf("grant with another scope accepted: %v", err)
	}
	rec, err := h.reg.Get("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if rec.GrantStatus != GrantNone || rec.GrantNonce != "" {
		t.Fatalf("refused grants changed the record: status %s nonce %q", rec.GrantStatus, rec.GrantNonce)
	}
}

func TestStartTwiceRunsOnceAndStopIsIdempotent(t *testing.T) {
	base := &fakeProcs{running: map[string]bool{}}
	cp := &countProcs{fakeProcs: base}
	h, _ := newRootHarness(t, cp, base, nil)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	if _, err := h.reg.Stop("alpha"); err != nil {
		t.Fatalf("stop on stopped stem: %v", err)
	}
	if cp.stops != 0 {
		t.Fatalf("process stop called %d times for a stem that was not running", cp.stops)
	}
	for i := 0; i < 2; i++ {
		if _, err := h.reg.Start("alpha"); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	if cp.starts != 1 {
		t.Fatalf("process start called %d times; want 1", cp.starts)
	}
}

func TestRestartStopsThenStarts(t *testing.T) {
	base := &fakeProcs{running: map[string]bool{}}
	cp := &countProcs{fakeProcs: base}
	h, _ := newRootHarness(t, cp, base, nil)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	if _, err := h.reg.Start("alpha"); err != nil {
		t.Fatal(err)
	}
	rec, err := h.reg.Restart("alpha")
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if rec.State != StateRunning || cp.stops != 1 || cp.starts != 2 {
		t.Fatalf("state %s stops %d starts %d; want running, 1, 2", rec.State, cp.stops, cp.starts)
	}
}

func TestRestartAfterGrantExpiryLeavesStemStopped(t *testing.T) {
	base := &fakeProcs{running: map[string]bool{}}
	cp := &countProcs{fakeProcs: base}
	h, _ := newRootHarness(t, cp, base, nil)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	if _, err := h.reg.Start("alpha"); err != nil {
		t.Fatal(err)
	}
	h.now = t0.Add(2 * time.Hour)
	if _, err := h.reg.Restart("alpha"); !isRefused(err) {
		t.Fatalf("restart with expired grant: %v; want refused", err)
	}
	rec, err := h.reg.Get("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != StateStopped || rec.GrantStatus != GrantExpired || base.running["stem-alpha"] {
		t.Fatalf("state %s grant %s running %v; want stopped/expired/false", rec.State, rec.GrantStatus, base.running["stem-alpha"])
	}
}

func TestConfigureHandsSourceChangeNeedsNewGrant(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	bad := "moon"
	if _, err := h.reg.Configure("alpha", Change{HandsSource: &bad}); !isRefused(err) {
		t.Fatalf("unknown hands source accepted: %v", err)
	}
	cloud := HandsCloud
	rec, err := h.reg.Configure("alpha", Change{HandsSource: &cloud})
	if err != nil {
		t.Fatalf("hands change: %v", err)
	}
	if rec.State != StateAwaitingGrant || rec.GrantStatus != GrantNone || rec.Scope != "" {
		t.Fatalf("after hands change: state %s grant %s scope %q", rec.State, rec.GrantStatus, rec.Scope)
	}
	name := "Gamma"
	if rec, err := h.reg.Configure("alpha", Change{Name: &name}); err != nil || rec.Name != "Gamma" {
		t.Fatalf("name change while awaiting grant: %v name %q", err, rec.Name)
	}
	old := h.grant("raw-old", "alpha", "n5", t0.Add(time.Minute), t0.Add(2*time.Hour), scopeOf(HandsLocal, ""))
	if _, err := h.reg.AttachGrant("alpha", []byte(old)); !isRefused(err) {
		t.Fatalf("old local-scope grant accepted after hands change to cloud: %v", err)
	}
	fresh := h.grant("raw-cloud", "alpha", "n6", t0.Add(time.Minute), t0.Add(2*time.Hour), scopeOf(HandsCloud, ""))
	h.mustAttach("alpha", fresh)
	if _, err := h.reg.Start("alpha"); err != nil {
		t.Fatalf("start with cloud-scope grant: %v", err)
	}
}

func TestConfigureHandsChangeRefusedWhileRunning(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	if _, err := h.reg.Start("alpha"); err != nil {
		t.Fatal(err)
	}
	cloud := HandsCloud
	if _, err := h.reg.Configure("alpha", Change{HandsSource: &cloud}); !isRefused(err) {
		t.Fatalf("hands change while running: %v; want refused", err)
	}
}

func TestDeleteUnknownAndStoppedSkipsProcessStop(t *testing.T) {
	base := &fakeProcs{running: map[string]bool{}}
	cp := &countProcs{fakeProcs: base}
	h, _ := newRootHarness(t, cp, base, nil)
	if err := h.reg.Delete("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete unknown: %v; want ErrNotFound", err)
	}
	h.create("alpha")
	if err := h.reg.Delete("alpha"); err != nil {
		t.Fatalf("delete stopped stem: %v", err)
	}
	if cp.stops != 0 {
		t.Fatalf("process stop called %d times for a stopped stem", cp.stops)
	}
}

func TestNewRegistryRefusesMissingCollaborators(t *testing.T) {
	base := &fakeProcs{running: map[string]bool{}}
	ver := &fakeVerifier{grants: map[string]Grant{}}
	st := FileStore{Root: filepath.Join(t.TempDir(), "s")}
	lo := func() bool { return false }
	cases := map[string]Config{
		"no store":     {Verifier: ver, Procs: base, LocalOff: lo},
		"no verifier":  {Store: st, Procs: base, LocalOff: lo},
		"no procs":     {Store: st, Verifier: ver, LocalOff: lo},
		"no local off": {Store: st, Verifier: ver, Procs: base},
	}
	for name, c := range cases {
		if _, err := NewRegistry(c); err == nil {
			t.Errorf("%s: NewRegistry accepted missing collaborator", name)
		}
	}
}

func TestConcurrentAttachSameGrantAcceptedOnce(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	raw := h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, ""))
	var wg sync.WaitGroup
	var mu sync.Mutex
	accepted := 0
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := h.reg.AttachGrant("alpha", []byte(raw)); err == nil {
				mu.Lock()
				accepted++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if accepted != 1 {
		t.Fatalf("same grant accepted %d times under concurrency; want 1", accepted)
	}
}

func TestStoreEdgeCases(t *testing.T) {
	root := filepath.Join(t.TempDir(), "stems")
	st := FileStore{Root: root}
	if _, err := st.Load("../x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("load path-like id: %v; want ErrNotFound", err)
	}
	if err := st.Save(Record{ID: "../x"}); !isRefused(err) {
		t.Fatalf("save path-like id: %v; want refused", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "Bad_Name"), 0o700); err != nil {
		t.Fatal(err)
	}
	recs, err := st.List()
	if err != nil || len(recs) != 0 {
		t.Fatalf("list with only a bad-id directory: %d records, err %v; want 0, nil", len(recs), err)
	}
	if err := os.MkdirAll(filepath.Join(root, "broken"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "broken", "stem.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Load("broken"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("load malformed record: %v; want a parse error, not ErrNotFound", err)
	}
}

// TestStopAllStopsHealthyStemsDespiteCorruptRecord (F1): one corrupt stem.json
// must not stop StopAll from stopping the healthy running Stems. Local off has
// to stop what it can.
func TestStopAllStopsHealthyStemsDespiteCorruptRecord(t *testing.T) {
	base := &fakeProcs{running: map[string]bool{}}
	h, root := newRootHarness(t, base, base, nil)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-a", "alpha", "na", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	if _, err := h.reg.Start("alpha"); err != nil {
		t.Fatal(err)
	}
	h.create("beta")
	h.mustAttach("beta", h.grant("raw-b", "beta", "nb", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	if _, err := h.reg.Start("beta"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "beta", "stem.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.localOff = true
	_ = h.reg.StopAll()
	if base.running["stem-alpha"] {
		t.Fatal("local off left healthy stem alpha running: StopAll aborted on corrupt beta record")
	}
}

// TestStartPersistFailureRollsBackProcess (F2): Start launches the process,
// then Save fails. Start must return an error and roll the process back, so it
// never runs while the stored state says stopped.
func TestStartPersistFailureRollsBackProcess(t *testing.T) {
	base := &fakeProcs{running: map[string]bool{}}
	var fs *failSaveStore
	h, _ := newRootHarness(t, base, base, func(s Store) Store {
		fs = &failSaveStore{Store: s}
		return fs
	})
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	fs.fail = true
	if _, err := h.reg.Start("alpha"); err == nil {
		t.Fatal("start with failing save returned nil error")
	}
	if base.running["stem-alpha"] {
		rec, _ := h.reg.Get("alpha")
		t.Fatalf("process running after failed persist; stored state %s", rec.State)
	}
}
