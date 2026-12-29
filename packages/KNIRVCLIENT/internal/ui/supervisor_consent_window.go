// supervisor_consent_window.go — opens the supervisor capture consent screen
// (T-1038 panel) from the tray and on first run (T-1039). Opening the window
// writes nothing; only the Grant and Revoke buttons write the record. Capture
// stays OFF until the operator grants it.
package ui

import (
	"errors"
	"log"
	"os"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
)

// supervisorConsentPromptNeeded reports whether the first-run prompt should
// show: no consent record exists at path. A record that exists but cannot be
// read does not re-prompt; the screen itself reports it and keeps capture OFF.
func supervisorConsentPromptNeeded(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, os.ErrNotExist)
}

// openSupervisorConsent shows the consent screen in its own window, or brings
// the open one to the front. Closing the window forgets it.
func (gs *guiState) openSupervisorConsent() {
	path, err := supervisorConsentPath()
	if err != nil {
		log.Printf("supervisor consent: %v", err)
		return
	}
	if gs.consentWin != nil {
		gs.consentWin.Show()
		gs.consentWin.RequestFocus()
		return
	}
	win := gs.fyneApp.NewWindow("Supervisor capture consent")
	win.Resize(fyne.NewSize(520, 360))
	win.SetContent(container.NewPadded(supervisorConsentPanel(win, path, time.Now)))
	win.SetOnClosed(func() { gs.consentWin = nil })
	gs.consentWin = win
	win.Show()
}
