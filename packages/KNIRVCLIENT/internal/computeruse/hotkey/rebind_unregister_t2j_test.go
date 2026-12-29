package hotkey

import (
	"errors"
	"testing"
)

// unregFailKeys is a KeySource whose release of the old key fails.
type unregFailKeys struct {
	*rebindKeys
	unregErr error
}

func (u *unregFailKeys) Unregister() error { return u.unregErr }

// TestRebindRefusesWhenOldKeyCannotBeReleasedT2J: if the old chord cannot be
// released, Rebind must fail closed: return an error, keep the binding on the
// old key, and leave no new key registered.
func TestRebindRefusesWhenOldKeyCannotBeReleasedT2J(t *testing.T) {
	old := &unregFailKeys{rebindKeys: &rebindKeys{}, unregErr: errors.New("release denied")}
	next := &rebindKeys{}
	b := Bind(old, &countStop{})
	if err := b.Rebind(next); err == nil {
		t.Fatal("Rebind returned nil although the old key was not released")
	}
	b.mu.Lock()
	src := b.src
	b.mu.Unlock()
	if src != old {
		t.Fatal("binding moved off the old key after a failed release")
	}
	if next.regs != 0 {
		t.Fatalf("new key left registered (%d times) after refused rebind", next.regs)
	}
}
