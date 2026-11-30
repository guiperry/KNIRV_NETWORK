package pidstop

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

var errInjectedRefuse = errors.New("injected: platform cannot stop recorded processes")

// refusingOps returns Ops whose Refuse gate is set to refuse. Every signal is recorded
// and nothing real is signalled.
func refusingOps(refuse func() error) (Ops, *[]syscall.Signal) {
	var signals []syscall.Signal
	ops := Ops{
		Signal:    func(_ int, sig syscall.Signal) error { signals = append(signals, sig); return nil },
		Argv0:     func(int) (string, bool) { return "child", true },
		StartTime: func(int) (uint64, bool) { return 1, true },
		Sleep:     func(time.Duration) {},
		Refuse:    refuse,
	}
	return ops, &signals
}

func TestRefusedKeepsRecordAndSignalsNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "child.pid")
	if err := os.WriteFile(path, []byte("1234\nchild\n1\n"), FileMode); err != nil {
		t.Fatal(err)
	}
	ops, signals := refusingOps(func() error { return errInjectedRefuse })
	out, err := StopRecorded(path, ops)
	if out != Refused || !errors.Is(err, errInjectedRefuse) {
		t.Fatalf("StopRecorded = (%d, %v), want (Refused, injected error)", out, err)
	}
	if len(*signals) != 0 {
		t.Fatalf("signals sent on refusal: %v", *signals)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("record removed on refusal: %v", err)
	}
}

// A record the reader would reject as invalid must also survive a refusal: the gate runs
// before any read or removal.
func TestRefusedInvalidRecordIsNotRemoved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "child.pid")
	if err := os.WriteFile(path, []byte("garbage"), FileMode); err != nil {
		t.Fatal(err)
	}
	ops, _ := refusingOps(func() error { return errInjectedRefuse })
	if out, _ := StopRecorded(path, ops); out != Refused {
		t.Fatalf("StopRecorded outcome = %d, want Refused", out)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("invalid record removed on refusal: %v", err)
	}
}

// With no pid file there is nothing to refuse: the outcome is NotRecorded, even when the
// platform gate would refuse.
func TestNoRecordIsNotRecordedEvenWhenRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.pid")
	ops, signals := refusingOps(func() error { return errInjectedRefuse })
	out, err := StopRecorded(path, ops)
	if out != NotRecorded || err != nil {
		t.Fatalf("StopRecorded = (%d, %v), want (NotRecorded, nil)", out, err)
	}
	if len(*signals) != 0 {
		t.Fatalf("signals sent with no record: %v", *signals)
	}
}

// A nil Refuse uses the platform default. On linux and darwin that default allows the stop.
func TestNilRefuseUsesPlatformDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.pid")
	ops, _ := refusingOps(nil)
	if out, err := StopRecorded(path, ops); out == Refused || err != nil {
		t.Fatalf("StopRecorded with nil Refuse = (%d, %v), want no refusal", out, err)
	}
}
