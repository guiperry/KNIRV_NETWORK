//go:build hotkey_x

// Library adapter for the global Stop key (T-1006). Built only with the
// hotkey_x tag, so the committed gate compiles without the new dependency.
// Library: golang.design/x/hotkey (MIT). Platforms: macOS, Windows, Linux X11.
// Wayland is not supported: Register returns an error there and the UI shows
// "hotkey unavailable".
package hotkey

import (
	"errors"
	"sync"

	xhotkey "golang.design/x/hotkey"
)

// defaultMods and defaultKey are the Stop chord. Owner to confirm.
var (
	defaultMods = []xhotkey.Modifier{xhotkey.ModCtrl, xhotkey.ModShift}
	defaultKey  = xhotkey.KeyK
)

type libKeys struct {
	mods []xhotkey.Modifier
	key  xhotkey.Key

	mu   sync.Mutex
	hk   *xhotkey.Hotkey
	done chan struct{}
}

// NewLibKeySource returns the default Ctrl+Shift+K Stop key.
func NewLibKeySource() KeySource {
	return &libKeys{mods: defaultMods, key: defaultKey}
}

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
