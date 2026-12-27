package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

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

// LoginView is what the Controller login flow needs from the desktop UI. The
// desktop UI implements it in the root package; this package never imports UI code.
type LoginView interface {
	SetControllerLoginStatus(status string)
	ShowControllerQR(png []byte, status string)
	RefreshControllerEntitlement()
	SaveControllerSession(session ControllerSession) error
}

// RunControllerLogin is the login flow against an already-trusted gateway base
// URL. It reaches the UI only through view (T-748b cycle C).
func RunControllerLogin(view LoginView, base string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	initiation, err := InitiateDeviceLogin(ctx, base, http.DefaultClient)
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

// InitiateDeviceLogin asks the gateway for a short-lived device session and QR payload.
func InitiateDeviceLogin(ctx context.Context, base string, client *http.Client) (deviceLoginInitiateResponse, error) {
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

func pollControllerLogin(view LoginView, base string, initiation deviceLoginInitiateResponse) {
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
			if err := view.SaveControllerSession(ControllerSession{Gateway: base, Token: status.JWT}); err != nil {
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
