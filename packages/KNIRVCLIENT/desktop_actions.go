package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	qrcode "github.com/skip2/go-qrcode"

	"knirv-installer/internal/testlab"
)

const cliPackageName = "@knirv/cli"

func installedCLI() (string, bool) {
	path, err := exec.LookPath("knirv")
	return path, err == nil
}

func cliStateText() string {
	if path, ok := installedCLI(); ok {
		return "CLI ready: " + path
	}
	return "CLI not installed"
}

func setDesktopStatus(label interface{ SetText(string) }, text string) {
	fyne.Do(func() { label.SetText(text) })
}

// installCLI uses the official npm package. Its postinstall is the canonical
// platform-aware downloader, so the desktop client does not duplicate release
// URL, archive, or architecture-selection logic.
func (gs *guiState) installCLI() {
	if gs.cliStatus == nil {
		return
	}
	setDesktopStatus(gs.cliStatus, "Downloading and installing the KNIRV CLI…")
	go func() {
		cmd := exec.Command("npm", "install", "-g", cliPackageName)
		output, err := cmd.CombinedOutput()
		if err != nil {
			setDesktopStatus(gs.cliStatus, fmt.Sprintf("CLI installation failed: %s", compactCommandError(output, err)))
			return
		}
		setDesktopStatus(gs.cliStatus, cliStateText())
	}()
}

func compactCommandError(output []byte, err error) string {
	line := strings.TrimSpace(string(output))
	if line == "" {
		return err.Error()
	}
	lines := strings.Split(line, "\n")
	return lines[len(lines)-1]
}

func (gs *guiState) openCLI() {
	cli, ok := installedCLI()
	if !ok {
		setDesktopStatus(gs.cliStatus, "Install the KNIRV CLI before opening it.")
		return
	}
	if err := openTerminal(cli); err != nil {
		setDesktopStatus(gs.cliStatus, "Could not open the CLI: "+err.Error())
	}
}

// startCLISupervisorPairing opens the existing, authenticated CLI pairing
// workflow. The CLI renders the one-time QR; KNIRV Controller already verifies
// and claims that payload before it can send supervisor commands.
func (gs *guiState) startCLISupervisorPairing() {
	cli, ok := installedCLI()
	if !ok {
		setDesktopStatus(gs.cliStatus, "Install the KNIRV CLI before pairing a controller.")
		return
	}
	session, err := loadControllerSession()
	if err != nil {
		setDesktopStatus(gs.cliStatus, "Connect this desktop to KNIRV Controller by QR before pairing the CLI.")
		return
	}
	if err := openTerminalWithEnv(cli, []string{"supervisor", "pair"}, []string{
		"KNIRV_GATEWAY_URL=" + session.Gateway,
		"KNIRV_TOKEN=" + session.Token,
	}); err != nil {
		setDesktopStatus(gs.cliStatus, "Could not start controller pairing: "+err.Error())
		return
	}
	setDesktopStatus(gs.cliStatus, "Pairing terminal opened. Scan its one-time QR with KNIRV Controller.")
}

// pairControllerWithHost starts the OS counterpart to the bridge DVE. Unlike
// the bridge worker, the client owns a real host terminal, so controller input
// and interrupts are always confirmed on this desktop before they execute.
func (gs *guiState) pairControllerWithHost() {
	session, err := loadControllerSession()
	if err != nil {
		gs.setHostStatus("Connect this desktop to KNIRV Controller by QR before pairing host access.")
		return
	}
	gs.setHostStatus("Registering host DVE and obtaining a one-time Controller pairing…")
	go func() {
		activeHostRuntime.Lock()
		var pairing hostPairing
		if activeHostRuntime.runtime != nil {
			activeHostRuntime.runtime.close()
			activeHostRuntime.runtime = nil
		}
		host, createErr := newHostRuntime(session)
		if createErr == nil {
			host.status = gs.setHostStatus
			host.approve = gs.approveHostAction
			host.badgesChanged = gs.showHostBadges
			createErr = host.start()
		}
		if createErr == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			pairing, createErr = host.pair(ctx)
			cancel()
			if createErr == nil {
				activeHostRuntime.runtime = host
			}
		}
		activeHostRuntime.Unlock()
		if createErr != nil {
			if host != nil {
				host.close()
			}
			gs.setHostStatus("Host pairing failed: " + createErr.Error())
			return
		}
		payload, marshalErr := json.Marshal(pairing)
		if marshalErr != nil {
			gs.setHostStatus("Host pairing was created but its QR payload could not be encoded.")
			return
		}
		png, qrErr := qrcode.Encode(string(payload), qrcode.Medium, 220)
		if qrErr != nil {
			gs.setHostStatus("Host pairing was created but its QR image could not be rendered.")
			return
		}
		gs.showHostQR(png, "Scan this one-time host pairing QR in KNIRV Controller. Controller commands address session host-shell and require local approval here.")
	}()
}

// enableModelBridge starts the model bridge. The bridge (embedded
// CLIProxyAPI, CPA Manager Plus and the gateway tunnel) runs in KNIRVCLI as
// `knirv proxy start`; this only supervises it. A Controller session is not
// required to start it, and is only needed for the tunnel leg a remote
// Supervisor would use. The Controller never dials the bridge.
func (gs *guiState) enableModelBridge() {
	gs.setModelBridgeStatus("Starting model bridge…")
	go func() {
		// Generous timeout: the CLI may download and install CPA Manager Plus on first run.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if _, err := ensureModelBridgeRunning(ctx, gs.setModelBridgeStatus); err != nil {
			gs.setModelBridgeStatus("Model bridge failed to start: " + err.Error())
		}
	}()
}

func (gs *guiState) disableModelBridge() {
	gs.setModelBridgeStatus("Stopping model bridge…")
	go func() {
		if stopModelBridgeRuntime() {
			gs.setModelBridgeStatus("Model bridge stopped.")
		} else {
			gs.setModelBridgeStatus("Model bridge is not running.")
		}
	}()
}

// openCPAManager opens the CPA Manager Plus panel the CLI-run bridge started.
// It never passes credentials through the URL; the admin key is shown once by
// the CLI's own output, for the user to paste in.
func (gs *guiState) openCPAManager() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		st, err := modelProxyStatus(ctx)
		if err != nil || !st.Running || st.CPAMPURL == "" {
			gs.setModelBridgeStatus("CPA Manager Plus is not running yet.")
			return
		}
		if err := openURL(st.CPAMPURL); err != nil {
			gs.setModelBridgeStatus("Could not open CPA Manager Plus: " + err.Error())
		}
	}()
}

func (gs *guiState) setModelBridgeStatus(status string) {
	fyne.Do(func() {
		if gs.modelBridgeStatus != nil {
			gs.modelBridgeStatus.SetText(status)
		}
	})
}

func (gs *guiState) refreshHostBadges() {
	activeHostRuntime.Lock()
	host := activeHostRuntime.runtime
	activeHostRuntime.Unlock()
	if host == nil {
		gs.setHostStatus("Pair Controller with Host before refreshing host badges.")
		return
	}
	gs.setHostStatus("Refreshing host DVE badges…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := host.refreshBadges(ctx); err != nil {
			gs.setHostStatus("Host badge refresh failed: " + err.Error())
			return
		}
		if err := host.syncRegistration(ctx); err != nil {
			gs.setHostStatus("Host badges refreshed, but synchronization failed: " + err.Error())
			return
		}
		gs.setHostStatus("Host badges refreshed and synchronized.")
	}()
}

func (gs *guiState) stopHostControl() {
	activeHostRuntime.Lock()
	host := activeHostRuntime.runtime
	activeHostRuntime.runtime = nil
	activeHostRuntime.Unlock()
	if host != nil {
		go host.close()
	}
	gs.setHostStatus("Host control stopped and the OS DVE was deregistered.")
}

func (gs *guiState) approveHostAction(ctx context.Context, capability, detail string) bool {
	if gs == nil || gs.window == nil {
		return false
	}
	approval := make(chan bool, 1)
	detail = truncateHostOutput(detail)
	if len(detail) > 600 {
		detail = detail[:600] + "…"
	}
	fyne.Do(func() {
		dialog.ShowConfirm("Allow Controller host action?", fmt.Sprintf("%s\n\n%s", capability, detail), func(allowed bool) {
			approval <- allowed
		}, gs.window)
	})
	select {
	case allowed := <-approval:
		return allowed
	case <-ctx.Done():
		return false
	case <-time.After(30 * time.Second):
		return false
	}
}

func (gs *guiState) openServerFrontend() {
	entitlement := currentEntitlement()
	if !entitlement.verified {
		setDesktopStatus(gs.cliStatus, "Controller entitlement has not been verified yet.")
		return
	}
	if !containerRunning() {
		setDesktopStatus(gs.cliStatus, "KNIRVSERVER is not running yet.")
		return
	}
	url := serverFrontendURL(entitlement.mode)
	if url == "" {
		setDesktopStatus(gs.cliStatus, "The verified Controller account has no KNIRVSERVER frontend mode.")
		return
	}
	if err := openURL(url); err != nil {
		setDesktopStatus(gs.cliStatus, "Could not open KNIRVSERVER: "+err.Error())
	}
}

func (gs *guiState) openServerInstaller() {
	if !currentEntitlement().canInstallServer() {
		setDesktopStatus(gs.cliStatus, serverInstallEntitlementMessage())
		return
	}
	exe, err := os.Executable()
	if err != nil {
		setDesktopStatus(gs.cliStatus, "Could not find the client executable: "+err.Error())
		return
	}
	if err := openTerminal(exe, "install"); err != nil {
		setDesktopStatus(gs.cliStatus, "Could not start the optional installer: "+err.Error())
		return
	}
	setDesktopStatus(gs.cliStatus, "Optional KNIRVSERVER installer opened in a terminal.")
}

func openURL(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

// openTerminal preserves argv boundaries for all supported terminals; it never
// builds a shell command from controller data.
func openTerminal(command string, args ...string) error {
	return openTerminalWithEnv(command, args, nil)
}

func openTerminalWithEnv(command string, args, extraEnv []string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		all := append([]string{terminalShellQuote(command)}, quoteArgs(args)...)
		prefix, err := terminalExportPrefix(extraEnv)
		if err != nil {
			return err
		}
		script := fmt.Sprintf(`tell application "Terminal" to do script %q`, prefix+"exec "+strings.Join(all, " "))
		cmd = exec.Command("osascript", "-e", script)
	case "windows":
		all := append([]string{"/c", "start", "KNIRV CLI", "cmd", "/k", command}, args...)
		cmd = exec.Command("cmd", all...)
	default:
		for _, terminal := range []string{"gnome-terminal", "xterm", "konsole", "xfce4-terminal", "lxterminal", "alacritty"} {
			if _, err := exec.LookPath(terminal); err != nil {
				continue
			}
			switch terminal {
			case "gnome-terminal", "alacritty":
				cmd = exec.Command(terminal, append([]string{"--", command}, args...)...)
			default:
				cmd = exec.Command(terminal, append([]string{"-e", command}, args...)...)
			}
			break
		}
	}
	if cmd == nil {
		return fmt.Errorf("no supported terminal emulator was found")
	}
	if len(extraEnv) > 0 {
		cmd.Env = terminalEnvironment(extraEnv)
	}
	return cmd.Start()
}

func terminalEnvironment(extraEnv []string) []string {
	environment := append([]string(nil), os.Environ()...)
	positions := make(map[string]int, len(environment))
	for index, entry := range environment {
		if key, _, ok := strings.Cut(entry, "="); ok {
			positions[key] = index
		}
	}
	for _, entry := range extraEnv {
		key, _, _ := strings.Cut(entry, "=")
		if index, ok := positions[key]; ok {
			environment[index] = entry
			continue
		}
		positions[key] = len(environment)
		environment = append(environment, entry)
	}
	return environment
}

func terminalExportPrefix(extraEnv []string) (string, error) {
	var exports strings.Builder
	for _, entry := range extraEnv {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || !isEnvironmentName(key) {
			return "", fmt.Errorf("invalid terminal environment variable")
		}
		exports.WriteString("export ")
		exports.WriteString(key)
		exports.WriteByte('=')
		exports.WriteString(terminalShellQuote(value))
		exports.WriteString("; ")
	}
	return exports.String(), nil
}

func isEnvironmentName(value string) bool {
	if value == "" {
		return false
	}
	for index, character := range value {
		if (character >= 'A' && character <= 'Z') || character == '_' || (index > 0 && character >= '0' && character <= '9') {
			continue
		}
		return false
	}
	return true
}

func quoteArgs(values []string) []string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = terminalShellQuote(value)
	}
	return quoted
}

func terminalShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\\"'\\\"'") + "'"
}

// openArena opens the KNIRVARENA web client embedded in this app, pointed at the
// Controller gateway. It runs on a loopback address, and no token is placed in the
// URL. Pairing with a CLI supervisor (?pair=) is done from the Arena itself.
func (gs *guiState) openArena() {
	go func() {
		target, err := arenaURL(controllerGateway(), "")
		if err != nil {
			gs.setModelBridgeStatus("Could not start the Arena: " + err.Error())
			return
		}
		if err := openURL(target); err != nil {
			gs.setModelBridgeStatus("Could not open the Arena: " + err.Error())
			return
		}
		gs.setModelBridgeStatus("Arena opened in your browser at " + target)
	}()
}

// openTestlab starts the Testlab host and opens it. Testlab is available in
// Developer mode only, and only where the sandbox gate passes (see testlab_host.go).
func (gs *guiState) openTestlab() {
	if currentEntitlement().mode != userModeDeveloper {
		gs.setModelBridgeStatus("Testlab is available in Developer mode only.")
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		base, err := testlab.EnsureTestlabRunning(ctx, gs.setModelBridgeStatus)
		if err != nil {
			gs.setModelBridgeStatus("Testlab did not start: " + err.Error())
			return
		}
		if err := openURL(base + "/"); err != nil {
			gs.setModelBridgeStatus("Could not open Testlab: " + err.Error())
		}
	}()
}
