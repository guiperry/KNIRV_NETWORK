// computer_control.go — on-computer control surface (S-1 C8.5): the
// "being controlled" indicator, Stop and Revoke (tray and window), and the
// audit log viewer. It talks to computeruse.Surface only through
// ComputerControl, so this file needs no Fyne-free wiring and no relay code.
package ui

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"knirv-installer/internal/computeruse"
)

// ComputerControl is the subset of computeruse.Surface the UI uses.
type ComputerControl interface {
	State() computeruse.State
	Stop()
	Revoke()
	Enable()
	AuditPath() string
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
		label.SetText(indicatorText(st))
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
