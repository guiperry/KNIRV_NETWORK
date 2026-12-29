package hotkey

import (
	"errors"
	"strings"
	"testing"
)

// rebindKeys is a self-contained fake KeySource for Rebind tests.
type rebindKeys struct {
	regErr  error
	onPress func()
	regs    int
	unregs  int
}

func (k *rebindKeys) Register(onPress func()) error {
	if k.regErr != nil {
		return k.regErr
	}
	k.regs++
	k.onPress = onPress
	return nil
}

func (k *rebindKeys) Unregister() error {
	k.unregs++
	k.onPress = nil
	return nil
}

func (k *rebindKeys) press() {
	if k.onPress != nil {
		k.onPress()
	}
}

func TestRebindSwapsKeyAndStopsOnNewPress(t *testing.T) {
	old, next := &rebindKeys{}, &rebindKeys{}
	stop := &countStop{}
	b := Bind(old, stop)
	if err := b.Rebind(next); err != nil {
		t.Fatalf("Rebind: %v", err)
	}
	if old.unregs != 1 {
		t.Fatalf("old key unregistered %d times, want 1", old.unregs)
	}
	if st := b.Status(); !st.Active {
		t.Fatalf("binding inactive after good rebind: %q", st.Reason)
	}
	next.press()
	if stop.count() != 1 {
		t.Fatalf("new key press stopped %d times, want 1", stop.count())
	}
}

func TestRebindRollsBackToPreviousKeyOnFailure(t *testing.T) {
	old := &rebindKeys{}
	bad := &rebindKeys{regErr: errors.New("chord taken")}
	stop := &countStop{}
	b := Bind(old, stop)
	err := b.Rebind(bad)
	if err == nil || !strings.Contains(err.Error(), "chord taken") {
		t.Fatalf("Rebind error = %v, want the register error", err)
	}
	if st := b.Status(); !st.Active {
		t.Fatalf("rollback left binding inactive: %q", st.Reason)
	}
	if old.regs != 2 {
		t.Fatalf("previous key registered %d times, want 2 (bind + rollback)", old.regs)
	}
	old.press()
	if stop.count() != 1 {
		t.Fatalf("rolled-back key stopped %d times, want 1", stop.count())
	}
}

func TestRebindBothFailingLeavesInactiveWithReason(t *testing.T) {
	old := &rebindKeys{}
	b := Bind(old, &countStop{})
	old.regErr = errors.New("grab lost")
	bad := &rebindKeys{regErr: errors.New("chord taken")}
	if err := b.Rebind(bad); err == nil {
		t.Fatal("Rebind with failing new and old keys returned nil")
	}
	st := b.Status()
	if st.Active || !strings.HasPrefix(st.Reason, "hotkey unavailable") {
		t.Fatalf("status = %+v, want inactive with hotkey unavailable reason", st)
	}
}

func TestRebindRefusedAfterCloseAndForNil(t *testing.T) {
	b := Bind(&rebindKeys{}, &countStop{})
	if err := b.Rebind(nil); err == nil {
		t.Fatal("Rebind(nil) accepted")
	}
	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := b.Rebind(&rebindKeys{}); err == nil {
		t.Fatal("Rebind after Close accepted")
	}
}
