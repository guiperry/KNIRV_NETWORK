package services

import (
	"net"
	"path/filepath"
	"testing"
)

func TestPortFallbackSkipsTakenPreferred(t *testing.T) {
	r := NewPortRegistry("")
	r.probe = func(p int) bool { return p != PortCommandCenter && p != FallbackPortFirst }
	a, err := r.Allocate("command-center", PortCommandCenter)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Fallback || a.Actual != FallbackPortFirst+1 || a.Preferred != PortCommandCenter {
		t.Fatalf("assignment = %+v, want fallback to %d", a, FallbackPortFirst+1)
	}
}

func TestPreferredPortUsedWhenFree(t *testing.T) {
	r := NewPortRegistry("")
	r.probe = func(int) bool { return true }
	a, err := r.Allocate("arena", PortArena)
	if err != nil {
		t.Fatal(err)
	}
	if a.Fallback || a.Actual != PortArena {
		t.Fatalf("assignment = %+v, want preferred %d", a, PortArena)
	}
}

func TestSecondServiceDoesNotTakeFirstServicesPort(t *testing.T) {
	r := NewPortRegistry("")
	r.probe = func(int) bool { return true }
	first, err := r.Allocate("one", PortCommandCenter)
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.Allocate("two", PortCommandCenter)
	if err != nil {
		t.Fatal(err)
	}
	if first.Actual == second.Actual {
		t.Fatalf("two services share port %d", first.Actual)
	}
	if !second.Fallback || second.Actual != FallbackPortFirst {
		t.Fatalf("second = %+v, want fallback to %d", second, FallbackPortFirst)
	}
}

func TestAllocateIsStickyForSamePreferred(t *testing.T) {
	r := NewPortRegistry("")
	r.probe = func(p int) bool { return p != PortArena }
	a, err := r.Allocate("arena", PortArena)
	if err != nil {
		t.Fatal(err)
	}
	// Second call: the probe now says the fallback is free too, but the stored
	// assignment must win so the port does not move on restart.
	r.probe = func(int) bool { return true }
	b, err := r.Allocate("arena", PortArena)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("assignment moved: %+v then %+v", a, b)
	}
}

func TestPortExhaustedIsAnError(t *testing.T) {
	r := NewPortRegistry("")
	r.probe = func(int) bool { return false }
	if _, err := r.Allocate("x", PortArena); err == nil {
		t.Fatal("Allocate with all ports taken succeeded")
	}
}

func TestRealListenerForcesFallbackInRange(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot listen on loopback: %v", err)
	}
	defer ln.Close()
	held := ln.Addr().(*net.TCPAddr).Port

	r := NewPortRegistry("")
	a, err := r.Allocate("held", held)
	if err != nil {
		t.Skipf("no free fallback port on this machine: %v", err)
	}
	if !a.Fallback || a.Actual == held {
		t.Fatalf("assignment = %+v, want fallback away from held port %d", a, held)
	}
	if a.Actual < FallbackPortFirst || a.Actual > FallbackPortLast {
		t.Fatalf("fallback port %d outside %d-%d", a.Actual, FallbackPortFirst, FallbackPortLast)
	}
}

func TestRegistryRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ports.json")
	r := NewPortRegistry(path)
	r.probe = func(p int) bool { return p != PortCommandCenter }
	want, err := r.Allocate("command-center", PortCommandCenter)
	if err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadPortRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := loaded.Allocate("command-center", PortCommandCenter)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("reloaded assignment = %+v, want %+v", got, want)
	}
	if all := loaded.Assignments(); len(all) != 1 || all[0] != want {
		t.Fatalf("Assignments() = %+v, want [%+v]", all, want)
	}
}

func TestLoadMissingRegistryIsEmpty(t *testing.T) {
	r, err := LoadPortRegistry(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil {
		t.Fatalf("missing file: %v", err)
	}
	if len(r.Assignments()) != 0 {
		t.Fatal("missing file produced assignments")
	}
}
