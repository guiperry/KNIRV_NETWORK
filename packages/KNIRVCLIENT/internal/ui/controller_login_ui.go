package ui

import (
	"bytes"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/widget"
	cm "knirv-installer/internal/clientmode"
	knirvhost "knirv-installer/internal/host"
)

// DVEBadge is the host package's badge contract, kept under its root name for the UI.
type DVEBadge = knirvhost.DVEBadge

// beginControllerLogin creates a backend-owned device session and displays its
// short-lived QR in the desktop app. The Controller Scanner approves it with
// the user's already-authenticated mobile session; only then does this client
// receive a gateway-signed token. The flow itself lives in internal/host.
func (gs *guiState) beginControllerLogin() {
	gs.loginMu.Lock()
	if gs.loginActive {
		gs.loginMu.Unlock()
		return
	}
	gs.loginActive = true
	gs.loginMu.Unlock()

	go func() {
		defer func() {
			gs.loginMu.Lock()
			gs.loginActive = false
			gs.loginMu.Unlock()
		}()
		runControllerLogin(gs)
	}()
}

// runControllerLogin resolves the trusted gateway, then runs the host-side flow.
func runControllerLogin(view LoginStatusSink) {
	base, err := cm.TrustedGatewayURL(cm.ControllerGateway())
	if err != nil {
		view.SetControllerLoginStatus("Controller connection unavailable: " + err.Error())
		return
	}
	knirvhost.RunControllerLogin(view, base)
}

// SaveControllerSession persists the approved session (LoginStatusSink, controller_login flow).
func (gs *guiState) SaveControllerSession(session knirvhost.ControllerSession) error {
	return cm.SaveControllerSession(session)
}

func (gs *guiState) showControllerQR(png []byte, status string) {
	fyne.Do(func() {
		gs.controllerQR = canvas.NewImageFromReader(bytes.NewReader(png), "controller-login-qr.png")
		gs.controllerQR.SetMinSize(fyne.NewSize(180, 180))
		if gs.controllerQRBox != nil {
			gs.controllerQRBox.Objects = []fyne.CanvasObject{gs.controllerQR}
			canvas.Refresh(gs.controllerQRBox)
		}
		if gs.controllerStatus != nil {
			gs.controllerStatus.SetText(status)
		}
	})
}

func (gs *guiState) setControllerLoginStatus(status string) {
	fyne.Do(func() {
		if gs.controllerStatus != nil {
			gs.controllerStatus.SetText(status)
		}
	})
}

func (gs *guiState) showHostQR(png []byte, status string) {
	fyne.Do(func() {
		gs.hostQR = canvas.NewImageFromReader(bytes.NewReader(png), "controller-host-pairing-qr.png")
		gs.hostQR.SetMinSize(fyne.NewSize(180, 180))
		if gs.hostQRBox != nil {
			gs.hostQRBox.Objects = []fyne.CanvasObject{gs.hostQR}
			canvas.Refresh(gs.hostQRBox)
		}
		if gs.hostStatus != nil {
			gs.hostStatus.SetText(status)
		}
	})
}

func (gs *guiState) setHostStatus(status string) {
	fyne.Do(func() {
		if gs.hostStatus != nil {
			gs.hostStatus.SetText(status)
		}
	})
}

func (gs *guiState) showHostBadges(badges []DVEBadge) {
	fyne.Do(func() {
		if gs.hostBadgeBox == nil {
			return
		}
		if len(badges) == 0 {
			gs.hostBadgeBox.Objects = []fyne.CanvasObject{widget.NewLabel("No host DVE badges are available from this gateway.")}
			canvas.Refresh(gs.hostBadgeBox)
			return
		}
		objects := []fyne.CanvasObject{widget.NewLabel("Host DVE badges (enabled badges supply host capabilities):")}
		for _, badge := range badges {
			badge := badge
			label := badge.NFTTokenID
			if len(badge.Capabilities) > 0 {
				label += " — " + strings.Join(badge.Capabilities, ", ")
			}
			check := widget.NewCheck(label, func(active bool) {
				knirvhost.ActiveRuntime.Lock()
				host := knirvhost.ActiveRuntime.Runtime
				knirvhost.ActiveRuntime.Unlock()
				if host == nil {
					gs.setHostStatus("Host control is not paired.")
					return
				}
				if err := host.SetBadgeActive(badge.NFTTokenID, active); err != nil {
					gs.setHostStatus("Could not update host badge: " + err.Error())
				}
			})
			check.Checked = badge.Active
			check.Refresh()
			objects = append(objects, check)
		}
		gs.hostBadgeBox.Objects = objects
		canvas.Refresh(gs.hostBadgeBox)
	})
}
