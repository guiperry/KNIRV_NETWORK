package stemrelease

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

type fixture struct {
	eng    *Engine
	src    *MemorySource
	log    *MemoryLog
	store  *MemoryStore
	verify error
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{src: NewMemorySource(), log: &MemoryLog{}, store: NewMemoryStore()}
	f.src.Put("cortex-1", "email", []byte("a@example.test"), Known)
	f.src.Put("cortex-1", "ssn", []byte("secret"), Owner)
	f.src.Put("cortex-1", "theme", []byte("dark"), Untrusted)
	f.src.Put("cortex-1", "tier-untrusted", []byte("u"), Untrusted)
	f.src.Put("cortex-1", "tier-known", []byte("k"), Known)
	f.src.Put("cortex-1", "tier-trusted", []byte("t"), Trusted)
	f.src.Put("cortex-1", "tier-owner", []byte("o"), Owner)
	f.src.Put("cortex-1", "tier-unset", []byte("n"), 0)
	f.src.Put("cortex-1", "tier-invalid", []byte("i"), TrustLevel(9))
	f.eng = &Engine{
		Verify: func(Grant) error { return f.verify },
		Source: f.src,
		Log:    f.log,
		Store:  f.store,
		Now:    func() time.Time { return t0 },
	}
	return f
}

func baseReq(values ...string) Request {
	return Request{
		Grant: Grant{
			GrantID:   "g-1",
			StemID:    "stem-1",
			CortexID:  "cortex-1",
			Values:    values,
			ExpiresAt: t0.Add(time.Hour),
		},
		Principal:   Principal{StemID: "stem-1", Level: Trusted},
		ValueName:   "email",
		OwnerOnline: true,
	}
}

func TestParseTrustLevelFailsClosed(t *testing.T) {
	order := []TrustLevel{Untrusted, Known, Trusted, Owner}
	for i := 1; i < len(order); i++ {
		if !order[i].Meets(order[i-1]) || order[i-1].Meets(order[i]) {
			t.Fatalf("ordering broken at %v vs %v", order[i-1], order[i])
		}
	}
	for _, s := range []string{"", "Owner", "root", "self-run", "knirv-hosted", "third party"} {
		if _, err := ParseTrustLevel(s); !errors.Is(err, ErrUnknownTrustLevel) {
			t.Fatalf("ParseTrustLevel(%q) err = %v, want ErrUnknownTrustLevel", s, err)
		}
	}
	for s, want := range map[string]TrustLevel{"untrusted": Untrusted, "known": Known, "trusted": Trusted, "owner": Owner} {
		got, err := ParseTrustLevel(s)
		if err != nil || got != want || got.String() != s {
			t.Fatalf("ParseTrustLevel(%q) = %v, %v", s, got, err)
		}
	}
	var zero TrustLevel
	if zero.Valid() || zero.Meets(Untrusted) || Owner.Meets(zero) {
		t.Fatal("zero TrustLevel must be invalid and meet nothing")
	}
}

func TestReleaseReturnsOnlyTheNamedValue(t *testing.T) {
	f := newFixture(t)
	req := baseReq("email", "ssn")
	got, err := f.eng.Release(req)
	if err != nil {
		t.Fatalf("Release: %v", err)
	}
	if string(got) != "a@example.test" {
		t.Fatalf("got %q", got)
	}
	if want := []string{"email"}; !reflect.DeepEqual(f.src.Calls(), want) {
		t.Fatalf("source reads = %v, want only %v", f.src.Calls(), want)
	}
	e := f.log.Entries()
	if len(e) != 1 || e[0].Outcome != OutcomeReleased || e[0].ValueName != "email" || e[0].Reason != "" {
		t.Fatalf("log = %+v", e)
	}
}

func TestReleaseRefusals(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(f *fixture, r *Request)
		want   error
	}{
		{"no grant id", func(f *fixture, r *Request) { r.Grant.GrantID = "" }, ErrNoGrant},
		{"owner signature refused", func(f *fixture, r *Request) { f.verify = errors.New("bad sig") }, ErrGrantInvalid},
		{"expired", func(f *fixture, r *Request) { r.Grant.ExpiresAt = t0 }, ErrGrantExpired},
		{"no expiry", func(f *fixture, r *Request) { r.Grant.ExpiresAt = time.Time{} }, ErrGrantExpired},
		{"other stem", func(f *fixture, r *Request) { r.Principal.StemID = "stem-2" }, ErrGrantStem},
		{"no cortex", func(f *fixture, r *Request) { r.Grant.CortexID = "" }, ErrGrantCortex},
		{"value not granted", func(f *fixture, r *Request) { r.ValueName = "ssn" }, ErrValueNotGranted},
		{"empty value name", func(f *fixture, r *Request) { r.ValueName = "" }, ErrValueNotGranted},
		{"unknown value", func(f *fixture, r *Request) { r.Grant.Values = []string{"nope"}; r.ValueName = "nope" }, ErrValueSource},
		{"untrusted below known", func(f *fixture, r *Request) { r.Principal.Level = Untrusted }, ErrTrustLevel},
		{"trusted below owner", func(f *fixture, r *Request) {
			r.Grant.Values = []string{"ssn"}
			r.ValueName = "ssn"
			r.Principal.Level = Trusted
		}, ErrTrustLevel},
		{"invalid level", func(f *fixture, r *Request) { r.Principal.Level = 0 }, ErrTrustLevel},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			r := baseReq("email")
			tc.mutate(f, &r)
			got, err := f.eng.Release(r)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got != nil {
				t.Fatalf("refused release returned bytes %q", got)
			}
			e := f.log.Entries()
			if len(e) != 1 || e[0].Outcome != OutcomeRefused || e[0].Reason == "" {
				t.Fatalf("refusal not logged: %+v", e)
			}
			if _, ok := f.store.Get("stem-1", "cortex-1", r.ValueName); ok {
				t.Fatal("refused release was stored")
			}
		})
	}
}

func TestOfflineServesOnlyAlreadyReleasedValues(t *testing.T) {
	f := newFixture(t)
	if _, err := f.eng.Release(baseReq("email")); err != nil {
		t.Fatalf("online release: %v", err)
	}
	off := baseReq("email", "theme")
	off.OwnerOnline = false
	got, err := f.eng.Release(off)
	if err != nil || string(got) != "a@example.test" {
		t.Fatalf("offline released value: %q, %v", got, err)
	}
	off.ValueName = "theme"
	if got, err := f.eng.Release(off); !errors.Is(err, ErrOfflineUnreleased) || got != nil {
		t.Fatalf("offline unreleased value: %q, %v", got, err)
	}
	if n := len(f.src.Calls()); n != 1 {
		t.Fatalf("offline path read the Cortex %d times, want 1 (online only)", n)
	}
	outcomes := []string{}
	for _, e := range f.log.Entries() {
		outcomes = append(outcomes, e.Outcome)
	}
	if want := []string{OutcomeReleased, OutcomeServed, OutcomeRefused}; !reflect.DeepEqual(outcomes, want) {
		t.Fatalf("log outcomes = %v, want %v", outcomes, want)
	}
}

func TestOfflineHonoursTrustDrop(t *testing.T) {
	f := newFixture(t)
	if _, err := f.eng.Release(baseReq("email")); err != nil {
		t.Fatalf("online release: %v", err)
	}
	off := baseReq("email")
	off.OwnerOnline = false
	off.Principal.Level = Untrusted
	if got, err := f.eng.Release(off); !errors.Is(err, ErrTrustLevel) || got != nil {
		t.Fatalf("offline after trust drop: %q, %v", got, err)
	}
}

func TestLogFailureBlocksReleaseAndStore(t *testing.T) {
	f := newFixture(t)
	f.log.FailNext = true
	if got, err := f.eng.Release(baseReq("email")); !errors.Is(err, ErrLogFailed) || got != nil {
		t.Fatalf("release with failing log: %q, %v", got, err)
	}
	if _, ok := f.store.Get("stem-1", "cortex-1", "email"); ok {
		t.Fatal("value stored although its log entry failed")
	}
	off := baseReq("email")
	off.OwnerOnline = false
	if _, err := f.eng.Release(off); !errors.Is(err, ErrOfflineUnreleased) {
		t.Fatalf("offline after failed log: %v", err)
	}
}

func TestEngineNotConfiguredFailsClosed(t *testing.T) {
	var nilEngine *Engine
	if _, err := nilEngine.Release(baseReq("email")); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("nil engine: %v", err)
	}
	f := newFixture(t)
	f.eng.Verify = nil
	if _, err := f.eng.Release(baseReq("email")); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("no verifier: %v", err)
	}
}

// TestMinLevelBoundaries: for every value and every principal level, release is allowed
// exactly when the level is at least the value's minimum. An unset or invalid minimum
// means Owner (fail closed).
func TestMinLevelBoundaries(t *testing.T) {
	want := map[string]TrustLevel{
		"tier-untrusted": Untrusted,
		"tier-known":     Known,
		"tier-trusted":   Trusted,
		"tier-owner":     Owner,
		"tier-unset":     Owner,
		"tier-invalid":   Owner,
	}
	levels := []TrustLevel{Untrusted, Known, Trusted, Owner}
	for name, min := range want {
		for _, lvl := range levels {
			t.Run(name+"/"+lvl.String(), func(t *testing.T) {
				f := newFixture(t)
				r := baseReq(name)
				r.ValueName = name
				r.Principal.Level = lvl
				got, err := f.eng.Release(r)
				allowed := lvl.Meets(min)
				if allowed && (err != nil || got == nil) {
					t.Fatalf("level %v at min %v refused: %v", lvl, min, err)
				}
				if !allowed && (!errors.Is(err, ErrTrustLevel) || got != nil) {
					t.Fatalf("level %v below min %v not refused: %q, %v", lvl, min, got, err)
				}
			})
		}
	}
}

// TestUnsetMinNeverReleasedBelowOwner: a source that states no level is treated as Owner
// both online and offline, so a Trusted principal gets nothing, even after an offline stage.
func TestUnsetMinNeverReleasedBelowOwner(t *testing.T) {
	f := newFixture(t)
	r := baseReq("tier-unset")
	r.ValueName = "tier-unset"
	r.Principal.Level = Trusted
	if got, err := f.eng.Release(r); !errors.Is(err, ErrTrustLevel) || got != nil {
		t.Fatalf("trusted online for unset min: %q, %v", got, err)
	}
	r.Principal.Level = Owner
	if _, err := f.eng.Release(r); err != nil {
		t.Fatalf("owner online for unset min: %v", err)
	}
	off := r
	off.OwnerOnline = false
	off.Principal.Level = Trusted
	if got, err := f.eng.Release(off); !errors.Is(err, ErrTrustLevel) || got != nil {
		t.Fatalf("trusted offline for unset min: %q, %v", got, err)
	}
	off.Principal.Level = Owner
	if got, err := f.eng.Release(off); err != nil || string(got) != "n" {
		t.Fatalf("owner offline for unset min: %q, %v", got, err)
	}
}

// TestOfflineBoundaryAtMin: a value released at Known is served offline at exactly Known,
// refused one level below.
func TestOfflineBoundaryAtMin(t *testing.T) {
	f := newFixture(t)
	r := baseReq("tier-known")
	r.ValueName = "tier-known"
	r.Principal.Level = Known
	if _, err := f.eng.Release(r); err != nil {
		t.Fatalf("online at Known: %v", err)
	}
	off := r
	off.OwnerOnline = false
	if got, err := f.eng.Release(off); err != nil || string(got) != "k" {
		t.Fatalf("offline at Known: %q, %v", got, err)
	}
	off.Principal.Level = Untrusted
	if got, err := f.eng.Release(off); !errors.Is(err, ErrTrustLevel) || got != nil {
		t.Fatalf("offline one below Known: %q, %v", got, err)
	}
}
