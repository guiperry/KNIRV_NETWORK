//go:build hotkey_x && darwin

package hotkey

// Per-OS names for the golang.design/x/hotkey adapter (T-1014 rev2). The library
// names modifiers and key codes differently on each platform, and its key codes
// are not contiguous (macOS keycodes are not alphabetical), so each platform
// gets an explicit table instead of arithmetic.

import xhotkey "golang.design/x/hotkey"

func altMod() xhotkey.Modifier   { return xhotkey.ModOption }
func superMod() xhotkey.Modifier { return xhotkey.ModCmd }

var libKeyTable = map[string]xhotkey.Key{
	"A":   xhotkey.KeyA,
	"B":   xhotkey.KeyB,
	"C":   xhotkey.KeyC,
	"D":   xhotkey.KeyD,
	"E":   xhotkey.KeyE,
	"F":   xhotkey.KeyF,
	"G":   xhotkey.KeyG,
	"H":   xhotkey.KeyH,
	"I":   xhotkey.KeyI,
	"J":   xhotkey.KeyJ,
	"K":   xhotkey.KeyK,
	"L":   xhotkey.KeyL,
	"M":   xhotkey.KeyM,
	"N":   xhotkey.KeyN,
	"O":   xhotkey.KeyO,
	"P":   xhotkey.KeyP,
	"Q":   xhotkey.KeyQ,
	"R":   xhotkey.KeyR,
	"S":   xhotkey.KeyS,
	"T":   xhotkey.KeyT,
	"U":   xhotkey.KeyU,
	"V":   xhotkey.KeyV,
	"W":   xhotkey.KeyW,
	"X":   xhotkey.KeyX,
	"Y":   xhotkey.KeyY,
	"Z":   xhotkey.KeyZ,
	"0":   xhotkey.Key0,
	"1":   xhotkey.Key1,
	"2":   xhotkey.Key2,
	"3":   xhotkey.Key3,
	"4":   xhotkey.Key4,
	"5":   xhotkey.Key5,
	"6":   xhotkey.Key6,
	"7":   xhotkey.Key7,
	"8":   xhotkey.Key8,
	"9":   xhotkey.Key9,
	"F1":  xhotkey.KeyF1,
	"F2":  xhotkey.KeyF2,
	"F3":  xhotkey.KeyF3,
	"F4":  xhotkey.KeyF4,
	"F5":  xhotkey.KeyF5,
	"F6":  xhotkey.KeyF6,
	"F7":  xhotkey.KeyF7,
	"F8":  xhotkey.KeyF8,
	"F9":  xhotkey.KeyF9,
	"F10": xhotkey.KeyF10,
	"F11": xhotkey.KeyF11,
	"F12": xhotkey.KeyF12,
}
