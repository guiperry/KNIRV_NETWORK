package connection

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func storedConn(id, cortexID, stemID, grantID string) Connection {
	capNRN := uint64(500)
	return Connection{
		ConnectionID: id, CortexID: cortexID, StemID: stemID, GrantID: grantID,
		GrantExpiresAtUnix: uint64(testNow.Unix()) + 3600, SpendingCapNRN: &capNRN,
		Status: StatusActive, BoundAtUnix: testNow.Unix(), HoldID: "hold-" + id,
		Proctor: ProctorAssignment{ConnectionID: id, ProctorID: ProctorIDFor("server-1", id), ServerID: "server-1", AssignedAtUnix: testNow.Unix()},
	}
}

// storeContract is the behaviour every Store must show. newStore returns a fresh store.
func storeContract(t *testing.T, newStore func(t *testing.T) Store) {
	t.Run("round trip keeps every field incl. HoldID and the cap", func(t *testing.T) {
		s := newStore(t)
		want := storedConn("c1", "cortex-a", "stem-1", "g1")
		if err := s.Put(want); err != nil {
			t.Fatal(err)
		}
		got, ok, err := s.Get("c1")
		if err != nil || !ok {
			t.Fatalf("Get = (%v, %v)", ok, err)
		}
		if got.HoldID != "hold-c1" || got.SpendingCapNRN == nil || *got.SpendingCapNRN != 500 || got.Proctor.ProctorID != want.Proctor.ProctorID || got.GrantID != "g1" {
			t.Fatalf("round trip = %+v", got)
		}
		if _, ok, _ := s.Get("nope"); ok {
			t.Fatal("unknown id found")
		}
	})

	t.Run("returned values are copies", func(t *testing.T) {
		s := newStore(t)
		if err := s.Put(storedConn("c1", "cortex-a", "stem-1", "g1")); err != nil {
			t.Fatal(err)
		}
		got, _, _ := s.Get("c1")
		got.Status = StatusDisconnected
		*got.SpendingCapNRN = 1
		again, _, _ := s.Get("c1")
		if again.Status != StatusActive || *again.SpendingCapNRN != 500 {
			t.Fatalf("a caller changed the stored value: %+v", again)
		}
	})

	t.Run("a grant binds once, kept after disconnect", func(t *testing.T) {
		s := newStore(t)
		c := storedConn("c1", "cortex-a", "stem-1", "g1")
		if err := s.Put(c); err != nil {
			t.Fatal(err)
		}
		if err := s.Put(storedConn("c2", "cortex-b", "stem-2", "g1")); !errors.Is(err, ErrGrantAlreadyBound) {
			t.Fatalf("same grant on another connection: %v", err)
		}
		c.Status = StatusDisconnected
		if err := s.Put(c); err != nil {
			t.Fatal(err)
		}
		if err := s.Put(storedConn("c3", "cortex-a", "stem-1", "g1")); !errors.Is(err, ErrGrantAlreadyBound) {
			t.Fatalf("grant of a disconnected connection bound again: %v", err)
		}
		if id, ok, _ := s.ByGrant("g1"); !ok || id != "c1" {
			t.Fatalf("ByGrant = %q %v", id, ok)
		}
	})

	t.Run("a pair holds one active connection, freed by disconnect", func(t *testing.T) {
		s := newStore(t)
		c := storedConn("c1", "cortex-a", "stem-1", "g1")
		if err := s.Put(c); err != nil {
			t.Fatal(err)
		}
		if err := s.Put(storedConn("c2", "cortex-a", "stem-1", "g2")); !errors.Is(err, ErrPairAlreadyBound) {
			t.Fatalf("second active connection on a pair: %v", err)
		}
		if id, ok, _ := s.ByPair("cortex-a", "stem-1"); !ok || id != "c1" {
			t.Fatalf("ByPair = %q %v", id, ok)
		}
		c.Status = StatusDisconnected
		if err := s.Put(c); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := s.ByPair("cortex-a", "stem-1"); ok {
			t.Fatal("pair still active after disconnect")
		}
		if err := s.Put(storedConn("c2", "cortex-a", "stem-1", "g2")); err != nil {
			t.Fatalf("fresh grant after disconnect: %v", err)
		}
	})

	t.Run("an update never changes identity nor reactivates", func(t *testing.T) {
		s := newStore(t)
		c := storedConn("c1", "cortex-a", "stem-1", "g1")
		if err := s.Put(c); err != nil {
			t.Fatal(err)
		}
		moved := c
		moved.StemID = "stem-9"
		if err := s.Put(moved); !errors.Is(err, ErrStoreConflict) {
			t.Fatalf("identity change: %v", err)
		}
		c.Status = StatusDisconnected
		if err := s.Put(c); err != nil {
			t.Fatal(err)
		}
		c.Status = StatusActive
		if err := s.Put(c); !errors.Is(err, ErrStoreConflict) {
			t.Fatalf("reactivation: %v", err)
		}
	})

	t.Run("malformed connections are refused", func(t *testing.T) {
		s := newStore(t)
		bad := storedConn("c1", "cortex-a", "stem-1", "g1")
		bad.GrantID = ""
		if err := s.Put(bad); !errors.Is(err, ErrStoreConflict) {
			t.Fatalf("empty grant id: %v", err)
		}
		bad = storedConn("c1", "cortex-a", "stem-1", "g1")
		bad.Status = "weird"
		if err := s.Put(bad); !errors.Is(err, ErrStoreConflict) {
			t.Fatalf("unknown status: %v", err)
		}
		bad = storedConn("c1", "cortex-a", "stem-1", "g1")
		bad.Proctor.ConnectionID = "other"
		if err := s.Put(bad); !errors.Is(err, ErrStoreConflict) {
			t.Fatalf("proctor row of another connection: %v", err)
		}
		if _, ok, _ := s.Get("c1"); ok {
			t.Fatal("a refused write left a connection behind")
		}
	})
}

func TestMemoryStoreContract(t *testing.T) {
	storeContract(t, func(t *testing.T) Store { return NewMemoryStore() })
}

// Concurrent binds of ONE grant: exactly one winner (run with -race), on each store.
func concurrentBind(t *testing.T, newSvc func(prefix string) *Service) {
	t.Helper()
	const n = 16
	var wg sync.WaitGroup
	results := make(chan error, n)
	for i := 0; i < n; i++ {
		svc := newSvc(fmt.Sprintf("w%d", i))
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := svc.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, ErrGrantAlreadyBound), errors.Is(err, ErrPairAlreadyBound):
		default:
			t.Fatalf("unexpected bind error: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d binds of one grant succeeded, want exactly 1", wins)
	}
}

// prefixedService builds a Service over store whose connection ids carry prefix,
// so two services (or a restart) never mint the same id.
func prefixedService(t *testing.T, store Store, v GrantVerifier, r AllowanceReleaser, prefix string) *Service {
	t.Helper()
	s, err := NewServiceWithStore("server-1", v, r, store)
	if err != nil {
		t.Fatalf("NewServiceWithStore: %v", err)
	}
	n := 0
	s.newID = func() (string, error) {
		n++
		return fmt.Sprintf("conn-%s-%d", prefix, n), nil
	}
	return s
}

func TestConcurrentBindMemoryStoreOneWinner(t *testing.T) {
	store := NewMemoryStore()
	v := fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1")}
	concurrentBind(t, func(prefix string) *Service { return prefixedService(t, store, v, nil, prefix) })
}

func TestHoldIDRoundTripAndValidation(t *testing.T) {
	v := fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1"), "G2": grant("g2", "cortex-b", "stem-1")}
	s := prefixedService(t, NewMemoryStore(), v, nil, "x")
	c, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1"), HoldID: "hold-77"}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s.Get(c.ConnectionID)
	if !ok || got.HoldID != "hold-77" || c.HoldID != "hold-77" {
		t.Fatalf("HoldID bind = %q, get = %q", c.HoldID, got.HoldID)
	}
	plain, err := s.Bind(BindRequest{CortexID: "cortex-b", StemID: "stem-1", Grant: []byte("G2")}, testNow)
	if err != nil || plain.HoldID != "" {
		t.Fatalf("bind without a hold: %+v, %v", plain, err)
	}
	for _, bad := range []string{"a\nb", "a\x00b", string(make([]byte, maxHoldIDLen+1))} {
		if _, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-2", Grant: []byte("G1"), HoldID: bad}, testNow); !errors.Is(err, ErrBadHoldID) {
			t.Fatalf("hold id %q: got %v, want ErrBadHoldID", bad, err)
		}
	}
}

type fakeHoldReleaser struct {
	fakeReleaser
	holds []string
	fail  bool
}

func (f *fakeHoldReleaser) ReleaseHold(connectionID, holdID string) error {
	f.holds = append(f.holds, connectionID+"/"+holdID)
	if f.fail {
		return errors.New("oracle down")
	}
	return nil
}

func TestDisconnectNamesTheHoldWhenReleaserCanTakeIt(t *testing.T) {
	v := fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1"), "G2": grant("g2", "cortex-b", "stem-1")}
	rel := &fakeHoldReleaser{}
	s := prefixedService(t, NewMemoryStore(), v, rel, "x")
	withHold, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1"), HoldID: "hold-1"}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	noHold, err := s.Bind(BindRequest{CortexID: "cortex-b", StemID: "stem-1", Grant: []byte("G2")}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Disconnect(withHold.ConnectionID, testNow); err != nil {
		t.Fatal(err)
	}
	if len(rel.holds) != 1 || rel.holds[0] != withHold.ConnectionID+"/hold-1" || len(rel.calls) != 0 {
		t.Fatalf("hold release = %v, plain release = %v", rel.holds, rel.calls)
	}
	// A connection with no hold falls back to ReleaseAllowance.
	if err := s.Disconnect(noHold.ConnectionID, testNow); err != nil {
		t.Fatal(err)
	}
	if len(rel.calls) != 1 || rel.calls[0] != noHold.ConnectionID {
		t.Fatalf("fallback release = %v", rel.calls)
	}
	// A failed hold release is retried and then recorded.
	rel2 := &fakeHoldReleaser{fail: true}
	s2 := prefixedService(t, NewMemoryStore(), fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1")}, rel2, "y")
	c, _ := s2.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1"), HoldID: "hold-9"}, testNow)
	if err := s2.Disconnect(c.ConnectionID, testNow); err == nil {
		t.Fatal("a failed hold release was not reported")
	}
	rel2.fail = false
	if err := s2.Disconnect(c.ConnectionID, testNow); err != nil {
		t.Fatal(err)
	}
	if got, _ := s2.Get(c.ConnectionID); !got.AllowanceReleased || len(rel2.holds) != 2 {
		t.Fatalf("after retry: released=%v holds=%v", got.AllowanceReleased, rel2.holds)
	}
}

func TestNewServiceWithStoreRefusesNilStore(t *testing.T) {
	if _, err := NewServiceWithStore("server-1", fakeVerifier{}, nil, nil); !errors.Is(err, ErrNoStore) {
		t.Fatalf("nil store: %v", err)
	}
}

// failingStore fails every operation: the Service must refuse, never act.
type failingStore struct{ err error }

func (f failingStore) Put(Connection) error                        { return f.err }
func (f failingStore) Get(string) (Connection, bool, error)        { return Connection{}, false, f.err }
func (f failingStore) ByGrant(string) (string, bool, error)        { return "", false, f.err }
func (f failingStore) ByPair(string, string) (string, bool, error) { return "", false, f.err }

func TestServiceFailsClosedOnStoreErrors(t *testing.T) {
	v := fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1")}
	s := prefixedService(t, failingStore{err: errors.New("disk gone")}, v, nil, "x")
	if _, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow); !errors.Is(err, ErrStore) {
		t.Fatalf("Bind on a failing store: %v", err)
	}
	if err := s.Authorize("conn-x-1", "stem-1", testNow); !errors.Is(err, ErrStore) {
		t.Fatalf("Authorize on a failing store must refuse: %v", err)
	}
	if err := s.Disconnect("conn-x-1", testNow); !errors.Is(err, ErrStore) {
		t.Fatalf("Disconnect on a failing store: %v", err)
	}
	if _, err := s.ProctorFor("conn-x-1"); !errors.Is(err, ErrStore) {
		t.Fatalf("ProctorFor on a failing store: %v", err)
	}
	if _, ok := s.Get("conn-x-1"); ok {
		t.Fatal("Get returned a connection from a failing store")
	}
}

var _ = time.Second
