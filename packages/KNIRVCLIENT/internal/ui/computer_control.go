// computer_control.go — on-computer control surface (S-1 C8.5): the
// "being controlled" indicator, Stop and Revoke (tray and window), and the
// audit log viewer. It talks to computeruse.Surface only through
// ComputerControl, so this file needs no Fyne-free wiring and no relay code.
package ui

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"knirv-installer/internal/computeruse"
	knirvhost "knirv-installer/internal/host"
)

// ComputerControl is the subset of computeruse.Surface the UI uses.
type ComputerControl interface {
	State() computeruse.State
	Stop()
	Revoke()
	Enable()
	AuditPath() string
	// HotkeyStatus is the Stop hotkey line; it starts "hotkey unavailable" when
	// the key could not be registered (T-1014).
	HotkeyStatus() string
}

// auditViewLimit bounds the viewer. The file itself is not truncated.
const auditViewLimit = 200

// indicatorText is the banner text for a State. Pure, so it is testable without
// a display.
func indicatorText(st computeruse.State) string {
	switch {
	case st.LocalOff:
		return "Computer control is OFF (revoked here). Turn on at this computer to allow."
	case st.Controlled:
		return fmt.Sprintf("KNIRV is controlling this computer (%d session(s)).", st.Sessions)
	default:
		return "Computer control: not in use."
	}
}

// computerControlMenuItems are appended to the tray menu. Stop ends the open
// sessions now and does not lock. Revoke holds control off until Enable.
func computerControlMenuItems(cc ComputerControl, refresh func()) []*fyne.MenuItem {
	return []*fyne.MenuItem{
		fyne.NewMenuItem("Stop computer control", func() {
			cc.Stop()
			refresh()
		}),
		fyne.NewMenuItem("Revoke computer control", func() {
			cc.Revoke()
			refresh()
		}),
		fyne.NewMenuItem("Allow computer control again", func() {
			cc.Enable()
			refresh()
		}),
	}
}

// buildIndicator returns the banner with Stop and Revoke buttons. refresh is
// called after each action so the banner redraws at once. The caller polls
// State on a ticker as well, since the Controller can open a session at any time.
func buildIndicator(cc ComputerControl, refresh func()) (fyne.CanvasObject, func()) {
	label := widget.NewLabel("")
	label.Wrapping = fyne.TextWrapWord
	stop := widget.NewButton("Stop", func() { cc.Stop(); refresh() })
	revoke := widget.NewButton("Revoke", func() { cc.Revoke(); refresh() })
	enable := widget.NewButton("Allow again", func() { cc.Enable(); refresh() })
	banner := container.NewBorder(nil, nil, nil,
		container.NewHBox(stop, revoke, enable), label)

	update := func() {
		st := cc.State()
		label.SetText(indicatorText(st) + "\n" + cc.HotkeyStatus())
		if st.Controlled {
			stop.Enable()
			revoke.Enable()
		} else {
			stop.Disable()
		}
		if st.LocalOff {
			enable.Enable()
		} else {
			enable.Disable()
		}
	}
	update()
	return banner, update
}

// auditViewerContent lists the newest events from the audit file, newest first.
// It has no edit controls: the log is read-only here.
func auditViewerContent(cc ComputerControl, win fyne.Window) fyne.CanvasObject {
	list := widget.NewLabel("")
	list.Wrapping = fyne.TextWrapOff
	load := func() {
		evs, err := computeruse.ReadAudit(cc.AuditPath(), auditViewLimit)
		if err != nil {
			dialog.ShowError(err, win)
			return
		}
		if len(evs) == 0 {
			list.SetText("No control events yet.")
			return
		}
		lines := make([]string, 0, len(evs))
		for _, e := range evs {
			lines = append(lines, e.Line())
		}
		list.SetText(strings.Join(lines, "\n"))
	}
	load()
	return container.NewBorder(
		widget.NewButton("Refresh", load), nil, nil, nil,
		container.NewVScroll(list))
}

// activeComputerControl is the process-wide control object, set once at start.
// The host pairing code reaches it to revoke a pairing's control (T-1014).
var activeComputerControl struct {
	sync.Mutex
	cc *computeruse.LocalControl
}

func setComputerControl(cc *computeruse.LocalControl) {
	activeComputerControl.Lock()
	activeComputerControl.cc = cc
	activeComputerControl.Unlock()
}

func currentComputerControl() *computeruse.LocalControl {
	activeComputerControl.Lock()
	defer activeComputerControl.Unlock()
	return activeComputerControl.cc
}

// revokeHostPairing ends computer control granted under host's pairing. Called
// before a host runtime is dropped or replaced. A nil host or no control is a
// no-op.
func revokeHostPairing(host *knirvhost.HostRuntime) {
	if host == nil {
		return
	}
	if cc := currentComputerControl(); cc != nil {
		if err := cc.RevokePairing(host.PairingID()); err != nil {
			// The revoke holds for this run; grants stay refused until it is saved (T-1029).
			log.Printf("computer control: %v", err)
		}
	}
}

// computerControlRevokePath is the per-user file that keeps revoked pairings
// across restarts (T-1029). It returns "" when no config dir exists, which keeps
// the revoke list in memory only.
func computerControlRevokePath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	dir = filepath.Join(dir, "knirv")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	return filepath.Join(dir, "computer-control-revoked.json")
}

// computerControlAuditPath is the per-user audit log for computer control. It
// creates the directory (0700) and returns "" when no config dir exists.
func computerControlAuditPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	dir = filepath.Join(dir, "knirv")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	return filepath.Join(dir, "computer-control-audit.jsonl")
}

// computerControlSettingsPath is the per-user computer-control settings file
// (T-1018). It returns "" when no config dir exists, which keeps the default
// Stop chord. The file is created on the first chord change, not here.
func computerControlSettingsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return computeruse.SettingsPathFor(dir)
}

// computerControlItem is the tray entry. Without a control object it is a
// disabled line, so the menu shape never changes.
func (gs *guiState) computerControlItem() *fyne.MenuItem {
	cc := currentComputerControl()
	if cc == nil {
		return fyne.NewMenuItem("Computer control: unavailable", nil)
	}
	item := fyne.NewMenuItem("Computer control", nil)
	item.ChildMenu = fyne.NewMenu("Computer control", computerControlMenuItems(cc, gs.refreshTrayMenu)...)
	return item
}
