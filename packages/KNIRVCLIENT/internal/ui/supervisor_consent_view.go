// supervisor_consent_view.go — the consent screen for supervisor capture (T-1038).
// It shows what is captured, the current state, an explicit Grant (behind a
// confirm dialog, never pre-ticked) and Revoke. It writes the consent record
// and nothing else: no capture starts from this screen.
package ui

import (
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"
)

// supervisorConsentPanel builds the screen for the consent record at path. now
// supplies the decision time; tests pass a fixed clock. The screen starts from
// the stored state: with no record, capture is off and Grant is the only way on.
func supervisorConsentPanel(win fyne.Window, path string, now func() time.Time) fyne.CanvasObject {
	status := widget.NewLabel("")
	status.Wrapping = fyne.TextWrapWord

	items := widget.NewLabel("What capture records, when granted:\n- " +
		strings.Join(supervisorCapturedItems, "\n- "))
	items.Wrapping = fyne.TextWrapWord

	grant := widget.NewButton("Grant supervisor capture", nil)
	revoke := widget.NewButton("Revoke", nil)

	var refresh func()
	write := func(granted bool) {
		if err := writeSupervisorConsent(path, granted, now()); err != nil {
			dialog.ShowError(err, win)
			return
		}
		refresh()
	}

	grant.OnTapped = func() {
		dialog.ShowConfirm("Grant supervisor capture?",
			"KNIRV will record the commands, outcomes and corrections listed above, "+
				"under policy "+supervisorConsentPolicyVersion+". You can revoke at any time here.",
			func(ok bool) {
				if ok {
					write(true)
				}
			}, win)
	}
	revoke.OnTapped = func() { write(false) }

	refresh = func() {
		if path == "" {
			// No KNIRV_HOME or HOME: there is nowhere to keep the decision (T-1040).
			status.SetText("No KNIRV_HOME or HOME is set, so consent cannot be recorded. Capture stays OFF.")
			grant.Disable()
			revoke.Disable()
			return
		}
		rec, err := loadSupervisorConsent(path)
		if err != nil {
			// A record we cannot read counts as not granted: fail closed.
			status.SetText("Consent record is unreadable, so capture stays OFF. Grant again to rewrite it.")
			grant.Enable()
			revoke.Disable()
			return
		}
		status.SetText(supervisorConsentStatus(rec, supervisorCaptureSwitchOff()))
		if rec.Granted {
			grant.Disable()
			revoke.Enable()
		} else {
			grant.Enable()
			revoke.Disable()
		}
	}
	refresh()

	return container.NewVBox(
		widget.NewLabel("Supervisor capture"),
		items,
		status,
		container.NewHBox(grant, revoke),
	)
}
