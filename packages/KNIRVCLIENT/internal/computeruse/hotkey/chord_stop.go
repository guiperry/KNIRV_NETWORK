package hotkey

import (
	"fmt"
	"strings"
)

// String returns the canonical chord text: modifiers in the order Ctrl, Shift,
// Alt, Super, then the key, joined by "+". ParseChord(c.String()) == c.
func (c Chord) String() string {
	var parts []string
	if c.Ctrl {
		parts = append(parts, "Ctrl")
	}
	if c.Shift {
		parts = append(parts, "Shift")
	}
	if c.Alt {
		parts = append(parts, "Alt")
	}
	if c.Super {
		parts = append(parts, "Super")
	}
	parts = append(parts, c.Key)
	return strings.Join(parts, "+")
}

// reservedChords are chords a global grab must never take: the OS or the
// user's basic editing and window keys depend on them. Stored in canonical
// form (see String). A user who picks one of these gets an error, not a broken
// keyboard.
var reservedChords = map[string]bool{
	"Alt+F4":    true, // close window
	"Alt+Tab":   true, // task switch
	"Super+Tab": true, // task switch (macOS, GNOME)
	"Super+L":   true, // lock screen (Windows, GNOME)
	"Super+D":   true, // show desktop (Windows)
	"Ctrl+C":    true, // copy / interrupt
	"Ctrl+V":    true, // paste
	"Ctrl+X":    true, // cut
	"Ctrl+Z":    true, // undo
	"Ctrl+A":    true, // select all
}

// ValidateStopChord parses a user-supplied Stop chord and rejects anything the
// Stop key must not be: malformed text, no modifier, or a reserved chord. It
// returns the canonical chord on success.
func ValidateStopChord(text string) (Chord, error) {
	c, err := ParseChord(text)
	if err != nil {
		return Chord{}, err
	}
	if reservedChords[c.String()] {
		return Chord{}, fmt.Errorf("hotkey: %s is reserved by the system or editing keys", c.String())
	}
	return c, nil
}
