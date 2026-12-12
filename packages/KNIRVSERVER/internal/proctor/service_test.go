package proctor

import (
	"errors"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var svcNow = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// svcFacts is a fake of the caller's grant lookup.
type svcFacts map[string]GrantRef

func (f svcFacts) GrantRefFor(id string) (GrantRef, bool) { g, ok := f[id]; return g, ok }

func svcCap(n uint64) *uint64 { return &n }

// svcGrant is valid for an hour, allows lint/invoke, cap 100.
func svcGrant(conn, proctor, cortex string) GrantRef {
	return GrantRef{
		GrantID: "grant-" + cortex, ConnectionID: conn, ProctorID: proctor, CortexID: cortex,
		StemID: "stem-1", HoldID: "hold-" + conn, ExpiresAt: svcNow.Add(time.Hour), CapNRN: svcCap(100),
		Resources: []string{"knirv://skill/lint"}, Actions: []string{"invoke"},
	}
}

func svcReq(id, conn string, spend uint64) Request {
	return Request{
		RequestID: id, ConnectionID: conn, StemID: "stem-1", Resource: "knirv://skill/lint", Action: "invoke",
		MaxSpendNRN: spend, MaxUses: 2, TTL: 10 * time.Minute,
	}
}

func svcOne(t *testing.T) (*Proctor, GrantRef) {
	t.Helper()
	g := svcGrant("conn-a", "proctor-a", "cortex-a")
	s, err := NewService(ServiceConfig{ServerID: "server-1", Facts: svcFacts{"conn-a": g}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.ProctorFor("conn-a")
	if err != nil {
		t.Fatal(err)
	}
	return p, g
}

func TestCheckAllowsInScopeRequestAndEmitsBothRecords(t *testing.T) {
	p, g := svcOne(t)
	d, err := p.Check(g, svcReq("r1", "conn-a", 40), svcNow)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	h, k := d.Hold, d.Ticket
	if h.RequestID != "r1" || h.ProctorID != "proctor-a" || h.ConnectionID != "conn-a" || h.GrantID != "grant-cortex-a" ||
		h.HoldID != "hold-conn-a" || h.AmountNRN != 40 || !h.ExpiresAt.Equal(svcNow.Add(10*time.Minute)) {
		t.Fatalf("hold request = %+v", h)
	}
	if k.RequestID != "r1" || k.ProctorID != "proctor-a" || k.ConnectionID != "conn-a" || k.CortexID != "cortex-a" ||
		k.StemID != "stem-1" || k.Resource != "knirv://skill/lint" || k.Action != "invoke" ||
		k.MaxSpendNRN != 40 || k.MaxUses != 2 || !k.ExpiresAt.Equal(h.ExpiresAt) {
		t.Fatalf("ticket request = %+v", k)
	}
	if p.CommittedNRN() != 40 || len(p.Requests()) != 1 {
		t.Fatalf("committed=%d requests=%d", p.CommittedNRN(), len(p.Requests()))
	}
}

func TestTicketExpiryIsClampedToTheGrantExpiry(t *testing.T) {
	p, g := svcOne(t)
	r := svcReq("r1", "conn-a", 1)
	r.TTL = 5 * time.Hour
	d, err := p.Check(g, r, svcNow)
	if err != nil || !d.Ticket.ExpiresAt.Equal(g.ExpiresAt) || !d.Hold.ExpiresAt.Equal(g.ExpiresAt) {
		t.Fatalf("decision=%+v err=%v, want expiry clamped to %v", d, err, g.ExpiresAt)
	}
}

// Each refusal is checked alone, and each leaves nothing recorded.
func TestCheckRefusesAndRecordsNothing(t *testing.T) {
	rows := []struct {
		name string
		edit func(*GrantRef, *Request, *time.Time)
		want error
	}{
		{"resource outside scope", func(g *GrantRef, r *Request, n *time.Time) { r.Resource = "knirv://skill/other" }, ErrOutOfScope},
		{"action outside scope", func(g *GrantRef, r *Request, n *time.Time) { r.Action = "delete" }, ErrOutOfScope},
		{"empty scope allows nothing", func(g *GrantRef, r *Request, n *time.Time) { g.Resources, g.Actions = nil, nil }, ErrOutOfScope},
		{"prefix is not a wildcard", func(g *GrantRef, r *Request, n *time.Time) { g.Resources = []string{"knirv://skill/*"} }, ErrOutOfScope},
		{"expired", func(g *GrantRef, r *Request, n *time.Time) { *n = g.ExpiresAt.Add(time.Second) }, ErrGrantExpired},
		{"expires exactly now", func(g *GrantRef, r *Request, n *time.Time) { *n = g.ExpiresAt }, ErrGrantExpired},
		{"grant without expiry", func(g *GrantRef, r *Request, n *time.Time) { g.ExpiresAt = time.Time{} }, ErrGrantNoExpiry},
		{"over cap in one request", func(g *GrantRef, r *Request, n *time.Time) { r.MaxSpendNRN = 101 }, ErrOverCap},
		{"spend with no cap", func(g *GrantRef, r *Request, n *time.Time) { g.CapNRN = nil }, ErrNoCap},
		{"other stem", func(g *GrantRef, r *Request, n *time.Time) { r.StemID = "stem-2" }, ErrWrongStem},
		{"grant for another connection", func(g *GrantRef, r *Request, n *time.Time) { g.ConnectionID = "conn-b" }, ErrGrantMismatch},
		{"grant for another proctor", func(g *GrantRef, r *Request, n *time.Time) { g.ProctorID = "proctor-b" }, ErrGrantMismatch},
		{"grant without id", func(g *GrantRef, r *Request, n *time.Time) { g.GrantID = "" }, ErrGrantMismatch},
		{"request for another connection", func(g *GrantRef, r *Request, n *time.Time) { r.ConnectionID = "conn-b" }, ErrBadRequest},
		{"no request id", func(g *GrantRef, r *Request, n *time.Time) { r.RequestID = "" }, ErrBadRequest},
		{"no uses", func(g *GrantRef, r *Request, n *time.Time) { r.MaxUses = 0 }, ErrBadRequest},
		{"no ttl", func(g *GrantRef, r *Request, n *time.Time) { r.TTL = 0 }, ErrBadRequest},
		{"no resource", func(g *GrantRef, r *Request, n *time.Time) { r.Resource = "" }, ErrBadRequest},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			p, g := svcOne(t)
			r, now := svcReq("r1", "conn-a", 10), svcNow
			row.edit(&g, &r, &now)
			d, err := p.Check(g, r, now)
			if !errors.Is(err, row.want) {
				t.Fatalf("err = %v, want %v", err, row.want)
			}
			if !reflect.DeepEqual(d, Decision{}) || p.CommittedNRN() != 0 || len(p.Requests()) != 0 {
				t.Fatalf("a refusal left state behind: %+v committed=%d", d, p.CommittedNRN())
			}
		})
	}
}

func TestZeroSpendRequestNeedsNoCap(t *testing.T) {
	p, g := svcOne(t)
	g.CapNRN = nil
	if _, err := p.Check(g, svcReq("r1", "conn-a", 0), svcNow); err != nil {
		t.Fatalf("zero-spend request without a cap: %v", err)
	}
}

func TestCapIsCumulativeAndExactAtTheEdge(t *testing.T) {
	p, g := svcOne(t)
	for i, spend := range []uint64{60, 40} { // 100 exactly
		if _, err := p.Check(g, svcReq("r"+strconv.Itoa(i), "conn-a", spend), svcNow); err != nil {
			t.Fatalf("request %d (%d NRN): %v", i, spend, err)
		}
	}
	if _, err := p.Check(g, svcReq("r2", "conn-a", 1), svcNow); !errors.Is(err, ErrOverCap) {
		t.Fatalf("one over the cap: err = %v, want ErrOverCap", err)
	}
	if p.CommittedNRN() != 100 {
		t.Fatalf("committed = %d, want 100", p.CommittedNRN())
	}
	// A huge request must not wrap around the arithmetic.
	if _, err := p.Check(g, svcReq("r3", "conn-a", ^uint64(0)), svcNow); !errors.Is(err, ErrOverCap) {
		t.Fatalf("max uint64 request: err = %v, want ErrOverCap", err)
	}
}

func TestRetryOfARecordedRequestIsNotCountedTwice(t *testing.T) {
	p, g := svcOne(t)
	first, err := p.Check(g, svcReq("r1", "conn-a", 70), svcNow)
	if err != nil {
		t.Fatal(err)
	}
	again, err := p.Check(g, svcReq("r1", "conn-a", 70), svcNow.Add(time.Minute))
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatalf("retry = %+v, %v; want the first records", again, err)
	}
	if p.CommittedNRN() != 70 || len(p.Requests()) != 1 {
		t.Fatalf("retry changed state: committed=%d", p.CommittedNRN())
	}
	if _, err := p.Check(g, svcReq("r1", "conn-a", 71), svcNow); !errors.Is(err, ErrRequestConflict) {
		t.Fatalf("same id other amount: err = %v, want ErrRequestConflict", err)
	}
}

// Advice never authorises: it cannot widen the scope and a "deny" does not decide.
func TestAdviceNeverAuthorises(t *testing.T) {
	p, g := svcOne(t)
	r := svcReq("r1", "conn-a", 1)
	r.Resource, r.Advice = "knirv://skill/other", "allow"
	if _, err := p.Check(g, r, svcNow); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("advice 'allow' on an out-of-scope request: err = %v", err)
	}
	r = svcReq("r2", "conn-a", 1)
	r.Advice = "deny"
	d, err := p.Check(g, r, svcNow)
	if err != nil || d.Ticket.Advice != "deny" {
		t.Fatalf("in-scope request with advice 'deny': %+v, %v (decision is deterministic; advice is recorded only)", d, err)
	}
}

func TestClosedProctorRefusesEverything(t *testing.T) {
	p, g := svcOne(t)
	if _, err := p.Check(g, svcReq("r1", "conn-a", 5), svcNow); err != nil {
		t.Fatal(err)
	}
	p.Close()
	p.Close()
	if _, err := p.Check(g, svcReq("r2", "conn-a", 5), svcNow); !errors.Is(err, ErrClosed) {
		t.Fatalf("after Close: err = %v, want ErrClosed", err)
	}
	// Even a retry of an earlier request is refused: a closed Proctor answers nothing.
	if _, err := p.Check(g, svcReq("r1", "conn-a", 5), svcNow); !errors.Is(err, ErrClosed) {
		t.Fatalf("retry after Close: err = %v, want ErrClosed", err)
	}
	if len(p.Requests()) != 1 {
		t.Fatal("Close dropped the records already produced")
	}
}

// Two Cortexes on one Stem are two Connections and get two Proctors with
// separate caps and records (same idea as the connection package's
// TestSecondCortexOnSameStemGetsDistinctProctor).
func TestTwoCortexesOnOneStemGetTwoProctors(t *testing.T) {
	ga := svcGrant("conn-a", "proctor-a", "cortex-a")
	gb := svcGrant("conn-b", "proctor-b", "cortex-b")
	s, err := NewService(ServiceConfig{ServerID: "server-1", Facts: svcFacts{"conn-a": ga, "conn-b": gb}})
	if err != nil {
		t.Fatal(err)
	}
	pa, err := s.ProctorFor("conn-a")
	if err != nil {
		t.Fatal(err)
	}
	pb, err := s.ProctorFor("conn-b")
	if err != nil {
		t.Fatal(err)
	}
	if pa == pb || pa.ID() == pb.ID() || pa.ConnectionID() == pb.ConnectionID() {
		t.Fatalf("one stem, two cortexes share a proctor: %v / %v", pa, pb)
	}
	if again, _ := s.ProctorFor("conn-a"); again != pa {
		t.Fatal("the same connection must get the same proctor")
	}
	if _, err := pa.Check(ga, svcReq("r1", "conn-a", 100), svcNow); err != nil {
		t.Fatal(err)
	}
	// A's full cap does not use B's; A's grant does not open B's Proctor.
	if _, err := pb.Check(gb, svcReq("r1", "conn-b", 100), svcNow); err != nil {
		t.Fatalf("b's own cap was affected by a: %v", err)
	}
	if _, err := pb.Check(ga, svcReq("r2", "conn-b", 1), svcNow); !errors.Is(err, ErrGrantMismatch) {
		t.Fatalf("a's grant on b's proctor: err = %v, want ErrGrantMismatch", err)
	}
	pa.Close()
	if _, err := pb.Check(gb, svcReq("r3", "conn-b", 0), svcNow); err != nil {
		t.Fatalf("closing a's proctor stopped b's: %v", err)
	}
	if pa.CommittedNRN() != 100 || pb.CommittedNRN() != 100 {
		t.Fatalf("committed a=%d b=%d", pa.CommittedNRN(), pb.CommittedNRN())
	}
}

func TestProctorForRefusesUnknownEmptyAndSharedIDs(t *testing.T) {
	ga := svcGrant("conn-a", "proctor-x", "cortex-a")
	gb := svcGrant("conn-b", "proctor-x", "cortex-b") // same proctor id: a facts bug
	gc := svcGrant("conn-c", "", "cortex-c")
	gd := svcGrant("conn-d", "proctor-d", "cortex-d")
	gd.ConnectionID = "conn-other" // fact row names another connection
	s, err := NewService(ServiceConfig{ServerID: "server-1", Facts: svcFacts{"conn-a": ga, "conn-b": gb, "conn-c": gc, "conn-d": gd}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProctorFor("nope"); !errors.Is(err, ErrUnknownConn) {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := s.ProctorFor(""); !errors.Is(err, ErrUnknownConn) {
		t.Fatalf("empty connection id: %v", err)
	}
	if _, err := s.ProctorFor("conn-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProctorFor("conn-b"); !errors.Is(err, ErrProctorIDReused) {
		t.Fatalf("shared proctor id: %v", err)
	}
	if _, err := s.ProctorFor("conn-c"); !errors.Is(err, ErrNoProctorID) {
		t.Fatalf("empty proctor id: %v", err)
	}
	if _, err := s.ProctorFor("conn-d"); !errors.Is(err, ErrUnknownConn) {
		t.Fatalf("mismatched facts row: %v", err)
	}
}

func TestNewServiceRequiresFactsAndServerID(t *testing.T) {
	if _, err := NewService(ServiceConfig{ServerID: "s"}); !errors.Is(err, ErrNoFacts) {
		t.Fatalf("no facts: %v", err)
	}
	if _, err := NewService(ServiceConfig{Facts: svcFacts{}}); !errors.Is(err, ErrNoServerID) {
		t.Fatalf("no server id: %v", err)
	}
}

func TestRequestTableIsBoundedAndFailsClosed(t *testing.T) {
	g := svcGrant("conn-a", "proctor-a", "cortex-a")
	s, _ := NewService(ServiceConfig{ServerID: "server-1", Facts: svcFacts{"conn-a": g}, MaxRequests: 2})
	p, _ := s.ProctorFor("conn-a")
	for i := 0; i < 2; i++ {
		if _, err := p.Check(g, svcReq("r"+strconv.Itoa(i), "conn-a", 1), svcNow); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Check(g, svcReq("r2", "conn-a", 1), svcNow); !errors.Is(err, ErrRequestTableFull) {
		t.Fatalf("full table: err = %v, want ErrRequestTableFull", err)
	}
	if p.CommittedNRN() != 2 {
		t.Fatalf("a refused request was counted: %d", p.CommittedNRN())
	}
}

// Concurrent requests can never commit more than the cap (run with -race).
func TestConcurrentChecksNeverExceedTheCap(t *testing.T) {
	p, g := svcOne(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := uint64(0)
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := p.Check(g, svcReq("r"+strconv.Itoa(i), "conn-a", 7), svcNow); err == nil {
				mu.Lock()
				allowed += 7
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if allowed > 100 || allowed != p.CommittedNRN() || allowed != 98 { // 14 requests of 7 fit under 100
		t.Fatalf("allowed=%d committed=%d, want 98 (14 x 7 under a cap of 100)", allowed, p.CommittedNRN())
	}
}

// §6.2 :172-178: the Proctor does not check tickets and does not sign. No method
// of either type may be a verify, sign or admit method.
func TestNoTicketVerifyOrSignMethods(t *testing.T) {
	banned := []string{"verify", "sign", "admit", "validate", "authenticate"}
	for _, typ := range []reflect.Type{reflect.TypeOf(&Service{}), reflect.TypeOf(&Proctor{})} {
		for i := 0; i < typ.NumMethod(); i++ {
			name := strings.ToLower(typ.Method(i).Name)
			for _, b := range banned {
				if strings.Contains(name, b) {
					t.Errorf("%s has method %s: the Proctor must not verify tickets or sign", typ, typ.Method(i).Name)
				}
			}
		}
	}
}

// service.go may import only what reconcile.go may: no signing or crypto code,
// and not the connection package (the grant facts come in through GrantRef).
func TestServiceFileImportsNoSigningCryptoOrConnectionCode(t *testing.T) {
	// math/big is arithmetic only (Q506 T2: the cap check is in base units); it is not crypto.
	allowed := map[string]bool{"errors": true, "fmt": true, "math/big": true, "sort": true, "sync": true, "time": true}
	src, err := os.ReadFile("service.go")
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "service.go", src, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Imports) == 0 {
		t.Fatal("no imports found: the check did not run")
	}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		if !allowed[path] {
			t.Errorf("service.go imports %q; the Proctor holds no keys and verifies no tickets", path)
		}
	}
}

// WIRING HARD LINE 1 (V M2-2b N1): Check believes the GrantRef it is handed. The
// facts source is read once, by ProctorFor, to bind ids; a presented GrantRef with
// a larger cap is honoured. This pins that behaviour so nobody assumes Check
// re-reads the store: the wiring unit must build the GrantRef from the verified
// Connection/store, never from a request. If Check starts re-reading Facts, update
// this test and the list in service.go together.
func TestWiringRuleCheckTrustsThePresentedGrantRef(t *testing.T) {
	p, stored := svcOne(t) // the stored grant has cap 100
	inflated := stored
	inflated.CapNRN = svcCap(1000)
	if _, err := p.Check(inflated, svcReq("r1", "conn-a", 500), svcNow); err != nil {
		t.Fatalf("a presented GrantRef is honoured as given (wiring must supply the verified one): %v", err)
	}
	// With the verified GrantRef the same request is over the cap.
	p2, stored2 := svcOne(t)
	if _, err := p2.Check(stored2, svcReq("r1", "conn-a", 500), svcNow); !errors.Is(err, ErrOverCap) {
		t.Fatalf("verified grant, 500 NRN under a cap of 100: err = %v, want ErrOverCap", err)
	}
}

// WIRING HARD LINE 2 (V M2-2b N3): the grant does not bound MaxUses, and the TTL is
// only clamped to the grant's expiry. A cap on uses and ticket lifetime belongs in
// the wiring unit or the root's ticket route.
func TestWiringRuleGrantDoesNotBoundMaxUses(t *testing.T) {
	p, g := svcOne(t)
	r := svcReq("r1", "conn-a", 1)
	r.MaxUses = ^uint32(0)
	d, err := p.Check(g, r, svcNow)
	if err != nil || d.Ticket.MaxUses != ^uint32(0) {
		t.Fatalf("MaxUses is passed through unbounded today: %+v, %v (a use cap must be added by the wiring unit or the root)", d, err)
	}
}
