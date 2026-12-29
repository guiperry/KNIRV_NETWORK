package hotkey

import "testing"

func TestChordStringIsCanonical(t *testing.T) {
	cases := [][2]string{
		{"ctrl+shift+k", "Ctrl+Shift+K"},
		{"Shift+Ctrl+k", "Ctrl+Shift+K"},
		{"alt+cmd+f12", "Alt+Super+F12"},
		{" Control + 7 ", "Ctrl+7"},
		{"WIN+Shift+F1", "Shift+Super+F1"},
		{DefaultChord, DefaultChord},
	}
	for _, tc := range cases {
		c, err := ParseChord(tc[0])
		if err != nil {
			t.Fatalf("ParseChord(%q): %v", tc[0], err)
		}
		if got := c.String(); got != tc[1] {
			t.Fatalf("ParseChord(%q).String() = %q, want %q", tc[0], got, tc[1])
		}
	}
}

func TestValidateStopChordAcceptsDefaultAndNormalises(t *testing.T) {
	c, err := ValidateStopChord(DefaultChord)
	if err != nil {
		t.Fatalf("default chord rejected: %v", err)
	}
	if c.String() != DefaultChord {
		t.Fatalf("default chord = %q", c.String())
	}
	c, err = ValidateStopChord("ctrl+alt+j")
	if err != nil || c.String() != "Ctrl+Alt+J" {
		t.Fatalf("ctrl+alt+j -> %q, %v", c.String(), err)
	}
}

func TestValidateStopChordRejectsMalformed(t *testing.T) {
	for _, in := range []string{"", "K", "Ctrl+", "Ctrl+K+L", "Ctrl+Ctrl+K", "Ctrl+Shift+Bogus", "Ctrl+F13"} {
		if _, err := ValidateStopChord(in); err == nil {
			t.Fatalf("ValidateStopChord(%q) accepted, want error", in)
		}
	}
}

func TestValidateStopChordRejectsReserved(t *testing.T) {
	for _, in := range []string{"Alt+F4", "ctrl+c", "Ctrl+V", "ctrl+x", "ctrl+z", "ctrl+a", "Super+L", "super+d", "Alt+Tab", "Super+Tab"} {
		if _, err := ValidateStopChord(in); err == nil {
			t.Fatalf("ValidateStopChord(%q) accepted a reserved chord", in)
		}
	}
}
