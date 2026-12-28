package clientmode

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestControllerModeServerInstallAccessAndFrontend(t *testing.T) {
	tests := []struct {
		Mode       string
		wantMode   UserMode
		canInstall bool
		frontend   string
	}{
		{Mode: "developer", wantMode: UserModeDeveloper, canInstall: false, frontend: "http://localhost:8080"},
		{Mode: "professional", wantMode: UserModeProfessional, canInstall: false, frontend: "http://localhost:8080"},
		{Mode: "admin", wantMode: UserModeAdministrator, canInstall: false, frontend: "http://localhost:8090"},
		{Mode: "enterprise", wantMode: UserModeEnterprise, canInstall: true, frontend: "http://localhost:8090"},
		{Mode: "investor", wantMode: UserModeInvestor, canInstall: true, frontend: "http://localhost:8090"},
		{Mode: "unknown", wantMode: UserModeUnknown, canInstall: false, frontend: ""},
	}

	for _, tt := range tests {
		t.Run(tt.Mode, func(t *testing.T) {
			got := ControllerMode(tt.Mode, "")
			if got != tt.wantMode {
				t.Fatalf("ControllerMode() = %q, want %q", got, tt.wantMode)
			}
			entitlement := Entitlement{Mode: got, Verified: true, Entitled: tt.canInstall}
			if entitlement.CanInstallServer() != tt.canInstall {
				t.Fatalf("canInstallServer() = %v, want %v", entitlement.CanInstallServer(), tt.canInstall)
			}
			if frontend := ServerFrontendURL(got); frontend != tt.frontend {
				t.Fatalf("ServerFrontendURL(%q) = %q, want %q", got, frontend, tt.frontend)
			}
		})
	}
}

func TestFetchControllerEntitlementUsesAuthenticatedGatewayResponses(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get("Authorization"); got != "Bearer controller-signed-token" {
			t.Fatalf("Authorization = %q", got)
		}
		var body string
		switch r.URL.Path {
		case "/api/auth/me":
			body = `{"role":"enterprise"}`
		case "/api/auth/entitlement":
			body = `{"plan":"enterprise","entitled":true}`
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header)}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}

	entitlement, err := FetchControllerEntitlement(context.Background(), "https://controller.example", "controller-signed-token", client)
	if err != nil {
		t.Fatalf("FetchControllerEntitlement() error = %v", err)
	}
	if entitlement.Mode != UserModeEnterprise || !entitlement.Verified || !entitlement.Entitled || !entitlement.CanInstallServer() {
		t.Fatalf("unexpected entitlement: %+v", entitlement)
	}
}
