package clientmode

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	knirvhost "knirv-installer/internal/host"
)

// UserMode comes only from the authenticated Controller gateway. It is never
// read from a local role flag or KNIRV_USER_MODE environment variable.
type UserMode string

const (
	UserModeUnknown       UserMode = ""
	UserModeDeveloper     UserMode = "developer"
	UserModeProfessional  UserMode = "professional"
	UserModeAdministrator UserMode = "administrator"
	UserModeEnterprise    UserMode = "enterprise"
	UserModeInvestor      UserMode = "investor"
)

type Entitlement struct {
	Mode     UserMode
	Entitled bool
	Verified bool
	Plan     string
}

type controllerMeResponse struct {
	Role string `json:"role"`
}

type controllerEntitlementResponse struct {
	Plan     string `json:"plan"`
	Entitled bool   `json:"entitled"`
}

const defaultControllerGateway = "https://testnet-gateway.knirv.com"

// ControllerSession is the Controller gateway session; the type lives in internal/host.
type ControllerSession = knirvhost.ControllerSession

var entitlementState = struct {
	sync.RWMutex
	Entitlement
}{Entitlement: Entitlement{Mode: UserModeUnknown}}

func CurrentEntitlement() Entitlement {
	entitlementState.RLock()
	defer entitlementState.RUnlock()
	return entitlementState.Entitlement
}

func SetCurrentEntitlement(value Entitlement) {
	entitlementState.Lock()
	entitlementState.Entitlement = value
	entitlementState.Unlock()
}

func (m UserMode) DisplayName() string {
	if m == UserModeUnknown {
		return "Not verified"
	}
	return strings.ToUpper(string(m[:1])) + string(m[1:])
}

func (e Entitlement) CanInstallServer() bool {
	return e.Verified && e.Entitled && (e.Mode == UserModeEnterprise || e.Mode == UserModeInvestor)
}

func ServerFrontendURL(m UserMode) string {
	switch m {
	case UserModeDeveloper, UserModeProfessional:
		return "http://localhost:8080"
	case UserModeAdministrator, UserModeEnterprise, UserModeInvestor:
		return "http://localhost:8090"
	default:
		return ""
	}
}

// RefreshControllerEntitlement exchanges the Controller-issued signed bearer
// token for the gateway's server-verified identity and entitlement. The
// server, rather than a local environment role, is authoritative for mode.
func RefreshControllerEntitlement(ctx context.Context) (Entitlement, error) {
	session, err := LoadControllerSession()
	if err != nil {
		SetCurrentEntitlement(Entitlement{Mode: UserModeUnknown})
		return Entitlement{}, err
	}
	value, err := FetchControllerEntitlement(ctx, session.Gateway, session.Token, http.DefaultClient)
	if err != nil {
		SetCurrentEntitlement(Entitlement{Mode: UserModeUnknown})
		return Entitlement{}, err
	}
	SetCurrentEntitlement(value)
	return value, nil
}

func ControllerGateway() string {
	if session, err := LoadControllerSession(); err == nil && session.Gateway != "" {
		return session.Gateway
	}
	return defaultControllerGateway
}

func controllerSessionPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve client configuration directory: %w", err)
	}
	return filepath.Join(dir, "knirv-client", "controller-session.json"), nil
}

func LoadControllerSession() (ControllerSession, error) {
	path, err := controllerSessionPath()
	if err != nil {
		return ControllerSession{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ControllerSession{}, fmt.Errorf("no Controller session; scan the QR code in KNIRV Client")
		}
		return ControllerSession{}, fmt.Errorf("read Controller session: %w", err)
	}
	var session ControllerSession
	if err := json.Unmarshal(data, &session); err != nil {
		return ControllerSession{}, fmt.Errorf("decode Controller session: %w", err)
	}
	if _, err := TrustedGatewayURL(session.Gateway); err != nil || strings.TrimSpace(session.Token) == "" {
		return ControllerSession{}, fmt.Errorf("stored Controller session is invalid; scan a new QR code")
	}
	return session, nil
}

func SaveControllerSession(session ControllerSession) error {
	if _, err := TrustedGatewayURL(session.Gateway); err != nil {
		return err
	}
	if strings.TrimSpace(session.Token) == "" {
		return fmt.Errorf("Controller session token is empty")
	}
	path, err := controllerSessionPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create client configuration directory: %w", err)
	}
	data, err := json.Marshal(session)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".controller-session-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempName, path); err != nil {
		return fmt.Errorf("save Controller session: %w", err)
	}
	return nil
}

func FetchControllerEntitlement(ctx context.Context, gatewayURL, token string, client *http.Client) (Entitlement, error) {
	if strings.TrimSpace(token) == "" {
		return Entitlement{}, fmt.Errorf("Controller access token is unavailable")
	}
	base, err := TrustedGatewayURL(gatewayURL)
	if err != nil {
		return Entitlement{}, err
	}
	if client == nil {
		client = http.DefaultClient
	}

	var me controllerMeResponse
	if err := authenticatedControllerJSON(ctx, client, base+"/api/auth/me", token, &me); err != nil {
		return Entitlement{}, fmt.Errorf("verify Controller identity: %w", err)
	}
	var entitlement controllerEntitlementResponse
	if err := authenticatedControllerJSON(ctx, client, base+"/api/auth/entitlement", token, &entitlement); err != nil {
		return Entitlement{}, fmt.Errorf("verify Controller entitlement: %w", err)
	}

	return Entitlement{
		Mode:     ControllerMode(me.Role, entitlement.Plan),
		Entitled: entitlement.Entitled,
		Verified: true,
		Plan:     entitlement.Plan,
	}, nil
}

func TrustedGatewayURL(raw string) (string, error) {
	return knirvhost.TrustedGatewayURL(raw)
}

func authenticatedControllerJSON(ctx context.Context, client *http.Client, endpoint, token string, target any) error {
	return knirvhost.AuthenticatedControllerJSON(ctx, client, endpoint, token, target)
}

func ControllerMode(role, plan string) UserMode {
	for _, value := range []string{role, plan} {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case string(UserModeDeveloper):
			return UserModeDeveloper
		case string(UserModeProfessional), "pro":
			return UserModeProfessional
		case string(UserModeAdministrator), "admin":
			return UserModeAdministrator
		case string(UserModeEnterprise):
			return UserModeEnterprise
		case string(UserModeInvestor):
			return UserModeInvestor
		}
	}
	return UserModeUnknown
}

func ServerInstallEntitlementMessage() string {
	entitlement := CurrentEntitlement()
	if !entitlement.Verified {
		return "Waiting for verified Controller entitlement."
	}
	if entitlement.CanInstallServer() {
		return fmt.Sprintf("%s Controller entitlement can install KNIRVSERVER locally or remotely.", entitlement.Mode.DisplayName())
	}
	return fmt.Sprintf("%s Controller mode does not include KNIRVSERVER installation.", entitlement.Mode.DisplayName())
}
