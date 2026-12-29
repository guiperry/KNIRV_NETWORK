//go:build hotkey_x

// Library adapter for the global Stop key (T-1006, T-1014). Built only with the
// hotkey_x tag, so the default gate compiles without the new dependency.
// Library: golang.design/x/hotkey (MIT). Platforms: macOS, Windows, Linux X11.
// Wayland is not supported: Register returns an error there and the UI shows
// "hotkey unavailable".
package hotkey

import (
	"errors"
	"fmt"
	"sync"

	xhotkey "golang.design/x/hotkey"
)

type libKeys struct {
	mods []xhotkey.Modifier
	key  xhotkey.Key

	mu   sync.Mutex
	hk   *xhotkey.Hotkey
	done chan struct{}
}

// DefaultKeySource returns the library key source for chord. ParseChord has
// already checked the chord, so an unmapped key here is a programming error and
// is reported at Register time.
func DefaultKeySource(c Chord) KeySource {
	var mods []xhotkey.Modifier
	if c.Ctrl {
		mods = append(mods, xhotkey.ModCtrl)
	}
	if c.Shift {
		mods = append(mods, xhotkey.ModShift)
	}
	if c.Alt {
		mods = append(mods, altMod())
	}
	if c.Super {
		mods = append(mods, superMod())
	}
	key, ok := libKey(c.Key)
	if !ok {
		return badKey{err: fmt.Errorf("hotkey: no library key for %q", c.Key)}
	}
	return &libKeys{mods: mods, key: key}
}

// libKey maps a validated chord key to the library constant via the per-OS
// table in hotkey_lib_<os>.go.
func libKey(k string) (xhotkey.Key, bool) {
	key, ok := libKeyTable[k]
	return key, ok
}

type badKey struct{ err error }

func (b badKey) Register(func()) error { return b.err }
func (b badKey) Unregister() error     { return nil }

func (l *libKeys) Register(onPress func()) error {
	if onPress == nil {
		return errors.New("no press handler")
	}
	hk := xhotkey.New(l.mods, l.key)
	if err := hk.Register(); err != nil {
		return err
	}
	done := make(chan struct{})
	l.mu.Lock()
	l.hk, l.done = hk, done
	l.mu.Unlock()
	go func() {
		for {
			select {
			case <-done:
				return
			case <-hk.Keydown():
				onPress()
			}
		}
	}()
	return nil
}

func (l *libKeys) Unregister() error {
	l.mu.Lock()
	hk, done := l.hk, l.done
	l.hk, l.done = nil, nil
	l.mu.Unlock()
	if done != nil {
		close(done)
	}
	if hk == nil {
		return nil
	}
	return hk.Unregister()
}
