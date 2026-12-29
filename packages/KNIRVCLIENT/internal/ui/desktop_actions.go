package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
	cm "knirv-installer/internal/clientmode"
	knirvhost "knirv-installer/internal/host"
	"knirv-installer/internal/knirvserver"
	"knirv-installer/internal/modelbridge"
	"knirv-installer/internal/testlab"
	"knirv-installer/pkg/models"
)

// Desktop actions. They take a statusSink (status text) and, for host pairing,
// a hostSink (QR, badges, approval). They never read guiState fields. The
// guiState methods that the widgets and menus bind are one-line wrappers in gui.go.

const cliPackageName = "@knirv/cli"

// deskInstallCLI uses the official npm package. Its postinstall is the canonical
// platform-aware downloader, so the desktop client does not duplicate release
// URL, archive, or architecture-selection logic.
func deskInstallCLI(st statusSink) {
	st.SetDesktopStatus("Downloading and installing the KNIRV CLI…")
	go func() {
		cmd := exec.Command("npm", "install", "-g", cliPackageName)
		output, err := cmd.CombinedOutput()
		if err != nil {
			st.SetDesktopStatus(fmt.Sprintf("CLI installation failed: %s", modelbridge.CompactCommandError(output, err)))
			return
		}
		st.SetDesktopStatus(CLIStateText())
	}()
}

func deskOpenCLI(st statusSink) {
	cli, ok := modelbridge.InstalledCLI()
	if !ok {
		st.SetDesktopStatus("Install the KNIRV CLI before opening it.")
		return
	}
	if err := openTerminal(cli); err != nil {
		st.SetDesktopStatus("Could not open the CLI: " + err.Error())
	}
}

// deskStartCLISupervisorPairing opens the existing, authenticated CLI pairing
// workflow. The CLI renders the one-time QR; KNIRV Controller already verifies
// and claims that payload before it can send supervisor commands.
func deskStartCLISupervisorPairing(st statusSink) {
	cli, ok := modelbridge.InstalledCLI()
	if !ok {
		st.SetDesktopStatus("Install the KNIRV CLI before pairing a controller.")
		return
	}
	session, err := cm.LoadControllerSession()
	if err != nil {
		st.SetDesktopStatus("Connect this desktop to KNIRV Controller by QR before pairing the CLI.")
		return
	}
	if err := openTerminalWithEnv(cli, []string{"supervisor", "pair"}, []string{
		"KNIRV_GATEWAY_URL=" + session.Gateway,
		"KNIRV_TOKEN=" + session.Token,
	}); err != nil {
		st.SetDesktopStatus("Could not start controller pairing: " + err.Error())
		return
	}
	st.SetDesktopStatus("Pairing terminal opened. Scan its one-time QR with KNIRV Controller.")
}

// deskPairControllerWithHost starts the OS counterpart to the bridge DVE. Unlike
// the bridge worker, the client owns a real host terminal, so controller input
// and interrupts are always confirmed on this desktop before they execute.
func deskPairControllerWithHost(st statusSink, hs hostSink) {
	session, err := cm.LoadControllerSession()
	if err != nil {
		st.SetHostStatus("Connect this desktop to KNIRV Controller by QR before pairing host access.")
		return
	}
	st.SetHostStatus("Registering host DVE and obtaining a one-time Controller pairing…")
	go func() {
		knirvhost.ActiveRuntime.Lock()
		var pairing knirvhost.HostPairing
		if knirvhost.ActiveRuntime.Runtime != nil {
			revokeHostPairing(knirvhost.ActiveRuntime.Runtime) // T-1014
			knirvhost.ActiveRuntime.Runtime.Close()
			knirvhost.ActiveRuntime.Runtime = nil
		}
		host, createErr := knirvhost.NewHostRuntime(session)
		if createErr == nil {
			host.SetCallbacks(st.SetHostStatus, hs.ApproveHostAction, hs.ShowHostBadges)
			createErr = host.Start()
		}
		if createErr == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			pairing, createErr = host.Pair(ctx)
			cancel()
			if createErr == nil {
				knirvhost.ActiveRuntime.Runtime = host
			}
		}
		knirvhost.ActiveRuntime.Unlock()
		if createErr != nil {
			if host != nil {
				host.Close()
			}
			st.SetHostStatus("Host pairing failed: " + createErr.Error())
			return
		}
		payload, marshalErr := json.Marshal(pairing)
		if marshalErr != nil {
			st.SetHostStatus("Host pairing was created but its QR payload could not be encoded.")
			return
		}
		png, qrErr := qrcode.Encode(string(payload), qrcode.Medium, 220)
		if qrErr != nil {
			st.SetHostStatus("Host pairing was created but its QR image could not be rendered.")
			return
		}
		hs.ShowHostQR(png, "Scan this one-time host pairing QR in KNIRV Controller. Controller commands address session host-shell and require local approval here.")
	}()
}

// deskEnableModelBridge starts the model bridge. The bridge (embedded
// CLIProxyAPI, CPA Manager Plus and the gateway tunnel) runs in KNIRVCLI as
// `knirv proxy start`; this only supervises it. A Controller session is not
// required to start it, and is only needed for the tunnel leg a remote
// Supervisor would use. The Controller never dials the bridge.
func deskEnableModelBridge(st statusSink) {
	st.SetModelBridgeStatus("Starting model bridge…")
	go func() {
		// Generous timeout: the CLI may download and install CPA Manager Plus on first run.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if _, err := modelbridge.EnsureModelBridgeRunning(ctx, st.SetModelBridgeStatus); err != nil {
			st.SetModelBridgeStatus("Model bridge failed to start: " + err.Error())
		}
	}()
}

func deskDisableModelBridge(st statusSink) {
	st.SetModelBridgeStatus("Stopping model bridge…")
	go func() {
		if modelbridge.StopModelBridgeRuntime() {
			st.SetModelBridgeStatus("Model bridge stopped.")
		} else {
			st.SetModelBridgeStatus("Model bridge is not running.")
		}
	}()
}

// deskOpenCPAManager opens the CPA Manager Plus panel the CLI-run bridge started.
// It never passes credentials through the URL; the admin key is shown once by
// the CLI's own output, for the user to paste in.
func deskOpenCPAManager(st statusSink) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		status, err := modelbridge.ModelProxyStatus(ctx)
		if err != nil || !status.Running || status.CPAMPURL == "" {
			st.SetModelBridgeStatus("CPA Manager Plus is not running yet.")
			return
		}
		if err := openURL(status.CPAMPURL); err != nil {
			st.SetModelBridgeStatus("Could not open CPA Manager Plus: " + err.Error())
		}
	}()
}

func deskRefreshHostBadges(st statusSink) {
	knirvhost.ActiveRuntime.Lock()
	host := knirvhost.ActiveRuntime.Runtime
	knirvhost.ActiveRuntime.Unlock()
	if host == nil {
		st.SetHostStatus("Pair Controller with Host before refreshing host badges.")
		return
	}
	st.SetHostStatus("Refreshing host DVE badges…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := host.RefreshBadges(ctx); err != nil {
			st.SetHostStatus("Host badge refresh failed: " + err.Error())
			return
		}
		if err := host.SyncRegistration(ctx); err != nil {
			st.SetHostStatus("Host badges refreshed, but synchronization failed: " + err.Error())
			return
		}
		st.SetHostStatus("Host badges refreshed and synchronized.")
	}()
}

func deskStopHostControl(st statusSink) {
	knirvhost.ActiveRuntime.Lock()
	host := knirvhost.ActiveRuntime.Runtime
	knirvhost.ActiveRuntime.Runtime = nil
	knirvhost.ActiveRuntime.Unlock()
	if host != nil {
		revokeHostPairing(host) // T-1014: stopping host control revokes its pairing
		go host.Close()
	}
	st.SetHostStatus("Host control stopped and the OS DVE was deregistered.")
}

func deskOpenServerFrontend(st statusSink, rt Runtime) {
	entitlement := cm.CurrentEntitlement()
	if !entitlement.Verified {
		st.SetDesktopStatus("Controller entitlement has not been verified yet.")
		return
	}
	if !rt.ContainerRunning() {
		st.SetDesktopStatus("KNIRVSERVER is not running yet.")
		return
	}
	url := cm.ServerFrontendURL(entitlement.Mode)
	if url == "" {
		st.SetDesktopStatus("The verified Controller account has no KNIRVSERVER frontend mode.")
		return
	}
	if err := openURL(url); err != nil {
		st.SetDesktopStatus("Could not open KNIRVSERVER: " + err.Error())
	}
}

func deskOpenServerInstaller(st statusSink) {
	if !cm.CurrentEntitlement().CanInstallServer() {
		st.SetDesktopStatus(cm.ServerInstallEntitlementMessage())
		return
	}
	exe, err := os.Executable()
	if err != nil {
		st.SetDesktopStatus("Could not find the client executable: " + err.Error())
		return
	}
	if err := openTerminal(exe, "install"); err != nil {
		st.SetDesktopStatus("Could not start the optional installer: " + err.Error())
		return
	}
	st.SetDesktopStatus("Optional KNIRVSERVER installer opened in a terminal.")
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
		cmd.Env = TerminalEnvironment(extraEnv)
	}
	return cmd.Start()
}

func TerminalEnvironment(extraEnv []string) []string {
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

// deskOpenArena opens the KNIRVARENA web client embedded in this app, pointed at the
// Controller gateway. It runs on a loopback address, and no token is placed in the
// URL. Pairing with a CLI supervisor (?pair=) is done from the Arena itself.
func deskOpenArena(st statusSink) {
	go func() {
		// Opening Arena starts the embedded models daemon (S-2 AT0.5). A start
		// failure is reported on the status line; the Arena still opens.
		daemonNote := ""
		st.SetModelBridgeStatus("Starting the models daemon…")
		dctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		if err := models.StartEmbeddedDaemon(dctx, nil); err != nil {
			daemonNote = " (models daemon did not start: " + err.Error() + ")"
		}
		cancel()
		target, err := knirvserver.ArenaURL(cm.ControllerGateway(), "")
		if err != nil {
			st.SetModelBridgeStatus("Could not start the Arena: " + err.Error() + daemonNote)
			return
		}
		if err := openURL(target); err != nil {
			st.SetModelBridgeStatus("Could not open the Arena: " + err.Error() + daemonNote)
			return
		}
		st.SetModelBridgeStatus("Arena opened in your browser at " + target + daemonNote)
	}()
}

// deskOpenTestlab starts the Testlab host and opens it. Testlab is available in
// Developer mode only, and only where the sandbox gate passes (see testlab_host.go).
func deskOpenTestlab(st statusSink) {
	if cm.CurrentEntitlement().Mode != cm.UserModeDeveloper {
		st.SetModelBridgeStatus("Testlab is available in Developer mode only.")
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		base, err := testlab.EnsureTestlabRunning(ctx, st.SetModelBridgeStatus)
		if err != nil {
			st.SetModelBridgeStatus("Testlab did not start: " + err.Error())
			return
		}
		if err := openURL(base + "/"); err != nil {
			st.SetModelBridgeStatus("Could not open Testlab: " + err.Error())
		}
	}()
}
