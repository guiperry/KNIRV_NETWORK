//go:build !hotkey_x

package hotkey

import "errors"

// errNoAdapter is the registration error in builds without the hotkey_x tag.
// The Stop key is then unavailable and every other Stop path still works.
var errNoAdapter = errors.New("built without the hotkey_x adapter")

type noAdapter struct{}

func (noAdapter) Register(func()) error { return errNoAdapter }
func (noAdapter) Unregister() error     { return nil }

// DefaultKeySource returns the platform key source for chord. Without the
// hotkey_x tag it always fails to register, so Bind reports "hotkey unavailable".
func DefaultKeySource(Chord) KeySource { return noAdapter{} }
