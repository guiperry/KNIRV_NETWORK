package hotkey

import "testing"

func TestParseChordAcceptsDefaultAndVariants(t *testing.T) {
	c, err := ParseChord(DefaultChord)
	if err != nil || !c.Ctrl || !c.Shift || c.Alt || c.Super || c.Key != "K" {
		t.Fatalf("default chord parsed wrong: %+v %v", c, err)
	}
	for _, in := range []string{"alt+f12", "Super+0", " cmd + shift + a ", "Ctrl+Alt+Shift+Z"} {
		if _, err := ParseChord(in); err != nil {
			t.Errorf("%q should parse: %v", in, err)
		}
	}
}

func TestParseChordRejects(t *testing.T) {
	for _, in := range []string{
		"", "K", "Ctrl+", "Ctrl+Shift", "Ctrl+K+L", "Ctrl+Ctrl+K",
		"Ctrl+Pause", "Ctrl+F13", "Ctrl+F0", "Ctrl+ab",
	} {
		if _, err := ParseChord(in); err == nil {
			t.Errorf("%q must be rejected", in)
		}
	}
}
