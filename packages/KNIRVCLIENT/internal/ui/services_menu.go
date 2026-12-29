// services_menu.go — tray "Services" menu and orphan cleanup (S-1 C2.5).
package ui

import (
	"context"
	"fmt"
	"log"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
	"knirv-installer/pkg/models"
)

// trayMenu builds the whole system-tray menu. Tray labels are fixed when set,
// so the menu is rebuilt after every Services action to show new states.
func (gs *guiState) trayMenu() *fyne.Menu {
	consent := fyne.NewMenuItem("Supervisor capture consent", gs.openSupervisorConsent)
	if _, err := supervisorConsentPath(); err != nil {
		// No KNIRV_HOME or HOME: the entry explains instead of opening a screen
		// that cannot save. Nil action makes it a disabled label.
		consent = fyne.NewMenuItem("Supervisor capture consent (set HOME)", nil)
	}
	return fyne.NewMenu("KNIRV Client",
		fyne.NewMenuItem("Open Client", func() {
			gs.window.Show()
			gs.window.RequestFocus()
		}),
		fyne.NewMenuItem("Connect Controller by QR", gs.beginControllerLogin),
		fyne.NewMenuItem("Pair Controller with Host", gs.pairControllerWithHost),
		fyne.NewMenuItem("Pair Controller with CLI", gs.startCLISupervisorPairing),
		consent,
		fyne.NewMenuItem("Open CLI", gs.openCLI),
		fyne.NewMenuItem("Open KNIRV Command Center", gs.openCommandCenter),
		fyne.NewMenuItem("See Logs", func() { openExternalLogs(gs.rt.ContainerName()) }),
		fyne.NewMenuItemSeparator(),
		gs.servicesMenuItem(),
		gs.computerControlItem(),
		fyne.NewMenuItemSeparator(),
		fyne.NewMenuItem("Stop Server", func() {
			go func() { _ = gs.rt.DockerSilent("stop", gs.rt.ContainerName()) }()
		}),
		fyne.NewMenuItem("Start Server", func() {
			go func() { _ = gs.rt.DockerSilent("start", gs.rt.ContainerName()) }()
		}),
		fyne.NewMenuItemSeparator(),
		// Quit goes through the app's stop hook (see gui.go), which stops every
		// registered service before the process exits.
		fyne.NewMenuItem("Quit Monitor", gs.fyneApp.Quit),
	)
}

// servicesMenuItem is the "Services" submenu: a status line, then Start and
// Stop for each registered service.
func (gs *guiState) servicesMenuItem() *fyne.MenuItem {
	item := fyne.NewMenuItem("Services", nil)
	item.ChildMenu = fyne.NewMenu("Services", gs.servicesMenuEntries()...)
	return item
}

func (gs *guiState) servicesMenuEntries() []*fyne.MenuItem {
	if gs.svcMgr == nil {
		return []*fyne.MenuItem{fyne.NewMenuItem("No service manager", nil)}
	}
	statuses := gs.svcMgr.List()
	if len(statuses) == 0 {
		return []*fyne.MenuItem{fyne.NewMenuItem("No services registered", nil)}
	}
	var entries []*fyne.MenuItem
	for _, st := range statuses {
		name := st.Name
		entries = append(entries,
			// A nil action makes the line a disabled label.
			fyne.NewMenuItem(fmt.Sprintf("%s: %s", name, st.State), nil),
			fyne.NewMenuItem("Start "+name, func() { gs.runServiceAction(name, gs.svcMgr.Start) }),
			fyne.NewMenuItem("Stop "+name, func() { gs.runServiceAction(name, gs.svcMgr.Stop) }),
			fyne.NewMenuItemSeparator(),
		)
	}
	return entries
}

// runServiceAction runs one Start or Stop off the UI thread, logs a failure,
// then rebuilds the tray so the status lines reflect the new state.
func (gs *guiState) runServiceAction(name string, act func(string) error) {
	go func() {
		if err := act(name); err != nil {
			log.Printf("services: %s: %v", name, err)
		}
		gs.refreshTrayMenu()
	}()
}

// refreshTrayMenu swaps in a freshly built tray menu.
func (gs *guiState) refreshTrayMenu() {
	if desk, ok := gs.fyneApp.(desktop.App); ok {
		desk.SetSystemTrayMenu(gs.trayMenu())
	}
}

// cleanOrphansAtStart kills children a previous client left behind. Call it
// once, before any service is started.
func (gs *guiState) cleanOrphansAtStart() {
	if gs.svcMgr == nil {
		return
	}
	for _, line := range gs.svcMgr.CleanOrphans() {
		log.Printf("services: %s", line)
	}
}

// stopServicesOnExit stops every child. It runs from the app's stop hook, which
// fires on every quit path: the tray item, the window, SIGTERM and SIGINT.
func (gs *guiState) stopServicesOnExit() {
	stopCommandCenterFrontDoor()
	stopEmbeddedModelsDaemon()
	if gs.cc != nil {
		_ = gs.cc.Close() // unregister the Stop hotkey (T-1014)
	}
	if gs.svcMgr == nil {
		return
	}
	if err := gs.svcMgr.StopAll(); err != nil {
		log.Printf("services: stop on quit: %v", err)
	}
}

// stopEmbeddedModelsDaemon stops the embedded models daemon that deskOpenArena started
// (S-2 AT0.5). It runs on every quit path through stopServicesOnExit.
func stopEmbeddedModelsDaemon() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := models.StopEmbeddedDaemon(ctx); err != nil {
		log.Printf("models daemon: stop on quit: %v", err)
	}
}
