package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// userMode comes only from the authenticated Controller gateway. It is never
// read from a local role flag or KNIRV_USER_MODE environment variable.
type userMode string

const (
	userModeUnknown       userMode = ""
	userModeDeveloper     userMode = "developer"
	userModeProfessional  userMode = "professional"
	userModeAdministrator userMode = "administrator"
	userModeEnterprise    userMode = "enterprise"
	userModeInvestor      userMode = "investor"
)

type controllerEntitlement struct {
	mode     userMode
	entitled bool
	verified bool
	plan     string
}

type controllerMeResponse struct {
	Role string `json:"role"`
}

type controllerEntitlementResponse struct {
	Plan     string `json:"plan"`
	Entitled bool   `json:"entitled"`
}

const defaultControllerGateway = "https://testnet-gateway.knirv.com"

// controllerSession is the token that the Controller gateway issued after the
// mobile app approved this desktop's short-lived QR login. It is not a local
// role assertion: every privileged action is still checked with the gateway.
type controllerSession struct {
	Gateway string `json:"gateway"`
	Token   string `json:"token"`
}

var entitlementState = struct {
	sync.RWMutex
	controllerEntitlement
}{controllerEntitlement: controllerEntitlement{mode: userModeUnknown}}

func currentEntitlement() controllerEntitlement {
	entitlementState.RLock()
	defer entitlementState.RUnlock()
	return entitlementState.controllerEntitlement
}

func setCurrentEntitlement(value controllerEntitlement) {
	entitlementState.Lock()
	entitlementState.controllerEntitlement = value
	entitlementState.Unlock()
}

func (m userMode) displayName() string {
	if m == userModeUnknown {
		return "Not verified"
	}
	return strings.ToUpper(string(m[:1])) + string(m[1:])
}

func (e controllerEntitlement) canInstallServer() bool {
	return e.verified && e.entitled && (e.mode == userModeEnterprise || e.mode == userModeInvestor)
}

func serverFrontendURL(m userMode) string {
	switch m {
	case userModeDeveloper, userModeProfessional:
		return "http://localhost:8080"
	case userModeAdministrator, userModeEnterprise, userModeInvestor:
		return "http://localhost:8090"
	default:
		return ""
	}
}

// refreshControllerEntitlement exchanges the Controller-issued signed bearer
// token for the gateway's server-verified identity and entitlement. The
// server, rather than a local environment role, is authoritative for mode.
func refreshControllerEntitlement(ctx context.Context) (controllerEntitlement, error) {
	session, err := loadControllerSession()
	if err != nil {
		setCurrentEntitlement(controllerEntitlement{mode: userModeUnknown})
		return controllerEntitlement{}, err
	}
	value, err := fetchControllerEntitlement(ctx, session.Gateway, session.Token, http.DefaultClient)
	if err != nil {
		setCurrentEntitlement(controllerEntitlement{mode: userModeUnknown})
		return controllerEntitlement{}, err
	}
	setCurrentEntitlement(value)
	return value, nil
}

func controllerGateway() string {
	if session, err := loadControllerSession(); err == nil && session.Gateway != "" {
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

func loadControllerSession() (controllerSession, error) {
	path, err := controllerSessionPath()
	if err != nil {
		return controllerSession{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return controllerSession{}, fmt.Errorf("no Controller session; scan the QR code in KNIRV Client")
		}
		return controllerSession{}, fmt.Errorf("read Controller session: %w", err)
	}
	var session controllerSession
	if err := json.Unmarshal(data, &session); err != nil {
		return controllerSession{}, fmt.Errorf("decode Controller session: %w", err)
	}
	if _, err := trustedGatewayURL(session.Gateway); err != nil || strings.TrimSpace(session.Token) == "" {
		return controllerSession{}, fmt.Errorf("stored Controller session is invalid; scan a new QR code")
	}
	return session, nil
}

func saveControllerSession(session controllerSession) error {
	if _, err := trustedGatewayURL(session.Gateway); err != nil {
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

func fetchControllerEntitlement(ctx context.Context, gatewayURL, token string, client *http.Client) (controllerEntitlement, error) {
	if strings.TrimSpace(token) == "" {
		return controllerEntitlement{}, fmt.Errorf("Controller access token is unavailable")
	}
	base, err := trustedGatewayURL(gatewayURL)
	if err != nil {
		return controllerEntitlement{}, err
	}
	if client == nil {
		client = http.DefaultClient
	}

	var me controllerMeResponse
	if err := authenticatedControllerJSON(ctx, client, base+"/api/auth/me", token, &me); err != nil {
		return controllerEntitlement{}, fmt.Errorf("verify Controller identity: %w", err)
	}
	var entitlement controllerEntitlementResponse
	if err := authenticatedControllerJSON(ctx, client, base+"/api/auth/entitlement", token, &entitlement); err != nil {
		return controllerEntitlement{}, fmt.Errorf("verify Controller entitlement: %w", err)
	}

	return controllerEntitlement{
		mode:     controllerMode(me.Role, entitlement.Plan),
		entitled: entitlement.Entitled,
		verified: true,
		plan:     entitlement.Plan,
	}, nil
}

func trustedGatewayURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("Controller gateway URL is invalid")
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && (parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "::1")) {
		return "", fmt.Errorf("Controller entitlement requires HTTPS (HTTP is allowed only for loopback development)")
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func authenticatedControllerJSON(ctx context.Context, client *http.Client, endpoint, token string, target any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)

	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Controller returned %s", response.Status)
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 1<<20))
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode Controller response: %w", err)
	}
	return nil
}

func controllerMode(role, plan string) userMode {
	for _, value := range []string{role, plan} {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case string(userModeDeveloper):
			return userModeDeveloper
		case string(userModeProfessional), "pro":
			return userModeProfessional
		case string(userModeAdministrator), "admin":
			return userModeAdministrator
		case string(userModeEnterprise):
			return userModeEnterprise
		case string(userModeInvestor):
			return userModeInvestor
		}
	}
	return userModeUnknown
}

func requireServerInstallEntitlement() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	entitlement, err := refreshControllerEntitlement(ctx)
	if err != nil {
		fatal("KNIRVSERVER installation requires a verified Controller entitlement: %v", err)
	}
	if entitlement.canInstallServer() {
		return
	}
	fatal("KNIRVSERVER installation requires an entitled Enterprise or Investor Controller account")
}

func serverInstallEntitlementMessage() string {
	entitlement := currentEntitlement()
	if !entitlement.verified {
		return "Waiting for verified Controller entitlement."
	}
	if entitlement.canInstallServer() {
		return fmt.Sprintf("%s Controller entitlement can install KNIRVSERVER locally or remotely.", entitlement.mode.displayName())
	}
	return fmt.Sprintf("%s Controller mode does not include KNIRVSERVER installation.", entitlement.mode.displayName())
}
