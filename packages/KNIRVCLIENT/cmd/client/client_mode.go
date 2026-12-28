package main

import (
	"context"
	"time"

	cm "knirv-installer/internal/clientmode"
)

// The Controller client-mode state lives in internal/clientmode. These aliases
// and wrappers keep the installer's own call sites unchanged.
type userMode = cm.UserMode

const (
	userModeUnknown       = cm.UserModeUnknown
	userModeDeveloper     = cm.UserModeDeveloper
	userModeProfessional  = cm.UserModeProfessional
	userModeAdministrator = cm.UserModeAdministrator
	userModeEnterprise    = cm.UserModeEnterprise
	userModeInvestor      = cm.UserModeInvestor
)

type controllerEntitlement = cm.Entitlement

// controllerSession is the Controller gateway session; the type lives in internal/host.
type controllerSession = cm.ControllerSession

func currentEntitlement() controllerEntitlement { return cm.CurrentEntitlement() }

func setCurrentEntitlement(value controllerEntitlement) { cm.SetCurrentEntitlement(value) }

func serverFrontendURL(m userMode) string { return cm.ServerFrontendURL(m) }

func controllerGateway() string { return cm.ControllerGateway() }

func loadControllerSession() (controllerSession, error) { return cm.LoadControllerSession() }

func saveControllerSession(session controllerSession) error {
	return cm.SaveControllerSession(session)
}

func trustedGatewayURL(raw string) (string, error) { return cm.TrustedGatewayURL(raw) }

func serverInstallEntitlementMessage() string { return cm.ServerInstallEntitlementMessage() }

// requireServerInstallEntitlement exits the installer unless the verified
// Controller entitlement allows KNIRVSERVER installation.
func requireServerInstallEntitlement() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	entitlement, err := cm.RefreshControllerEntitlement(ctx)
	if err != nil {
		fatal("KNIRVSERVER installation requires a verified Controller entitlement: %v", err)
	}
	if entitlement.CanInstallServer() {
		return
	}
	fatal("KNIRVSERVER installation requires an entitled Enterprise or Investor Controller account")
}
