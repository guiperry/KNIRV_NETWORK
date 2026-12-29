package hotkey

import (
	"errors"
	"fmt"
	"strings"
)

// DefaultChord is the Stop chord when no client setting overrides it (T-1014
// SUP decision: sensible default, user can change it in client settings).
const DefaultChord = "Ctrl+Shift+K"

// Chord is a parsed key combination. It always has at least one modifier, so
// the Stop key can never take a bare letter or digit from the user.
type Chord struct {
	Ctrl, Shift, Alt, Super bool
	Key                     string // "A".."Z", "0".."9" or "F1".."F12"
}

// ParseChord parses text such as "Ctrl+Shift+K". Names are case-insensitive.
// Modifiers: Ctrl, Shift, Alt, Super (also Cmd, Win). It rejects an unknown
// token, a duplicate token, a missing modifier and a missing key.
func ParseChord(text string) (Chord, error) {
	var c Chord
	var keys []string
	for _, raw := range strings.Split(text, "+") {
		tok := strings.ToUpper(strings.TrimSpace(raw))
		switch tok {
		case "":
			return Chord{}, errors.New("hotkey: empty token in chord")
		case "CTRL", "CONTROL":
			if c.Ctrl {
				return Chord{}, errors.New("hotkey: duplicate Ctrl")
			}
			c.Ctrl = true
		case "SHIFT":
			if c.Shift {
				return Chord{}, errors.New("hotkey: duplicate Shift")
			}
			c.Shift = true
		case "ALT", "OPTION":
			if c.Alt {
				return Chord{}, errors.New("hotkey: duplicate Alt")
			}
			c.Alt = true
		case "SUPER", "CMD", "WIN", "META":
			if c.Super {
				return Chord{}, errors.New("hotkey: duplicate Super")
			}
			c.Super = true
		default:
			keys = append(keys, tok)
		}
	}
	if len(keys) != 1 {
		return Chord{}, fmt.Errorf("hotkey: chord needs exactly one key, got %d", len(keys))
	}
	if !c.Ctrl && !c.Shift && !c.Alt && !c.Super {
		return Chord{}, errors.New("hotkey: chord needs a modifier")
	}
	if !validKey(keys[0]) {
		return Chord{}, fmt.Errorf("hotkey: unsupported key %q", keys[0])
	}
	c.Key = keys[0]
	return c, nil
}

func validKey(k string) bool {
	if len(k) == 1 && ((k[0] >= 'A' && k[0] <= 'Z') || (k[0] >= '0' && k[0] <= '9')) {
		return true
	}
	if len(k) >= 2 && k[0] == 'F' {
		n := 0
		for _, r := range k[1:] {
			if r < '0' || r > '9' {
				return false
			}
			n = n*10 + int(r-'0')
		}
		return n >= 1 && n <= 12
	}
	return false
}
