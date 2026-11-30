package tunnel

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// leaseClock is a manual clock injected into RegistryManager.now.
type leaseClock struct{ t time.Time }

func (c *leaseClock) now() time.Time          { return c.t }
func (c *leaseClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newLeaseTestRegistry(ttl time.Duration) (*RegistryManager, *leaseClock) {
	clock := &leaseClock{t: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	rm := NewRegistryManager(zap.NewNop())
	rm.now = clock.now
	rm.SetLeaseTTL(ttl)
	return rm, clock
}

func TestLeaseHTTPRegistrationExpiresWithoutRenewal(t *testing.T) {
	rm, clock := newLeaseTestRegistry(10 * time.Minute)

	if _, ok := rm.RegisterNodeViaAPI("dev-a", "chain-1", "203.0.113.5", 4001, "dev"); !ok {
		t.Fatal("initial registration refused")
	}

	clock.advance(9 * time.Minute)
	if n := rm.ExpireLeases(); n != 0 {
		t.Fatalf("released %d before lease end, want 0", n)
	}
	if rm.GetNodeByPeerId("dev-a") == nil {
		t.Fatal("node released before lease end")
	}

	clock.advance(2 * time.Minute)
	if n := rm.ExpireLeases(); n != 1 {
		t.Fatalf("released %d after lease end, want 1", n)
	}
	if rm.GetNodeByPeerId("dev-a") != nil || rm.GetNodeByChainId("chain-1") != nil {
		t.Fatal("expired node or chain mapping still present")
	}
}

func TestLeaseReRegisterRenews(t *testing.T) {
	rm, clock := newLeaseTestRegistry(10 * time.Minute)
	rm.RegisterNodeViaAPI("dev-a", "chain-1", "203.0.113.5", 4001, "dev")

	clock.advance(9 * time.Minute)
	rm.RegisterNodeViaAPI("dev-a", "chain-1", "203.0.113.5", 4001, "dev")

	clock.advance(9 * time.Minute) // 18 minutes after first registration
	if n := rm.ExpireLeases(); n != 0 {
		t.Fatalf("renewed registration released, want 0")
	}
	if rm.GetNodeByPeerId("dev-a") == nil {
		t.Fatal("renewed node missing")
	}
}

func TestLeaseTunnelAPIRegistrationExpires(t *testing.T) {
	rm, clock := newLeaseTestRegistry(5 * time.Minute)
	rm.RegisterNodeViaTunnelAPI("dev-t", "chain-t", "10.0.0.2", 4001, "dev", "relay.example", 9000)

	clock.advance(5 * time.Minute)
	if n := rm.ExpireLeases(); n != 1 {
		t.Fatalf("tunnel API registration released %d, want 1", n)
	}
}

func TestLeaseExpiryFreesChainForAnotherDevice(t *testing.T) {
	rm, clock := newLeaseTestRegistry(10 * time.Minute)
	rm.RegisterNodeViaAPI("dev-a", "chain-1", "203.0.113.5", 4001, "dev")

	if _, ok := rm.RegisterNodeViaAPI("dev-b", "chain-1", "203.0.113.6", 4001, "dev"); ok {
		t.Fatal("chain claimed by another device before lease expiry")
	}

	clock.advance(10 * time.Minute)
	rm.ExpireLeases()

	if _, ok := rm.RegisterNodeViaAPI("dev-b", "chain-1", "203.0.113.6", 4001, "dev"); !ok {
		t.Fatal("chain not claimable after owner lease expired")
	}
}

func TestLeaseExpiryReleasesAllChainMappingsOfDevice(t *testing.T) {
	rm, clock := newLeaseTestRegistry(10 * time.Minute)
	// Same device re-registers with a new chainId; the old mapping is kept
	// (pre-existing behaviour). Expiry must release both.
	rm.RegisterNodeViaAPI("dev-a", "chain-old", "203.0.113.5", 4001, "dev")
	rm.RegisterNodeViaAPI("dev-a", "chain-new", "203.0.113.5", 4001, "dev")

	clock.advance(10 * time.Minute)
	rm.ExpireLeases()

	for _, chain := range []string{"chain-old", "chain-new"} {
		if rm.GetNodeByChainId(chain) != nil {
			t.Fatalf("mapping %s survived expiry", chain)
		}
	}
}

func TestLeaseBootnodeNeverExpires(t *testing.T) {
	rm, clock := newLeaseTestRegistry(time.Minute)
	if err := rm.RegisterBootnode("boot-1", "chain-b", "198.51.100.1", 4001); err != nil {
		t.Fatalf("bootnode registration: %v", err)
	}

	clock.advance(24 * time.Hour)
	if n := rm.ExpireLeases(); n != 0 {
		t.Fatalf("bootnode released %d, want 0", n)
	}
	if _, err := rm.GetBootnodeByChainID("chain-b"); err != nil {
		t.Fatalf("bootnode lost: %v", err)
	}
}

func TestLeaseRawRegistrationRenewedByPing(t *testing.T) {
	rm, clock := newLeaseTestRegistry(10 * time.Minute)
	rm.RegisterNodeViaControlSocket("dev-r", "chain-r", "10.0.0.3", 4001, "dev", "sock-1", "relay.example", 9000)

	// A live node that PINGs every 5 minutes is never released.
	for i := 0; i < 6; i++ {
		clock.advance(5 * time.Minute)
		rm.RenewControlSocketLease("sock-1")
		if n := rm.ExpireLeases(); n != 0 {
			t.Fatalf("pinging node released at step %d", i)
		}
	}
	if rm.GetNodeByChainId("chain-r") == nil {
		t.Fatal("pinging node lost its chain mapping")
	}
}

func TestLeaseRawRegistrationReleasedWhenPingStops(t *testing.T) {
	rm, clock := newLeaseTestRegistry(10 * time.Minute)
	rm.RegisterNodeViaControlSocket("dev-r", "chain-r", "10.0.0.3", 4001, "dev", "sock-1", "relay.example", 9000)

	clock.advance(4 * time.Minute)
	rm.RenewControlSocketLease("sock-1")

	clock.advance(10 * time.Minute) // no PING for a full lease
	if n := rm.ExpireLeases(); n != 1 {
		t.Fatalf("silent raw node released %d, want 1", n)
	}
	if rm.GetNodeByChainId("chain-r") != nil {
		t.Fatal("silent raw node's chain mapping survived")
	}
}

func TestLeaseRenewUnknownSocketIsNoop(t *testing.T) {
	rm, clock := newLeaseTestRegistry(10 * time.Minute)
	rm.RegisterNodeViaAPI("dev-a", "chain-1", "203.0.113.5", 4001, "dev")

	clock.advance(9 * time.Minute)
	rm.RenewControlSocketLease("no-such-socket")
	rm.RenewControlSocketLease("")

	clock.advance(2 * time.Minute)
	if n := rm.ExpireLeases(); n != 1 {
		t.Fatalf("unknown-socket renewal extended an unrelated lease: released %d", n)
	}
}

func TestLeaseDeregisterClearsLease(t *testing.T) {
	rm, clock := newLeaseTestRegistry(10 * time.Minute)
	rm.RegisterNodeViaControlSocket("dev-r", "chain-r", "10.0.0.3", 4001, "dev", "sock-1", "relay.example", 9000)

	rm.DeregisterNodeByControlSocket("sock-1")
	clock.advance(time.Hour)
	if n := rm.ExpireLeases(); n != 0 {
		t.Fatalf("deregistered node counted as expired: %d", n)
	}
}

func TestLeaseDisabledWhenTTLNotPositive(t *testing.T) {
	rm, clock := newLeaseTestRegistry(0)
	rm.RegisterNodeViaAPI("dev-a", "chain-1", "203.0.113.5", 4001, "dev")

	clock.advance(365 * 24 * time.Hour)
	if n := rm.ExpireLeases(); n != 0 {
		t.Fatalf("registration expired with TTL disabled: %d", n)
	}
}

func TestLeaseTTLFromEnv(t *testing.T) {
	logger := zap.NewNop()

	cases := []struct {
		name string
		env  string
		want time.Duration
	}{
		{"unset uses default", "", DefaultNodeLeaseTTL},
		{"valid duration", "30m", 30 * time.Minute},
		{"unparseable uses default", "soon", DefaultNodeLeaseTTL},
		{"zero uses default", "0s", DefaultNodeLeaseTTL},
		{"negative uses default", "-5m", DefaultNodeLeaseTTL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(leaseTTLEnv, tc.env)
			if got := leaseTTLFromEnv(logger); got != tc.want {
				t.Fatalf("leaseTTLFromEnv(%q) = %v, want %v", tc.env, got, tc.want)
			}
		})
	}
}

// TestLeaseLapsedRawRegistrationNotRevivedByPing is the F1 regression: a PING
// that arrives after the lease lapsed but before the sweep must not extend it.
func TestLeaseLapsedRawRegistrationNotRevivedByPing(t *testing.T) {
	rm, clock := newLeaseTestRegistry(10 * time.Minute)
	rm.RegisterNodeViaControlSocket("dev-r", "chain-r", "10.0.0.3", 4001, "dev", "sock-1", "relay.example", 9000)

	clock.advance(11 * time.Minute) // lapsed; the sweep has not run yet
	if !rm.RenewControlSocketLease("sock-1") {
		t.Fatal("PING on a lapsed registration reported as renewed")
	}
	if n := rm.ExpireLeases(); n != 1 {
		t.Fatalf("lapsed registration revived by late PING: released %d, want 1", n)
	}
	if rm.GetNodeByChainId("chain-r") != nil {
		t.Fatal("lapsed chain mapping survived")
	}
}

// A PING at the exact expiry instant is already past the lease (the sweep
// releases at expiresAt too), so it must not renew.
func TestLeaseRenewAtExactExpiryIsLapsed(t *testing.T) {
	rm, clock := newLeaseTestRegistry(10 * time.Minute)
	rm.RegisterNodeViaControlSocket("dev-r", "chain-r", "10.0.0.3", 4001, "dev", "sock-1", "relay.example", 9000)

	clock.advance(10 * time.Minute)
	if !rm.RenewControlSocketLease("sock-1") {
		t.Fatal("PING at exact expiry renewed the lapsed lease")
	}
	if n := rm.ExpireLeases(); n != 1 {
		t.Fatalf("released %d at exact expiry, want 1", n)
	}
}

func TestLeaseLiveRawRenewalReportsNotLapsed(t *testing.T) {
	rm, clock := newLeaseTestRegistry(10 * time.Minute)
	rm.RegisterNodeViaControlSocket("dev-r", "chain-r", "10.0.0.3", 4001, "dev", "sock-1", "relay.example", 9000)

	clock.advance(9 * time.Minute)
	if rm.RenewControlSocketLease("sock-1") {
		t.Fatal("PING within the lease reported as lapsed")
	}
	if rm.RenewControlSocketLease("no-such-socket") {
		t.Fatal("unknown socket reported as lapsed")
	}
}

// TestLeaseHTTPReRegisterAfterLapseBeforeSweep checks the claim rules after a
// lapse and before the sweep: another device is still refused, and the same
// device re-claims normally.
func TestLeaseHTTPReRegisterAfterLapseBeforeSweep(t *testing.T) {
	rm, clock := newLeaseTestRegistry(10 * time.Minute)
	rm.RegisterNodeViaAPI("dev-a", "chain-1", "203.0.113.5", 4001, "dev")

	clock.advance(11 * time.Minute) // lapsed; the sweep has not run yet
	if _, ok := rm.RegisterNodeViaAPI("dev-b", "chain-1", "203.0.113.6", 4001, "dev"); ok {
		t.Fatal("another device claimed a lapsed chain before the sweep")
	}
	if _, ok := rm.RegisterNodeViaAPI("dev-a", "chain-1", "203.0.113.5", 4001, "dev"); !ok {
		t.Fatal("same device re-register after lapse refused")
	}

	clock.advance(9 * time.Minute)
	if n := rm.ExpireLeases(); n != 0 {
		t.Fatalf("re-registered node released, want 0")
	}
	if rm.GetNodeByChainId("chain-1") == nil {
		t.Fatal("re-registered chain mapping lost")
	}
}

// advanceLocked moves the injected clock under rm.mu, the lock every control
// handler holds while it reads rm.now, so socket tests stay race-free.
func advanceLocked(rm *RegistryManager, clock *leaseClock, d time.Duration) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	clock.advance(d)
}

// installClockLocked injects the clock and TTL under rm.mu before any socket
// handler reads them.
func installClockLocked(rm *RegistryManager, clock *leaseClock, ttl time.Duration) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.now = clock.now
	rm.leaseTTL = ttl
}

// rawPingOnce sends one PING on a control socket and returns the reply. It
// returns io.EOF when the server closes the socket instead of answering.
func rawPingOnce(conn net.Conn) (ControlMessage, error) {
	payload, err := json.Marshal(ControlMessage{Action: "PING"})
	if err != nil {
		return ControlMessage{}, err
	}
	if _, err := conn.Write(append(payload, '\n')); err != nil {
		return ControlMessage{}, err
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer conn.SetReadDeadline(time.Time{})
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return ControlMessage{}, err
	}
	var response ControlMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &response); err != nil {
		return ControlMessage{}, err
	}
	return response, nil
}

// A live socket that PINGs within each lease stays registered. Without the
// renewal on PING the node is released once the first lease runs out.
func TestRawPingKeepsLeaseAliveOverSocket(t *testing.T) {
	fixture, registry, _ := newRawControlFixture(t)
	clock := &leaseClock{t: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	installClockLocked(registry, clock, 10*time.Minute)
	conn := fixture.dial(t)

	response, _, err := rawIdentifyOnce(conn, rawControlIDENTIFY("dev-r", "chain-r", "10.0.0.3", 4001))
	if err != nil || response.Action != "SUCCESS" {
		t.Fatalf("IDENTIFY: response %+v err %v", response, err)
	}

	for i := 0; i < 3; i++ {
		advanceLocked(registry, clock, 5*time.Minute)
		response, err := rawPingOnce(conn)
		if err != nil || response.Action != "PONG" {
			t.Fatalf("PING %d: response %+v err %v, want PONG", i, response, err)
		}
		if n := registry.ExpireLeases(); n != 0 {
			t.Fatalf("live socket released at step %d", i)
		}
	}
	if registry.GetNodeByChainId("chain-r") == nil {
		t.Fatal("pinging socket lost its chain mapping")
	}
}

// A PING after the lease lapsed but before the sweep must not revive the
// registration. The server closes the socket without PONG, the registration
// is released, and the client can identify again.
func TestRawPingAfterLapseClosesSocketWithoutRevival(t *testing.T) {
	fixture, registry, _ := newRawControlFixture(t)
	clock := &leaseClock{t: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)}
	installClockLocked(registry, clock, 10*time.Minute)
	conn := fixture.dial(t)

	response, _, err := rawIdentifyOnce(conn, rawControlIDENTIFY("dev-r", "chain-r", "10.0.0.3", 4001))
	if err != nil || response.Action != "SUCCESS" {
		t.Fatalf("IDENTIFY: response %+v err %v", response, err)
	}

	advanceLocked(registry, clock, 11*time.Minute) // lapsed; sweep not yet run
	if response, err := rawPingOnce(conn); !errors.Is(err, io.EOF) {
		t.Fatalf("lapsed socket: response %+v err %v, want socket closed (EOF)", response, err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for registry.GetNodeByPeerId("dev-r") != nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if registry.GetNodeByPeerId("dev-r") != nil || registry.GetNodeByChainId("chain-r") != nil {
		t.Fatal("lapsed registration revived after PING")
	}

	reconnect := fixture.dial(t)
	response, closed, err := rawIdentifyOnce(reconnect, rawControlIDENTIFY("dev-r", "chain-r", "10.0.0.3", 4001))
	if err != nil || closed || response.Action != "SUCCESS" {
		t.Fatalf("re-identify after lapse: response %+v closed %v err %v", response, closed, err)
	}
}
