// Package hotkey binds a global Stop key to computer control (T-1006, OQ-1346).
//
// The key is an extra trigger for the same Stop the tray and window use. It
// calls Stopper.Stop and nothing else: it cannot open a session, grant, revoke,
// or re-enable anything. If the key cannot be registered (Wayland, missing
// permission, no display) Bind degrades quietly and reports why in Status; it
// never panics and never blocks startup.
package hotkey

import (
	"errors"
	"fmt"
	"sync"
)

// Stopper is the subset of computeruse.Surface the hotkey uses.
type Stopper interface {
	Stop()
}

// KeySource registers one global key combination. The library adapter is in
// x_hotkey.go (build tag hotkey_x); tests use a fake.
type KeySource interface {
	// Register starts listening and calls onPress on each press. It returns an
	// error when the platform cannot grab the key.
	Register(onPress func()) error
	// Unregister stops listening. It must be safe to call after a failed Register.
	Unregister() error
}

// Status is what the on-computer UI shows for the hotkey.
type Status struct {
	Active bool
	// Reason is set when Active is false. It starts with "hotkey unavailable"
	// or "hotkey closed" so the UI can show it as is.
	Reason string
}

// Binding owns one registered Stop hotkey.
type Binding struct {
	src  KeySource
	stop Stopper

	// op serialises Rebind and Close, so a chord change never races a close.
	op sync.Mutex

	mu     sync.Mutex
	status Status
	closed bool
}

// Bind registers the Stop key. It never fails the caller: a nil source or stop,
// a registration error, or a panic inside the platform layer all leave the
// binding inactive with a Reason.
func Bind(src KeySource, stop Stopper) *Binding {
	b := &Binding{src: src, stop: stop}
	if src == nil || stop == nil {
		b.status = Status{Reason: "hotkey unavailable: not configured"}
		return b
	}
	if err := tryRegister(src, b.press); err != nil {
		b.status = Status{Reason: "hotkey unavailable: " + err.Error()}
		return b
	}
	b.status = Status{Active: true}
	return b
}

// tryRegister registers src and turns a platform panic into an error.
func tryRegister(src KeySource, onPress func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("platform panic: %v", r)
		}
	}()
	return src.Register(onPress)
}

// press runs on the key source's goroutine. The closed flag is checked under
// the lock, but Stop is called after the lock is released (holding it across
// Stop could deadlock with Close). So a press that passed the check just before
// Close can still call Stop once. That is safe: Stop only stops, and nothing
// here can grant. Each press calls Stop at most once.
func (b *Binding) press() {
	b.mu.Lock()
	live := b.status.Active && !b.closed
	b.mu.Unlock()
	if live {
		b.stop.Stop()
	}
}

// Rebind moves the Stop key to next. The old key is released first. If next
// cannot be registered, the old key is registered again (rollback) and the
// returned error says why. The binding stays active on the old key after a
// rollback. If the rollback also fails, the binding is inactive with a Reason.
func (b *Binding) Rebind(next KeySource) error {
	b.op.Lock()
	defer b.op.Unlock()

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return errors.New("hotkey: binding closed")
	}
	if next == nil {
		b.mu.Unlock()
		return errors.New("hotkey: no key source for the new chord")
	}
	prev := b.src
	wasActive := b.status.Active
	b.mu.Unlock()

	if wasActive {
		// Fail closed: if the old chord cannot be released, keep the binding on it
		// and do not register the new chord (T-1018 gap, t2j spike).
		if uerr := prev.Unregister(); uerr != nil {
			return fmt.Errorf("hotkey: cannot release previous chord: %v (previous chord kept)", uerr)
		}
	}
	err := tryRegister(next, b.press)
	if err == nil {
		b.mu.Lock()
		b.src = next
		b.status = Status{Active: true}
		b.mu.Unlock()
		return nil
	}
	if !wasActive {
		return err
	}
	if rerr := tryRegister(prev, b.press); rerr != nil {
		b.mu.Lock()
		b.src = prev
		b.status = Status{Reason: "hotkey unavailable: " + rerr.Error()}
		b.mu.Unlock()
		return fmt.Errorf("hotkey: %v; previous chord also lost: %v", err, rerr)
	}
	return fmt.Errorf("hotkey: %v (previous chord kept)", err)
}

// Status reports whether the hotkey is live.
func (b *Binding) Status() Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status
}

// Close unregisters the key. It is idempotent and safe on an inactive binding.
// After Close, press never calls Stop again (except the documented race above).
func (b *Binding) Close() error {
	b.op.Lock()
	defer b.op.Unlock()

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	if !b.status.Active {
		b.mu.Unlock()
		return nil
	}
	b.status = Status{Reason: "hotkey closed"}
	src := b.src
	b.mu.Unlock()
	return src.Unregister()
}
