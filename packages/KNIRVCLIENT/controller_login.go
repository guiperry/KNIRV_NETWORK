package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/widget"
	qrcode "github.com/skip2/go-qrcode"
)

type deviceLoginInitiateResponse struct {
	DeviceCode string `json:"device_code"`
	QRURL      string `json:"qr_url"`
	ExpiresIn  int    `json:"expires_in"`
	Interval   int    `json:"interval"`
}

type deviceLoginStatusResponse struct {
	Status string `json:"status"`
	JWT    string `json:"jwt"`
	Error  string `json:"error"`
}

// beginControllerLogin creates a backend-owned device session and displays its
// short-lived QR in the desktop app. The Controller Scanner approves it with
// the user's already-authenticated mobile session; only then does this client
// receive a gateway-signed token.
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

// runControllerLogin is the login flow. It reaches the UI only through loginView,
// so this file does not call the gui.go methods directly (T-748b cycle C).
func runControllerLogin(view loginView) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	base, err := trustedGatewayURL(controllerGateway())
	if err != nil {
		view.SetControllerLoginStatus("Controller connection unavailable: " + err.Error())
		return
	}
	initiation, err := initiateDeviceLogin(ctx, base, http.DefaultClient)
	if err != nil {
		view.SetControllerLoginStatus("Could not create Controller QR: " + err.Error())
		return
	}
	png, err := qrcode.Encode(initiation.QRURL, qrcode.Medium, 260)
	if err != nil {
		view.SetControllerLoginStatus("Could not render Controller QR: " + err.Error())
		return
	}
	view.ShowControllerQR(png, "Scan this QR with KNIRV Controller to connect this desktop client.")
	pollControllerLogin(view, base, initiation)
}

func initiateDeviceLogin(ctx context.Context, base string, client *http.Client) (deviceLoginInitiateResponse, error) {
	var result deviceLoginInitiateResponse
	if err := controllerJSON(ctx, client, http.MethodPost, base+"/api/auth/device/initiate", nil, &result); err != nil {
		return result, err
	}
	if result.DeviceCode == "" || result.QRURL == "" {
		return result, fmt.Errorf("Controller returned an incomplete device session")
	}
	if !strings.HasPrefix(result.QRURL, "knirv://auth?token=") {
		return result, fmt.Errorf("Controller returned an unrecognized QR payload")
	}
	if result.Interval < 2 {
		result.Interval = 2
	}
	if result.ExpiresIn <= 0 {
		result.ExpiresIn = 300
	}
	return result, nil
}

func pollControllerLogin(view loginView, base string, initiation deviceLoginInitiateResponse) {
	deadline := time.Now().Add(time.Duration(initiation.ExpiresIn) * time.Second)
	ticker := time.NewTicker(time.Duration(initiation.Interval) * time.Second)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		<-ticker.C
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var status deviceLoginStatusResponse
		err := controllerJSON(ctx, http.DefaultClient, http.MethodPost, base+"/api/auth/device/status", map[string]string{"token": initiation.DeviceCode}, &status)
		cancel()
		if err != nil {
			view.SetControllerLoginStatus("Controller connection check failed: " + err.Error())
			return
		}
		switch status.Status {
		case "approved":
			if err := saveControllerSession(controllerSession{Gateway: base, Token: status.JWT}); err != nil {
				view.SetControllerLoginStatus("Controller approved this device, but saving its session failed: " + err.Error())
				return
			}
			view.SetControllerLoginStatus("Controller connected. Verifying account entitlement…")
			view.RefreshControllerEntitlement()
			return
		case "expired":
			view.SetControllerLoginStatus("Controller QR expired. Select Connect Controller by QR to try again.")
			return
		case "pending", "":
			continue
		default:
			message := status.Error
			if message == "" {
				message = status.Status
			}
			view.SetControllerLoginStatus("Controller QR was not approved: " + message)
			return
		}
	}
	view.SetControllerLoginStatus("Controller QR expired. Select Connect Controller by QR to try again.")
}

func controllerJSON(ctx context.Context, client *http.Client, method, endpoint string, payload any, target any) error {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Controller returned %s", response.Status)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(target); err != nil {
		return err
	}
	return nil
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
				activeHostRuntime.Lock()
				host := activeHostRuntime.runtime
				activeHostRuntime.Unlock()
				if host == nil {
					gs.setHostStatus("Host control is not paired.")
					return
				}
				if err := host.setBadgeActive(badge.NFTTokenID, active); err != nil {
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
