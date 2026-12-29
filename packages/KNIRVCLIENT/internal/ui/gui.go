// gui.go — Fyne-based install monitor and system tray for KNIRVSERVER.
//
// The GUI is launched automatically after the TUI install finishes. It:
//   - Displays server health status with colour-coded indicators
//   - Provides a "See Logs" button that opens a live terminal tail
//   - Provides a system-tray icon with a quick-action menu
//   - Allows the window to be closed (minimised to tray) without stopping
//     the server
//
// Build dependency: fyne.io/fyne/v2 (CGO required — use fyne-cross for
// cross-platform release builds; see Makefile).
package ui

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"image/color"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	cm "knirv-installer/internal/clientmode"
	"knirv-installer/internal/computeruse"
	knirvhost "knirv-installer/internal/host"
	"knirv-installer/internal/services"
	"knirv-installer/internal/testlab"
)

// ---------------------------------------------------------------------------
// Embedded assets
// ---------------------------------------------------------------------------

//go:embed assets/icon.png
var iconBytes []byte

// ---------------------------------------------------------------------------
// KNIRV brand colour palette — dark blue / black / white only
// ---------------------------------------------------------------------------

var (
	colBg     = color.NRGBA{R: 4, G: 10, B: 20, A: 255}     // #040a14 — near-black navy
	colPanel  = color.NRGBA{R: 8, G: 18, B: 38, A: 255}     // #081226 — dark blue panel
	colBorder = color.NRGBA{R: 20, G: 44, B: 80, A: 255}    // #142c50 — blue border
	colAccent = color.NRGBA{R: 0, G: 102, B: 204, A: 255}   // #0066cc — bright blue accent
	colText   = color.NRGBA{R: 240, G: 245, B: 255, A: 255} // #f0f5ff — near-white
	colMuted  = color.NRGBA{R: 90, G: 120, B: 165, A: 255}  // #5a78a5 — muted blue-grey
	colInput  = color.NRGBA{R: 4, G: 12, B: 26, A: 255}     // #040c1a — input background
	colButton = color.NRGBA{R: 14, G: 32, B: 64, A: 255}    // #0e2040 — button face
)

// withAlpha copies a color.Color into an NRGBA with a different alpha value.
func withAlpha(c color.Color, a uint8) color.NRGBA {
	r, g, b, _ := c.RGBA()
	return color.NRGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: a}
}

// ---------------------------------------------------------------------------
// KNIRV custom Fyne theme
// ---------------------------------------------------------------------------

type knirvTheme struct{ base fyne.Theme }

func newKnirvTheme() fyne.Theme { return &knirvTheme{base: theme.DarkTheme()} }

func (t *knirvTheme) Color(name fyne.ThemeColorName, _ fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameBackground:
		return colBg
	case theme.ColorNameOverlayBackground, theme.ColorNameMenuBackground:
		return colPanel
	case theme.ColorNameHeaderBackground:
		return color.NRGBA{R: 8, G: 16, B: 38, A: 255}
	case theme.ColorNameInputBackground:
		return colInput
	case theme.ColorNameButton, theme.ColorNameDisabledButton:
		return colButton
	case theme.ColorNameForeground:
		return colText
	case theme.ColorNameDisabled, theme.ColorNamePlaceHolder:
		return colMuted
	case theme.ColorNamePrimary, theme.ColorNameFocus:
		return colAccent
	case theme.ColorNameHover:
		return color.NRGBA{R: 0, G: 102, B: 204, A: 40}
	case theme.ColorNameSeparator, theme.ColorNameScrollBar:
		return colBorder
	case theme.ColorNameShadow:
		return color.NRGBA{R: 0, G: 0, B: 0, A: 90}
	default:
		return t.base.Color(name, theme.VariantDark)
	}
}

func (t *knirvTheme) Font(s fyne.TextStyle) fyne.Resource     { return t.base.Font(s) }
func (t *knirvTheme) Icon(n fyne.ThemeIconName) fyne.Resource { return t.base.Icon(n) }
func (t *knirvTheme) Size(n fyne.ThemeSizeName) float32       { return t.base.Size(n) }

// ---------------------------------------------------------------------------
// Health status type
// ---------------------------------------------------------------------------

type serverHealthStatus int

const (
	healthUnknown serverHealthStatus = iota
	healthStarting
	healthHealthy
	healthDegraded
	healthUnhealthy
	healthStopped
)

func (s serverHealthStatus) label() string {
	switch s {
	case healthStarting:
		return "Starting"
	case healthHealthy:
		return "Healthy"
	case healthDegraded:
		return "Degraded"
	case healthUnhealthy:
		return "Unhealthy"
	case healthStopped:
		return "Stopped"
	default:
		return "Unknown"
	}
}

func (s serverHealthStatus) detail() string {
	switch s {
	case healthStarting:
		return "Waiting for the health endpoint to respond."
	case healthHealthy:
		return "Health check is returning HTTP 200."
	case healthDegraded:
		return "Server is reachable but not yet healthy."
	case healthUnhealthy:
		return "Server responded with an error."
	case healthStopped:
		return "Container is not running."
	default:
		return "Health state has not been determined yet."
	}
}

func (s serverHealthStatus) color() color.Color {
	switch s {
	case healthStarting:
		return color.NRGBA{R: 0xFF, G: 0xC1, B: 0x07, A: 255} // amber
	case healthHealthy:
		return color.NRGBA{R: 0x00, G: 0xC8, B: 0x53, A: 255} // green
	case healthDegraded:
		return color.NRGBA{R: 0xFF, G: 0x8C, B: 0x00, A: 255} // orange
	case healthUnhealthy:
		return color.NRGBA{R: 0xFF, G: 0x32, B: 0x32, A: 255} // red
	case healthStopped:
		return color.NRGBA{R: 60, G: 60, B: 60, A: 255}
	default:
		return color.NRGBA{R: 0x60, G: 0x60, B: 0x60, A: 255}
	}
}

// ---------------------------------------------------------------------------
// healthDot widget — large coloured circle with a translucent glow ring
// ---------------------------------------------------------------------------

type healthDot struct {
	widget.BaseWidget
	status serverHealthStatus
}

func newHealthDot(s serverHealthStatus) *healthDot {
	d := &healthDot{status: s}
	d.ExtendBaseWidget(d)
	return d
}

func (d *healthDot) MinSize() fyne.Size { return fyne.NewSize(32, 32) }

func (d *healthDot) CreateRenderer() fyne.WidgetRenderer {
	c := d.status.color()
	glow := canvas.NewRectangle(withAlpha(c, 55))
	glow.CornerRadius = 16
	inner := canvas.NewRectangle(c)
	inner.CornerRadius = 11
	return &healthDotRenderer{glow: glow, inner: inner, dot: d}
}

type healthDotRenderer struct {
	glow  *canvas.Rectangle
	inner *canvas.Rectangle
	dot   *healthDot
}

func (r *healthDotRenderer) MinSize() fyne.Size { return fyne.NewSize(32, 32) }

func (r *healthDotRenderer) Layout(sz fyne.Size) {
	r.glow.Resize(sz)
	r.glow.Move(fyne.NewPos(0, 0))
	const inset = 5
	r.inner.Resize(fyne.NewSize(sz.Width-2*inset, sz.Height-2*inset))
	r.inner.Move(fyne.NewPos(inset, inset))
}

func (r *healthDotRenderer) Refresh() {
	c := r.dot.status.color()
	r.glow.FillColor = withAlpha(c, 55)
	r.glow.Refresh()
	r.inner.FillColor = c
	r.inner.Refresh()
}

func (r *healthDotRenderer) Destroy() {}

func (r *healthDotRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.glow, r.inner}
}

// ---------------------------------------------------------------------------
// GUI application state
// ---------------------------------------------------------------------------

type guiState struct {
	fyneApp fyne.App
	window  fyne.Window

	// cc is the computer-control object (T-1014). Nil when it could not start.
	cc *computeruse.LocalControl

	healthMu      sync.Mutex
	healthStatus  serverHealthStatus
	healthDetail  string
	healthDot     *healthDot
	healthTitle   *canvas.Text
	healthMessage *widget.Label

	serverBtn         *widget.Button // toggles between "Stop Server" and "Restart Server"
	cliStatus         *widget.Label
	controllerStatus  *widget.Label
	controllerQR      *canvas.Image
	controllerQRBox   *fyne.Container
	hostStatus        *widget.Label
	hostQR            *canvas.Image
	hostQRBox         *fyne.Container
	hostBadgeBox      *fyne.Container
	modelBridgeStatus *widget.Label
	loginMu           sync.Mutex
	loginActive       bool

	// consentWin is the supervisor capture consent window (T-1039). Nil when closed.
	consentWin fyne.Window

	entitlementMode     *canvas.Text
	entitlementFrontend *canvas.Text
	entitlementAccess   *canvas.Text
	serverFrontendBtn   *widget.Button
	serverActions       *fyne.Container

	failoverMu    sync.Mutex
	failoverValue *canvas.Text

	quit     chan struct{}
	quitOnce sync.Once
	// svcMgr owns every client-started child (services_menu.go, S-1 C2.5).
	svcMgr *services.Manager

	// modelCtl reaches the private model daemon for the "Your Model" panel
	// (your_model.go). Nil means unwired: the panel reports "not connected".
	modelCtl ModelController

	// rt is the installer runtime main.go hands in (see installer_runtime.go).
	rt Runtime
}

var gState *guiState

// Available reports whether the GUI should be shown for this invocation.
func Available(rt Runtime) bool { return !rt.FlagQuiet() }

// AppendLog is a no-op kept for call-site compatibility with main.go.
func AppendLog(_ string) {}

// ---------------------------------------------------------------------------
// Public API called from main.go
// ---------------------------------------------------------------------------

// Launch initialises the Fyne application and shows the monitor window.
// Blocks until the event loop exits.
func Launch(rt Runtime) {
	iconRes := fyne.NewStaticResource("icon.png", iconBytes)

	a := app.NewWithID("com.knirvcorp.client")
	a.SetIcon(iconRes)
	a.Settings().SetTheme(newKnirvTheme())

	win := a.NewWindow("KNIRV Client")
	win.Resize(fyne.NewSize(760, 760))
	win.SetFixedSize(true)

	gs := &guiState{
		fyneApp:      a,
		window:       win,
		quit:         make(chan struct{}),
		healthStatus: healthUnknown,
		healthDetail: "Waiting for the first health probe.",
		svcMgr:       services.NewManager(), // S-1 C2.5
		rt:           rt,
	}
	gState = gs
	if cc, err := computeruse.NewLocalControl(computeruse.LocalConfig{
		AuditPath:    computerControlAuditPath(),
		RevokePath:   computerControlRevokePath(),
		SettingsPath: computerControlSettingsPath(),
	}); err != nil {
		log.Printf("computer control: %v", err)
	} else {
		gs.cc = cc
		setComputerControl(cc)
	}
	gs.cleanOrphansAtStart()
	// Every quit path ends in a.Quit(), so this one hook stops all children.
	a.Lifecycle().SetOnStopped(gs.stopServicesOnExit)
	// First run with no consent record: ask before anything else. Capture stays
	// OFF until the operator grants it on that screen (T-1039).
	a.Lifecycle().SetOnStarted(func() {
		path, err := supervisorConsentPath()
		if err != nil {
			// No KNIRV_HOME or HOME: no consent record can be kept, so do not
			// prompt. Capture stays OFF (T-1040 removed the /tmp fallback).
			log.Printf("supervisor consent: %v", err)
			return
		}
		if supervisorConsentPromptNeeded(path) {
			gs.openSupervisorConsent()
		}
	})

	// A SIGTERM/SIGINT (logout, systemd/launchd stop, Ctrl-C from a terminal)
	// would otherwise kill this process without ever running the cleanup
	// below win.ShowAndRun() — routing it through a.Quit() instead means
	// there is still exactly one shutdown path, not two.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sigCh
		a.Quit()
	}()

	gs.buildUI(win, iconRes)
	// Opening the client begins the short-lived Controller QR flow. No server
	// image operation is started by this action.
	go gs.beginControllerLogin()
	go gs.refreshControllerEntitlement()
	gs.refreshHealthStatus()
	// Model bridge + CPA Manager Plus come up automatically on first launch —
	// no button required. enableModelBridge (already non-blocking) is the
	// same entry point the "Enable Model Bridge" button uses, so there is one
	// code path for bringing both up, and calling it again later (e.g. once a
	// Controller session exists) is a safe no-op for the parts already running.
	gs.enableModelBridge()

	win.SetCloseIntercept(func() {
		win.Hide()
		a.SendNotification(&fyne.Notification{
			Title:   "KNIRVSERVER",
			Content: "Running in background — click the tray icon to reopen.",
		})
	})

	go gs.monitorHealth()
	// Command Center backend + front door come up with the client (T-659 C3.3).
	go func() {
		if err := gs.startCommandCenter(); err != nil {
			log.Printf("command center: %v", err)
		}
	}()

	win.ShowAndRun()
	// win.ShowAndRun only returns on real app shutdown (the tray's "Quit
	// Monitor" item, or the OS ending the process) — SetCloseIntercept above
	// just hides the window on an ordinary close. The model bridge and CPA
	// Manager Plus are exec.Command child processes with no PR_SET_PDEATHSIG,
	// so they would otherwise keep running as orphans after this process
	// exits; stop them explicitly before quitting.
	rt.StopModelBridgeRuntime()
	testlab.StopTestlab()
	gs.quitOnce.Do(func() { close(gs.quit) })
}

// ---------------------------------------------------------------------------
// UI construction
// ---------------------------------------------------------------------------

func (gs *guiState) buildUI(win fyne.Window, iconRes fyne.Resource) {
	// ── Branded header ───────────────────────────────────────────────────
	accentBar := canvas.NewRectangle(colAccent)
	accentBar.SetMinSize(fyne.NewSize(4, 0))

	titleText := canvas.NewText("KNIRV Client", colText)
	titleText.TextStyle = fyne.TextStyle{Bold: true}
	titleText.TextSize = 17

	subText := canvas.NewText(fmt.Sprintf("v%s  ·  Controller entitlement required for server installation", gs.rt.Version()), colMuted)
	subText.TextSize = 11

	titleCol := container.NewVBox(titleText, subText)
	innerHeader := container.NewBorder(nil, nil, accentBar, nil,
		container.NewPadded(titleCol))

	headerBg := canvas.NewRectangle(colPanel)
	headerBg.StrokeColor = colBorder
	headerBg.StrokeWidth = 1

	header := container.NewVBox(
		container.NewStack(headerBg, container.NewPadded(innerHeader)),
		widget.NewSeparator(),
	)

	// ── Health panel ─────────────────────────────────────────────────────
	desktopContent := gs.buildDesktopPanel()
	healthContent := gs.buildHealthPanel()

	// ── Bottom toolbar ────────────────────────────────────────────────────
	logsBtn := widget.NewButton("See Server Logs", func() { openExternalLogs(gs.rt.ContainerName()) })
	ccBtn := widget.NewButton("Open KNIRV Command Center", gs.openCommandCenter)

	gs.serverBtn = widget.NewButton("Stop Server", gs.stopServer)

	trayBtn := widget.NewButton("Minimise to Tray", func() {
		win.Hide()
		gs.fyneApp.SendNotification(&fyne.Notification{
			Title:   "KNIRV Client",
			Content: "Running in background — click the tray icon to reopen.",
		})
	})

	toolbar := container.NewHBox(
		logsBtn,
		ccBtn,
		layout.NewSpacer(),
		gs.serverBtn,
		widget.NewSeparator(),
		trayBtn,
	)

	// ── System tray ──────────────────────────────────────────────────────
	if desk, ok := gs.fyneApp.(desktop.App); ok {
		desk.SetSystemTrayIcon(iconRes)
		desk.SetSystemTrayMenu(gs.trayMenu()) // services_menu.go
	}

	// ── Computer control banner (T-1014): Stop, Revoke, hotkey state ─────
	var top fyne.CanvasObject = header
	if gs.cc != nil {
		var refreshBanner func()
		banner, update := buildIndicator(gs.cc, func() { refreshBanner() })
		refreshBanner = update
		top = container.NewVBox(header, banner)
		// The Controller can open a session at any time, so poll the state.
		go func() {
			t := time.NewTicker(2 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-gs.quit:
					return
				case <-t.C:
					update()
				}
			}
		}()
	}

	win.SetContent(container.NewBorder(
		top,
		container.NewVBox(widget.NewSeparator(), container.NewPadded(toolbar)),
		nil, nil,
		container.NewVScroll(container.NewPadded(container.NewVBox(desktopContent, widget.NewSeparator(), healthContent))),
	))
}

// buildDesktopPanel contains client-first controls. The install button is not
// added until a Controller entitlement has been verified and grants it.
func (gs *guiState) buildDesktopPanel() fyne.CanvasObject {
	title := canvas.NewText("CONTROLLER & CLI", colMuted)
	title.TextSize = 10
	title.TextStyle = fyne.TextStyle{Bold: true}

	gs.cliStatus = widget.NewLabel(gs.rt.CLIStateText())
	gs.cliStatus.Wrapping = fyne.TextWrapWord

	var modeTile, frontendTile, accessTile fyne.CanvasObject
	modeTile, gs.entitlementMode = makeMetricTileRef("CONTROLLER MODE", "Verifying…")
	frontendTile, gs.entitlementFrontend = makeMetricTileRef("SERVER FRONTEND", "Waiting for Controller")
	accessTile, gs.entitlementAccess = makeMetricTileRef("SERVER INSTALL", "Hidden until entitled")
	statusTile := container.NewStack(
		canvas.NewRectangle(colPanel),
		container.NewPadded(container.NewVBox(canvas.NewText("CLI STATUS", colMuted), gs.cliStatus)),
	)

	gs.controllerStatus = widget.NewLabel("Creating a Controller QR…")
	gs.controllerStatus.Wrapping = fyne.TextWrapWord
	gs.controllerQRBox = container.NewCenter()
	gs.hostStatus = widget.NewLabel("Host control is off. Pair it only when you want the Controller to use this OS.")
	gs.hostStatus.Wrapping = fyne.TextWrapWord
	gs.hostQRBox = container.NewCenter()
	gs.hostBadgeBox = container.NewVBox(widget.NewLabel("Host badge controls appear after pairing."))
	connectController := widget.NewButton("Connect Controller by QR", gs.beginControllerLogin)
	pairHost := widget.NewButton("Pair Controller with Host", gs.pairControllerWithHost)
	stopHost := widget.NewButton("Stop Host Control", gs.stopHostControl)
	refreshHostBadges := widget.NewButton("Refresh Host Badges", gs.refreshHostBadges)
	installCLI := widget.NewButton("Download / Update CLI", gs.installCLI)
	pairController := widget.NewButton("Pair Controller with CLI", gs.startCLISupervisorPairing)
	openCLI := widget.NewButton("Open Installed CLI", gs.openCLI)
	gs.serverFrontendBtn = widget.NewButton("Open KNIRVSERVER", gs.openServerFrontend)
	gs.serverFrontendBtn.Disable()
	gs.serverActions = container.NewGridWithColumns(2, gs.serverFrontendBtn)

	gs.modelBridgeStatus = widget.NewLabel("Starting the model bridge and CPA Manager Plus…")
	gs.modelBridgeStatus.Wrapping = fyne.TextWrapWord
	enableModelBridgeBtn := widget.NewButton("Enable Model Bridge", gs.enableModelBridge)
	disableModelBridgeBtn := widget.NewButton("Disable Model Bridge", gs.disableModelBridge)
	openCPAManagerBtn := widget.NewButton("Open CPA Manager", gs.openCPAManager)
	openArenaBtn := widget.NewButton("Open Arena", gs.openArena)
	openTestlabBtn := widget.NewButton("Open Testlab (Developer mode)", gs.openTestlab)

	hint := widget.NewLabel("First scan the desktop QR with KNIRV Controller to connect this client and verify its entitlement. Pair Host only when you want the Controller to use this operating system; every remote input or interrupt is confirmed locally. Badges are loaded from the same gateway and synchronized to the host DVE. The model bridge and CPA Manager Plus are Supervisor-local tooling: the Controller never reaches either directly, and neither ever touches a PTY. CPA Manager Plus's one-time admin key appears in the status line above once it's ready — copy it in to log in.")
	hint.Wrapping = fyne.TextWrapWord

	return container.NewVBox(
		gs.buildModelPanel(), // "Your Model", above Controller & CLI (your_model.go)
		container.NewPadded(title),
		container.NewGridWithColumns(3, modeTile, frontendTile, accessTile),
		statusTile,
		container.NewPadded(container.NewVBox(gs.controllerStatus, gs.controllerQRBox)),
		container.NewGridWithColumns(2, connectController, pairHost, stopHost, refreshHostBadges, installCLI, pairController, openCLI, gs.serverActions),
		container.NewPadded(container.NewVBox(gs.hostStatus, gs.hostQRBox, gs.hostBadgeBox)),
		container.NewGridWithColumns(3, enableModelBridgeBtn, disableModelBridgeBtn, openCPAManagerBtn),
		container.NewGridWithColumns(2, openArenaBtn, openTestlabBtn),
		container.NewPadded(gs.modelBridgeStatus),
		hint,
	)
}

// The LoginStatusSink methods (login_view.go). They delegate to the unexported
// helpers in controller_login.go and gui.go, so the login flow sees only the interface.
func (gs *guiState) SetControllerLoginStatus(status string)     { gs.setControllerLoginStatus(status) }
func (gs *guiState) ShowControllerQR(png []byte, status string) { gs.showControllerQR(png, status) }
func (gs *guiState) ShowHostQR(png []byte, status string)       { gs.showHostQR(png, status) }
func (gs *guiState) ShowHostBadges(badges []DVEBadge)           { gs.showHostBadges(badges) }
func (gs *guiState) RefreshControllerEntitlement()              { gs.refreshControllerEntitlement() }

// statusSink / hostSink implementation (statusSink.go). Desktop actions in
// desktop_actions.go write through these; they never touch widget fields.
func (gs *guiState) SetDesktopStatus(text string) {
	fyne.Do(func() {
		if gs.cliStatus != nil {
			gs.cliStatus.SetText(text)
		}
	})
}

func (gs *guiState) SetModelBridgeStatus(status string) {
	fyne.Do(func() {
		if gs.modelBridgeStatus != nil {
			gs.modelBridgeStatus.SetText(status)
		}
	})
}

func (gs *guiState) SetHostStatus(status string) { gs.setHostStatus(status) }

func (gs *guiState) RefreshHostBadges() { deskRefreshHostBadges(gs) }

// ApproveHostAction shows the local approval dialog for a Controller host
// action. It is the window-bound half of the hostSink.
func (gs *guiState) ApproveHostAction(ctx context.Context, capability, detail string) bool {
	if gs == nil || gs.window == nil {
		return false
	}
	approval := make(chan bool, 1)
	detail = knirvhost.TruncateHostOutput(detail)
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

// Widget and menu bindings. Each delegates to the desktop action with this
// guiState as the sink, so the widget code and services_menu.go are unchanged.
func (gs *guiState) installCLI()                { deskInstallCLI(gs) }
func (gs *guiState) openCLI()                   { deskOpenCLI(gs) }
func (gs *guiState) startCLISupervisorPairing() { deskStartCLISupervisorPairing(gs) }
func (gs *guiState) pairControllerWithHost()    { deskPairControllerWithHost(gs, gs) }
func (gs *guiState) stopHostControl()           { deskStopHostControl(gs) }
func (gs *guiState) refreshHostBadges()         { deskRefreshHostBadges(gs) }
func (gs *guiState) enableModelBridge()         { deskEnableModelBridge(gs) }
func (gs *guiState) disableModelBridge()        { deskDisableModelBridge(gs) }
func (gs *guiState) openCPAManager()            { deskOpenCPAManager(gs) }
func (gs *guiState) openServerFrontend()        { deskOpenServerFrontend(gs, gs.rt) }
func (gs *guiState) openServerInstaller()       { deskOpenServerInstaller(gs) }
func (gs *guiState) openArena()                 { deskOpenArena(gs) }
func (gs *guiState) openTestlab()               { deskOpenTestlab(gs) }

// refreshControllerEntitlement keeps server capabilities out of the desktop
// until the gateway accepts the Controller-issued signed bearer token and
// returns the authenticated role and entitlement.
func (gs *guiState) refreshControllerEntitlement() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	entitlement, err := cm.RefreshControllerEntitlement(ctx)

	fyne.Do(func() {
		if err != nil {
			if gs.entitlementMode != nil {
				gs.entitlementMode.Text = "Not verified"
				gs.entitlementMode.Refresh()
			}
			if gs.entitlementFrontend != nil {
				gs.entitlementFrontend.Text = "Unavailable"
				gs.entitlementFrontend.Refresh()
			}
			if gs.entitlementAccess != nil {
				gs.entitlementAccess.Text = "Hidden"
				gs.entitlementAccess.Refresh()
			}
			if gs.cliStatus != nil {
				gs.cliStatus.SetText("Controller entitlement unavailable: " + err.Error())
			}
			return
		}

		if gs.entitlementMode != nil {
			gs.entitlementMode.Text = entitlement.Mode.DisplayName()
			gs.entitlementMode.Refresh()
		}
		if gs.entitlementFrontend != nil {
			gs.entitlementFrontend.Text = gs.rt.ServerFrontendURL(entitlement.Mode)
			gs.entitlementFrontend.Refresh()
		}
		if gs.entitlementAccess != nil {
			if entitlement.CanInstallServer() {
				gs.entitlementAccess.Text = "Allowed"
			} else {
				gs.entitlementAccess.Text = "Hidden"
			}
			gs.entitlementAccess.Refresh()
		}
		if gs.serverFrontendBtn != nil {
			if gs.rt.ServerFrontendURL(entitlement.Mode) == "" {
				gs.serverFrontendBtn.Disable()
			} else {
				gs.serverFrontendBtn.Enable()
			}
		}
		if gs.serverActions != nil {
			actions := []fyne.CanvasObject{gs.serverFrontendBtn}
			if entitlement.CanInstallServer() {
				actions = append(actions, widget.NewButton("Install KNIRVSERVER", gs.openServerInstaller))
			}
			gs.serverActions.Objects = actions
			canvas.Refresh(gs.serverActions)
		}
		if gs.cliStatus != nil {
			gs.cliStatus.SetText(fmt.Sprintf("%s · Controller entitlement verified", gs.rt.CLIStateText()))
		}
	})
}

// makeMetricTile returns a dark bordered tile with a muted heading and value.
func makeMetricTile(heading, value string) fyne.CanvasObject {
	bg := canvas.NewRectangle(colPanel)
	bg.CornerRadius = 8
	bg.StrokeColor = colBorder
	bg.StrokeWidth = 1

	head := canvas.NewText(heading, colMuted)
	head.TextSize = 10
	head.TextStyle = fyne.TextStyle{Bold: true}

	val := canvas.NewText(value, colText)
	val.TextSize = 12

	return container.NewStack(bg, container.NewPadded(container.NewVBox(head, val)))
}

// makeMetricTileRef is makeMetricTile plus a handle to the value text, for
// tiles whose value needs to be updated later (e.g. by a polling goroutine).
func makeMetricTileRef(heading, value string) (fyne.CanvasObject, *canvas.Text) {
	bg := canvas.NewRectangle(colPanel)
	bg.CornerRadius = 8
	bg.StrokeColor = colBorder
	bg.StrokeWidth = 1

	head := canvas.NewText(heading, colMuted)
	head.TextSize = 10
	head.TextStyle = fyne.TextStyle{Bold: true}

	val := canvas.NewText(value, colText)
	val.TextSize = 12

	return container.NewStack(bg, container.NewPadded(container.NewVBox(head, val))), val
}

func (gs *guiState) buildHealthPanel() fyne.CanvasObject {
	// ── Status badge ─────────────────────────────────────────────────────
	gs.healthDot = newHealthDot(healthUnknown)

	gs.healthTitle = canvas.NewText(strings.ToUpper(healthUnknown.label()), colText)
	gs.healthTitle.TextStyle = fyne.TextStyle{Bold: true}
	gs.healthTitle.TextSize = 18

	gs.healthMessage = widget.NewLabel(healthUnknown.detail())
	gs.healthMessage.Wrapping = fyne.TextWrapWord

	labelCol := container.NewVBox(gs.healthTitle, gs.healthMessage)

	statusBg := canvas.NewRectangle(color.NRGBA{R: 10, G: 22, B: 46, A: 255})
	statusBg.CornerRadius = 10
	statusBg.StrokeColor = colBorder
	statusBg.StrokeWidth = 1

	statusInner := container.NewBorder(nil, nil, gs.healthDot, nil,
		container.NewPadded(labelCol))
	statusBadge := container.NewStack(statusBg, container.NewPadded(statusInner))

	// ── Node metrics grid ─────────────────────────────────────────────────
	metricsLabel := canvas.NewText("NODE METRICS", colMuted)
	metricsLabel.TextSize = 10
	metricsLabel.TextStyle = fyne.TextStyle{Bold: true}

	endpointTile := makeMetricTile("HEALTH ENDPOINT",
		fmt.Sprintf("http://localhost:%s%s", gs.rt.FlagPort(), gs.rt.HealthPath()))
	portTile := makeMetricTile("PORT", gs.rt.FlagPort())
	containerTile := makeMetricTile("CONTAINER", gs.rt.ContainerName())
	// Secondary, operator-local surface for root-down alerting (§8's last
	// bullet) — the primary network-wide alert is the Prometheus
	// knirv_root_status rule; this is just per-install convenience.
	failoverTile, failoverVal := makeMetricTileRef("ROOT FAILOVER", "checking…")
	gs.failoverMu.Lock()
	gs.failoverValue = failoverVal
	gs.failoverMu.Unlock()

	metricsGrid := container.NewGridWithColumns(4, endpointTile, portTile, containerTile, failoverTile)

	// ── Endpoints list ────────────────────────────────────────────────────
	endpointsLabel := canvas.NewText("ENDPOINTS", colMuted)
	endpointsLabel.TextSize = 10
	endpointsLabel.TextStyle = fyne.TextStyle{Bold: true}

	type ep struct {
		name string
		addr string
	}
	endpoints := []ep{
		{"Gateway (public)", "http://localhost:8080"},
		{"UI / API", "http://localhost:8090"},
		{"Backend API", "http://localhost:8082"},
		{"P2P", "0.0.0.0:4001  (TCP + UDP)"},
	}

	epBg := canvas.NewRectangle(colPanel)
	epBg.CornerRadius = 8
	epBg.StrokeColor = colBorder
	epBg.StrokeWidth = 1

	var rows []fyne.CanvasObject
	for i, e := range endpoints {
		nameText := canvas.NewText(e.name, colMuted)
		nameText.TextSize = 12

		addrText := canvas.NewText(e.addr, colText)
		addrText.TextSize = 12
		addrText.TextStyle = fyne.TextStyle{Bold: true}

		row := container.NewBorder(nil, nil, nameText, nil,
			container.NewHBox(layout.NewSpacer(), addrText))
		rows = append(rows, row)

		if i < len(endpoints)-1 {
			sep := canvas.NewRectangle(colBorder)
			sep.SetMinSize(fyne.NewSize(0, 1))
			rows = append(rows, sep)
		}
	}

	epInner := container.NewVBox(rows...)
	epList := container.NewStack(epBg, container.NewPadded(epInner))

	return container.NewVBox(
		statusBadge,
		widget.NewSeparator(),
		container.NewPadded(metricsLabel),
		metricsGrid,
		widget.NewSeparator(),
		container.NewPadded(endpointsLabel),
		epList,
	)
}

func (gs *guiState) stopServer() {
	go func() {
		if err := gs.rt.DockerSilent("stop", gs.rt.ContainerName()); err != nil {
			gs.rt.Warn("stop via GUI failed: %v", err)
		} else {
			gs.rt.Ok("Container stopped via GUI")
		}
	}()
}

func (gs *guiState) restartServer() {
	go func() {
		if err := gs.rt.DockerSilent("start", gs.rt.ContainerName()); err != nil {
			gs.rt.Warn("restart via GUI failed: %v", err)
		} else {
			gs.rt.Ok("Container restarted via GUI")
		}
	}()
}

// ---------------------------------------------------------------------------
// Health monitoring
// ---------------------------------------------------------------------------

func (gs *guiState) refreshHealthStatus() {
	status, detail := probeServerHealth(gs.rt)
	gs.updateHealthStatus(status, detail)
}

func (gs *guiState) updateHealthStatus(status serverHealthStatus, detail string) {
	gs.healthMu.Lock()
	prev := gs.healthStatus
	gs.healthStatus = status
	gs.healthDetail = detail
	dot := gs.healthDot
	title := gs.healthTitle
	message := gs.healthMessage
	btn := gs.serverBtn
	gs.healthMu.Unlock()

	fyne.Do(func() {
		if dot != nil {
			dot.status = status
			dot.Refresh()
		}
		if title != nil {
			title.Text = strings.ToUpper(status.label())
			title.Color = status.color()
			title.Refresh()
		}
		if message != nil {
			message.SetText(detail)
		}
		// Swap button label and action when crossing the stopped boundary.
		if btn != nil && prev != status {
			if status == healthStopped {
				btn.SetText("Restart Server")
				btn.OnTapped = gs.restartServer
				btn.Refresh()
			} else if prev == healthStopped {
				btn.SetText("Stop Server")
				btn.OnTapped = gs.stopServer
				btn.Refresh()
			}
		}
	})
}

func (gs *guiState) monitorHealth() {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	// Root failover status is a registry-backed round trip on the server
	// side (GET /api/v1/monitor/root-failover) — polled far less often than
	// the local /health check.
	failoverTicker := time.NewTicker(10 * time.Second)
	defer failoverTicker.Stop()
	gs.refreshFailoverStatus()
	for {
		select {
		case <-gs.quit:
			return
		case <-ticker.C:
			gs.refreshHealthStatus()
		case <-failoverTicker.C:
			gs.refreshFailoverStatus()
		}
	}
}

// refreshFailoverStatus polls this node's own root-failover monitor endpoint
// and updates the installer's ROOT FAILOVER tile. Best-effort: a node with
// failover disabled, or one that hasn't started yet, just shows "n/a".
func (gs *guiState) refreshFailoverStatus() {
	value := probeFailoverStatus(gs.rt)
	gs.failoverMu.Lock()
	tile := gs.failoverValue
	gs.failoverMu.Unlock()
	if tile == nil {
		return
	}
	fyne.Do(func() {
		tile.Text = value
		tile.Refresh()
	})
}

func probeFailoverStatus(rt Runtime) string {
	if !rt.ContainerRunning() {
		return "n/a"
	}
	client := &http.Client{Timeout: 2 * time.Second}
	url := fmt.Sprintf("http://localhost:%s/api/v1/monitor/root-failover", rt.FlagPort())
	resp, err := client.Get(url) //nolint:gosec
	if err != nil {
		return "unreachable"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "n/a"
	}
	var parsed struct {
		Data struct {
			Phase      string `json:"phase"`
			RootStatus int    `json:"rootStatus"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "n/a"
	}
	if parsed.Data.Phase == "" {
		return "n/a"
	}
	if parsed.Data.RootStatus == 1 {
		return parsed.Data.Phase
	}
	return parsed.Data.Phase + " (root down)"
}

func probeServerHealth(rt Runtime) (serverHealthStatus, string) {
	if !rt.ContainerRunning() {
		return healthStopped, healthStopped.detail()
	}

	client := &http.Client{Timeout: 800 * time.Millisecond}
	url := fmt.Sprintf("http://localhost:%s%s", rt.FlagPort(), rt.HealthPath())
	resp, err := client.Get(url) //nolint:gosec
	if err != nil {
		return healthStarting, fmt.Sprintf("%s (%v)", healthStarting.detail(), err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusOK:
		return healthHealthy, fmt.Sprintf("%s (%s)", healthHealthy.detail(), resp.Status)
	case resp.StatusCode == http.StatusServiceUnavailable:
		return healthStarting, fmt.Sprintf("%s (%s)", healthStarting.detail(), resp.Status)
	case resp.StatusCode >= 500:
		return healthUnhealthy, fmt.Sprintf("%s (%s)", healthUnhealthy.detail(), resp.Status)
	default:
		return healthDegraded, fmt.Sprintf("%s (%s)", healthDegraded.detail(), resp.Status)
	}
}

// ---------------------------------------------------------------------------
// External terminal — opened on demand via "See Logs" button
// ---------------------------------------------------------------------------

func openExternalLogs(containerName string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		script := fmt.Sprintf(`tell application "Terminal" to do script "docker logs -f %s"`, containerName)
		cmd = exec.Command("osascript", "-e", script)
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", "cmd", "/k",
			"docker", "logs", "-f", containerName)
	default:
		for _, term := range []string{
			"gnome-terminal", "xterm", "konsole",
			"xfce4-terminal", "lxterminal", "alacritty",
		} {
			if _, err := exec.LookPath(term); err != nil {
				continue
			}
			switch term {
			case "gnome-terminal":
				cmd = exec.Command(term, "--", "docker", "logs", "-f", containerName)
			default:
				cmd = exec.Command(term, "-e",
					fmt.Sprintf("docker logs -f %s", containerName))
			}
			break
		}
	}
	if cmd != nil {
		_ = cmd.Start()
	}
}
