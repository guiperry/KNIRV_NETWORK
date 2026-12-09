package connection

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

var testNow = time.Unix(1_800_000_000, 0)

// fakeVerifier maps a presented grant (its bytes are the lookup key) to the
// fields a real verifier would return after checking the owner signature.
type fakeVerifier map[string]GrantRef

func (f fakeVerifier) VerifyGrant(presented []byte, _ time.Time) (GrantRef, error) {
	ref, ok := f[string(presented)]
	if !ok {
		return GrantRef{}, errors.New("bad signature")
	}
	return ref, nil
}

type fakeReleaser struct {
	fail  bool
	calls []string
}

func (f *fakeReleaser) ReleaseAllowance(connectionID string) error {
	f.calls = append(f.calls, connectionID)
	if f.fail {
		return errors.New("ledger down")
	}
	return nil
}

func grant(id, cortexID, stemID string) GrantRef {
	return GrantRef{
		GrantID:       id,
		CortexID:      cortexID,
		StemID:        stemID,
		ExpiresAtUnix: uint64(testNow.Unix()) + 3600,
	}
}

func newTestService(t *testing.T, v GrantVerifier, r AllowanceReleaser) *Service {
	t.Helper()
	s, err := NewService("server-1", v, r)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	n := 0
	s.newID = func() (string, error) {
		n++
		return fmt.Sprintf("conn-%d", n), nil
	}
	return s
}

func TestNewServiceFailsClosed(t *testing.T) {
	if _, err := NewService("server-1", nil, nil); !errors.Is(err, ErrNoVerifier) {
		t.Fatalf("nil verifier: got %v, want ErrNoVerifier", err)
	}
	if _, err := NewService("", fakeVerifier{}, nil); !errors.Is(err, ErrNoServerID) {
		t.Fatalf("empty server id: got %v, want ErrNoServerID", err)
	}
}

func TestRandomConnectionIDsDiffer(t *testing.T) {
	a, err := randomConnectionID()
	if err != nil {
		t.Fatal(err)
	}
	b, err := randomConnectionID()
	if err != nil {
		t.Fatal(err)
	}
	if a == b || len(a) != len("conn-")+32 {
		t.Fatalf("ids %q and %q must differ and carry 16 random bytes", a, b)
	}
}

func TestBindUnderValidGrant(t *testing.T) {
	capNRN := uint64(500)
	ref := grant("g1", "cortex-a", "stem-1")
	ref.SpendingCapNRN = &capNRN
	s := newTestService(t, fakeVerifier{"G1": ref}, nil)

	c, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow)
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if c.Status != StatusActive || c.GrantID != "g1" || c.CortexID != "cortex-a" || c.StemID != "stem-1" {
		t.Fatalf("unexpected connection: %+v", c)
	}
	if c.SpendingCapNRN == nil || *c.SpendingCapNRN != 500 {
		t.Fatalf("spending cap not carried from the grant: %+v", c.SpendingCapNRN)
	}
	if c.GrantExpiresAtUnix != ref.ExpiresAtUnix || c.BoundAtUnix != testNow.Unix() {
		t.Fatalf("expiry or bind time wrong: %+v", c)
	}
	if c.Proctor.ConnectionID != c.ConnectionID || c.Proctor.ServerID != "server-1" {
		t.Fatalf("proctor row is not keyed by this connection: %+v", c.Proctor)
	}
	if c.Proctor.ProctorID != ProctorIDFor("server-1", c.ConnectionID) || c.Proctor.ProctorID == "" {
		t.Fatalf("unexpected proctor id %q", c.Proctor.ProctorID)
	}
	if err := s.Authorize(c.ConnectionID, "stem-1", testNow); err != nil {
		t.Fatalf("Authorize on a bound connection: %v", err)
	}
	// The returned value is a copy: editing it must not change the table.
	*c.SpendingCapNRN = 9
	got, ok := s.Get(c.ConnectionID)
	if !ok || *got.SpendingCapNRN != 500 {
		t.Fatalf("caller edit leaked into the table: %+v", got)
	}
}

func TestSecondCortexOnSameStemGetsDistinctProctor(t *testing.T) {
	s := newTestService(t, fakeVerifier{
		"GA": grant("ga", "cortex-a", "stem-1"),
		"GB": grant("gb", "cortex-b", "stem-1"),
	}, nil)

	a, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("GA")}, testNow)
	if err != nil {
		t.Fatalf("Bind a: %v", err)
	}
	b, err := s.Bind(BindRequest{CortexID: "cortex-b", StemID: "stem-1", Grant: []byte("GB")}, testNow)
	if err != nil {
		t.Fatalf("Bind b: %v", err)
	}
	if a.ConnectionID == b.ConnectionID {
		t.Fatalf("two cortexes share connection %q", a.ConnectionID)
	}
	if a.Proctor.ProctorID == b.Proctor.ProctorID {
		t.Fatalf("two cortexes on one stem share proctor %q", a.Proctor.ProctorID)
	}
	pa, err := s.ProctorFor(a.ConnectionID)
	if err != nil || pa.ConnectionID != a.ConnectionID {
		t.Fatalf("ProctorFor a: %+v, %v", pa, err)
	}
	pb, err := s.ProctorFor(b.ConnectionID)
	if err != nil || pb.ConnectionID != b.ConnectionID {
		t.Fatalf("ProctorFor b: %+v, %v", pb, err)
	}
}

func TestDisconnectRejectsFurtherRequests(t *testing.T) {
	s := newTestService(t, fakeVerifier{
		"GA": grant("ga", "cortex-a", "stem-1"),
		"GB": grant("gb", "cortex-b", "stem-1"),
	}, nil)
	a, _ := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("GA")}, testNow)
	b, _ := s.Bind(BindRequest{CortexID: "cortex-b", StemID: "stem-1", Grant: []byte("GB")}, testNow)

	later := testNow.Add(time.Minute)
	if err := s.Disconnect(a.ConnectionID, later); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if err := s.Authorize(a.ConnectionID, "stem-1", later); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("request after disconnect: got %v, want ErrDisconnected", err)
	}
	if _, err := s.ProctorFor(a.ConnectionID); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("proctor after disconnect: got %v, want ErrDisconnected", err)
	}
	got, _ := s.Get(a.ConnectionID)
	if got.Status != StatusDisconnected || got.DisconnectedAtUnix != later.Unix() || got.Proctor.ReleasedAtUnix != later.Unix() {
		t.Fatalf("disconnect not recorded: %+v", got)
	}
	// The same Stem's other Connection is untouched.
	if err := s.Authorize(b.ConnectionID, "stem-1", later); err != nil {
		t.Fatalf("other connection on the same stem was affected: %v", err)
	}
	// A second disconnect is a no-op and keeps the first timestamp.
	if err := s.Disconnect(a.ConnectionID, later.Add(time.Hour)); err != nil {
		t.Fatalf("second Disconnect: %v", err)
	}
	got, _ = s.Get(a.ConnectionID)
	if got.DisconnectedAtUnix != later.Unix() {
		t.Fatalf("second disconnect moved the timestamp: %+v", got)
	}
	if err := s.Disconnect("conn-missing", later); !errors.Is(err, ErrUnknownConnection) {
		t.Fatalf("unknown disconnect: got %v, want ErrUnknownConnection", err)
	}
}

func TestBindRefusesBadGrants(t *testing.T) {
	noExpiry := grant("g-noexp", "cortex-a", "stem-1")
	noExpiry.ExpiresAtUnix = 0
	expired := grant("g-exp", "cortex-a", "stem-1")
	expired.ExpiresAtUnix = uint64(testNow.Unix()) // expires_at == now is expired
	s := newTestService(t, fakeVerifier{
		"OTHER-CORTEX": grant("g2", "cortex-z", "stem-1"),
		"OTHER-STEM":   grant("g3", "cortex-a", "stem-9"),
		"NO-EXPIRY":    noExpiry,
		"EXPIRED":      expired,
		"NO-ID":        grant("", "cortex-a", "stem-1"),
	}, nil)

	cases := []struct {
		name string
		req  BindRequest
		want error
	}{
		{"missing cortex", BindRequest{StemID: "stem-1", Grant: []byte("X")}, ErrBadRequest},
		{"missing stem", BindRequest{CortexID: "cortex-a", Grant: []byte("X")}, ErrBadRequest},
		{"missing grant", BindRequest{CortexID: "cortex-a", StemID: "stem-1"}, ErrBadRequest},
		{"verifier refuses", BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("FORGED")}, ErrGrantRejected},
		{"grant names another cortex", BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("OTHER-CORTEX")}, ErrGrantMismatch},
		{"grant names another stem", BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("OTHER-STEM")}, ErrGrantMismatch},
		{"no expiry", BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("NO-EXPIRY")}, ErrGrantNoExpiry},
		{"expired", BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("EXPIRED")}, ErrGrantExpired},
		{"empty grant id", BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("NO-ID")}, ErrGrantRejected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := s.Bind(tc.req, testNow)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if c.ConnectionID != "" {
				t.Fatalf("a refused bind returned a connection: %+v", c)
			}
		})
	}
	if len(s.byID) != 0 || len(s.byGrant) != 0 || len(s.byPair) != 0 {
		t.Fatalf("a refused bind left state behind: %d/%d/%d", len(s.byID), len(s.byGrant), len(s.byPair))
	}
}

func TestGrantBindsOnceAndPairHoldsOneActiveConnection(t *testing.T) {
	s := newTestService(t, fakeVerifier{
		"G1": grant("g1", "cortex-a", "stem-1"),
		"G2": grant("g2", "cortex-a", "stem-1"),
	}, nil)
	req1 := BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}
	req2 := BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G2")}

	first, err := s.Bind(req1, testNow)
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if _, err := s.Bind(req1, testNow); !errors.Is(err, ErrGrantAlreadyBound) {
		t.Fatalf("same grant twice: got %v, want ErrGrantAlreadyBound", err)
	}
	if _, err := s.Bind(req2, testNow); !errors.Is(err, ErrPairAlreadyBound) {
		t.Fatalf("second grant on an active pair: got %v, want ErrPairAlreadyBound", err)
	}
	if err := s.Disconnect(first.ConnectionID, testNow); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	// A disconnected grant does not bind again; a fresh grant does, with a new
	// Connection and a new Proctor.
	if _, err := s.Bind(req1, testNow); !errors.Is(err, ErrGrantAlreadyBound) {
		t.Fatalf("rebind of a disconnected grant: got %v, want ErrGrantAlreadyBound", err)
	}
	second, err := s.Bind(req2, testNow)
	if err != nil {
		t.Fatalf("Bind with a fresh grant after disconnect: %v", err)
	}
	if second.ConnectionID == first.ConnectionID || second.Proctor.ProctorID == first.Proctor.ProctorID {
		t.Fatalf("reconnect reused the connection or proctor: %+v / %+v", first, second)
	}
}

func TestAuthorizeRefusals(t *testing.T) {
	s := newTestService(t, fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1")}, nil)
	c, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow)
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if err := s.Authorize("conn-missing", "stem-1", testNow); !errors.Is(err, ErrUnknownConnection) {
		t.Fatalf("unknown connection: got %v", err)
	}
	if err := s.Authorize(c.ConnectionID, "stem-2", testNow); !errors.Is(err, ErrStemMismatch) {
		t.Fatalf("another stem on this connection: got %v", err)
	}
	atExpiry := time.Unix(int64(c.GrantExpiresAtUnix), 0)
	if err := s.Authorize(c.ConnectionID, "stem-1", atExpiry.Add(-time.Second)); err != nil {
		t.Fatalf("one second before expiry: got %v", err)
	}
	if err := s.Authorize(c.ConnectionID, "stem-1", atExpiry); !errors.Is(err, ErrGrantExpired) {
		t.Fatalf("at expiry: got %v, want ErrGrantExpired", err)
	}
}

func TestDisconnectReleasesAllowanceAndRetries(t *testing.T) {
	rel := &fakeReleaser{fail: true}
	s := newTestService(t, fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1")}, rel)
	c, err := s.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow)
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}

	if err := s.Disconnect(c.ConnectionID, testNow); err == nil {
		t.Fatal("a failed release must be reported")
	}
	// The release failed, but the Stem is refused all the same.
	if err := s.Authorize(c.ConnectionID, "stem-1", testNow); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("after a failed release: got %v, want ErrDisconnected", err)
	}
	if got, _ := s.Get(c.ConnectionID); got.AllowanceReleased {
		t.Fatal("allowance marked released after a failed release")
	}

	rel.fail = false
	if err := s.Disconnect(c.ConnectionID, testNow); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got, _ := s.Get(c.ConnectionID); !got.AllowanceReleased {
		t.Fatal("allowance not marked released after a successful retry")
	}
	if err := s.Disconnect(c.ConnectionID, testNow); err != nil {
		t.Fatalf("third Disconnect: %v", err)
	}
	if len(rel.calls) != 2 || rel.calls[0] != c.ConnectionID || rel.calls[1] != c.ConnectionID {
		t.Fatalf("release calls = %v, want two calls for %s", rel.calls, c.ConnectionID)
	}
}
