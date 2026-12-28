package stems

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"knirv-installer/internal/services"
)

var t0 = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

type fakeVerifier struct {
	grants map[string]Grant
	fail   bool
}

func (f *fakeVerifier) VerifyGrant(raw []byte, now time.Time) (Grant, error) {
	if f.fail {
		return Grant{}, errors.New("bad signature")
	}
	g, ok := f.grants[string(raw)]
	if !ok {
		return Grant{}, errors.New("unknown grant")
	}
	return g, nil
}

type fakeProcs struct {
	registered []string
	running    map[string]bool
	failStart  bool
}

func (p *fakeProcs) Register(svc services.Service) error {
	p.registered = append(p.registered, svc.Name)
	return nil
}

func (p *fakeProcs) Start(name string) error {
	if p.failStart {
		return errors.New("spawn failed")
	}
	p.running[name] = true
	return nil
}

func (p *fakeProcs) Stop(name string) error {
	delete(p.running, name)
	return nil
}

type harness struct {
	t        *testing.T
	reg      *Registry
	procs    *fakeProcs
	ver      *fakeVerifier
	now      time.Time
	localOff bool
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{
		t:     t,
		procs: &fakeProcs{running: map[string]bool{}},
		ver:   &fakeVerifier{grants: map[string]Grant{}},
		now:   t0,
	}
	reg, err := NewRegistry(Config{
		Store:    FileStore{Root: filepath.Join(t.TempDir(), "stems")},
		Verifier: h.ver,
		Procs:    h.procs,
		LocalOff: func() bool { return h.localOff },
		Clock:    func() time.Time { return h.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	h.reg = reg
	return h
}

// grant registers a grant under raw and returns raw. The scope defaults to the
// Stem's local hands and empty model.
func (h *harness) grant(raw, stemID, nonce string, issued, expires time.Time, scope string) string {
	h.ver.grants[raw] = Grant{
		ID: "g-" + nonce, StemID: stemID, CortexID: "cortex-1",
		Scope: scope, Nonce: nonce, IssuedAt: issued, ExpiresAt: expires,
	}
	return raw
}

func (h *harness) create(id string) Record {
	h.t.Helper()
	rec, err := h.reg.Create(id, "Alpha", "cortex-1", HandsLocal, "", false)
	if err != nil {
		h.t.Fatalf("create: %v", err)
	}
	return rec
}

func (h *harness) mustAttach(id, raw string) {
	h.t.Helper()
	if _, err := h.reg.AttachGrant(id, []byte(raw)); err != nil {
		h.t.Fatalf("attach %s: %v", raw, err)
	}
}

func isRefused(err error) bool { return errors.Is(err, ErrRefused) }

func TestCreateAwaitsGrantAndRegisters(t *testing.T) {
	h := newHarness(t)
	rec := h.create("alpha")
	if rec.State != StateAwaitingGrant || rec.GrantStatus != GrantNone {
		t.Fatalf("state %s grant %s; want awaiting_grant/none", rec.State, rec.GrantStatus)
	}
	if len(h.procs.registered) != 1 || h.procs.registered[0] != "stem-alpha" {
		t.Fatalf("registered %v; want [stem-alpha]", h.procs.registered)
	}
	if rec.ProofLabel != ProofLabel {
		t.Fatalf("proof label %q", rec.ProofLabel)
	}
}

func TestStartRefusedWithoutGrant(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	if _, err := h.reg.Start("alpha"); !isRefused(err) {
		t.Fatalf("start without grant: %v; want refused", err)
	}
	if len(h.procs.running) != 0 {
		t.Fatalf("process ran without a grant")
	}
}

func TestValidGrantThenStartRuns(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	raw := h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, ""))
	h.mustAttach("alpha", raw)
	rec, err := h.reg.Start("alpha")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if rec.State != StateRunning || !h.procs.running["stem-alpha"] {
		t.Fatalf("state %s running %v; want running", rec.State, h.procs.running)
	}
}

func TestGrantForOtherStemRefused(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	raw := h.grant("raw-x", "beta", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, ""))
	if _, err := h.reg.AttachGrant("alpha", []byte(raw)); !isRefused(err) {
		t.Fatalf("grant for beta attached to alpha: %v", err)
	}
}

func TestGrantForOtherCortexRefused(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.ver.grants["raw-c"] = Grant{
		ID: "g", StemID: "alpha", CortexID: "cortex-2", Scope: scopeOf(HandsLocal, ""),
		Nonce: "n1", IssuedAt: t0, ExpiresAt: t0.Add(time.Hour),
	}
	if _, err := h.reg.AttachGrant("alpha", []byte("raw-c")); !isRefused(err) {
		t.Fatalf("grant for other cortex attached: %v", err)
	}
}

func TestBadSignatureRefused(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.ver.fail = true
	if _, err := h.reg.AttachGrant("alpha", []byte("anything")); !isRefused(err) {
		t.Fatalf("bad signature accepted: %v", err)
	}
}

func TestReplayedAndOlderGrantRefused(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	scope := scopeOf(HandsLocal, "")
	older := h.grant("raw-0", "alpha", "n0", t0.Add(-time.Hour), t0.Add(time.Hour), scope)
	newer := h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scope)
	h.mustAttach("alpha", newer)
	if _, err := h.reg.AttachGrant("alpha", []byte(newer)); !isRefused(err) {
		t.Fatalf("same grant replayed: %v", err)
	}
	if _, err := h.reg.AttachGrant("alpha", []byte(older)); !isRefused(err) {
		t.Fatalf("older grant accepted after newer: %v", err)
	}
}

func TestExpiredGrantRefusesStart(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	h.now = t0.Add(2 * time.Hour)
	if _, err := h.reg.Start("alpha"); !isRefused(err) {
		t.Fatalf("start with expired grant: %v", err)
	}
	rec, err := h.reg.Get("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if rec.GrantStatus != GrantExpired {
		t.Fatalf("grant status %s; want expired", rec.GrantStatus)
	}
}

func TestLocalOffBlocksStartNotStop(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	if _, err := h.reg.Start("alpha"); err != nil {
		t.Fatalf("start: %v", err)
	}
	h.localOff = true
	if _, err := h.reg.Start("alpha"); !isRefused(err) {
		t.Fatalf("start while local off: %v", err)
	}
	if err := h.reg.StopAll(); err != nil {
		t.Fatalf("stop all under local off: %v", err)
	}
	rec, _ := h.reg.Get("alpha")
	if rec.State != StateStopped {
		t.Fatalf("state %s after StopAll; want stopped", rec.State)
	}
}

func TestStopWorksAfterGrantExpiry(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	if _, err := h.reg.Start("alpha"); err != nil {
		t.Fatalf("start: %v", err)
	}
	h.now = t0.Add(2 * time.Hour)
	rec, err := h.reg.Stop("alpha")
	if err != nil {
		t.Fatalf("stop after expiry: %v", err)
	}
	if rec.State != StateStopped {
		t.Fatalf("state %s; want stopped", rec.State)
	}
}

func TestScopeChangeNeedsNewGrant(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	model := "qwen"
	rec, err := h.reg.Configure("alpha", Change{ModelOrAdapter: &model})
	if err != nil {
		t.Fatalf("configure model: %v", err)
	}
	if rec.State != StateAwaitingGrant || rec.GrantStatus != GrantNone {
		t.Fatalf("after scope change: state %s grant %s", rec.State, rec.GrantStatus)
	}
	if _, err := h.reg.Start("alpha"); !isRefused(err) {
		t.Fatalf("start after scope change without grant: %v", err)
	}
	// A grant for the old scope does not cover the new one.
	old := h.grant("raw-old", "alpha", "n2", t0.Add(time.Minute), t0.Add(2*time.Hour), scopeOf(HandsLocal, ""))
	if _, err := h.reg.AttachGrant("alpha", []byte(old)); !isRefused(err) {
		t.Fatalf("old-scope grant accepted for new scope: %v", err)
	}
	fresh := h.grant("raw-new", "alpha", "n3", t0.Add(time.Minute), t0.Add(2*time.Hour), scopeOf(HandsLocal, "qwen"))
	h.mustAttach("alpha", fresh)
	if _, err := h.reg.Start("alpha"); err != nil {
		t.Fatalf("start with new-scope grant: %v", err)
	}
}

func TestScopeChangeRefusedWhileRunning(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	if _, err := h.reg.Start("alpha"); err != nil {
		t.Fatalf("start: %v", err)
	}
	model := "qwen"
	if _, err := h.reg.Configure("alpha", Change{ModelOrAdapter: &model}); !isRefused(err) {
		t.Fatalf("scope change while running: %v", err)
	}
}

func TestNameChangeNeedsNoGrant(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	if _, err := h.reg.Start("alpha"); err != nil {
		t.Fatalf("start: %v", err)
	}
	name := "Beta"
	rec, err := h.reg.Configure("alpha", Change{Name: &name})
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	if rec.Name != "Beta" || rec.State != StateRunning {
		t.Fatalf("name %q state %s; want Beta running", rec.Name, rec.State)
	}
}

func TestDeleteStopsRunningAndRemoves(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	if _, err := h.reg.Start("alpha"); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := h.reg.Delete("alpha"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if h.procs.running["stem-alpha"] {
		t.Fatalf("process still running after delete")
	}
	if _, err := h.reg.Get("alpha"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete: %v; want ErrNotFound", err)
	}
}

func TestBadIDRefusedAndRecordIs0600(t *testing.T) {
	h := newHarness(t)
	if _, err := h.reg.Create("../evil", "x", "cortex-1", HandsLocal, "", false); !isRefused(err) {
		t.Fatalf("path-like id accepted: %v", err)
	}
	h.create("alpha")
	st := FileStore{Root: filepath.Join(t.TempDir(), "stems")}
	if err := st.Save(Record{ID: "alpha"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	info, err := os.Stat(filepath.Join(st.Dir("alpha"), "stem.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode %o; want 0600", info.Mode().Perm())
	}
}

func TestStartFailureMarksFailed(t *testing.T) {
	h := newHarness(t)
	h.create("alpha")
	h.mustAttach("alpha", h.grant("raw-1", "alpha", "n1", t0, t0.Add(time.Hour), scopeOf(HandsLocal, "")))
	h.procs.failStart = true
	if _, err := h.reg.Start("alpha"); err == nil {
		t.Fatalf("start succeeded with failing process")
	}
	rec, _ := h.reg.Get("alpha")
	if rec.State != StateFailed {
		t.Fatalf("state %s; want failed", rec.State)
	}
}
