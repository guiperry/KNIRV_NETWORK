// command_center.go — runs the Command Center backend as a client-managed
// service and opens it through the 47101 front door (S-1 C3.3, C3.5, C3.6).
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"knirv-installer/internal/cmdcenter"
	"knirv-installer/internal/frontdoor"
)

// ccState holds the running front door. The session token it generates lives
// only in memory; the Open action hands it to the browser once.
var ccState struct {
	sync.Mutex
	fd     *frontdoor.FrontDoor
	cancel context.CancelFunc
}

// commandCenterDataDir is the backend's working directory (ports.config and
// its database). It is never wiped by the client.
func commandCenterDataDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve client configuration directory: %w", err)
	}
	return filepath.Join(dir, "knirv-client", "command-center"), nil
}

// startCommandCenter extracts the embedded backend, registers and starts it,
// waits for health, then serves the front door. It runs off the UI thread.
func (gs *guiState) startCommandCenter() error {
	if gs.svcMgr == nil {
		return errors.New("command center: no service manager")
	}
	dataDir, err := commandCenterDataDir()
	if err != nil {
		return err
	}
	token, err := cmdcenter.NewToken()
	if err != nil {
		return err
	}
	name := "command-backend"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bin, err := cmdcenter.ExtractBinary(dataDir, name, cmdcenter.EmbeddedBackend())
	if err != nil {
		return fmt.Errorf("command center: %w", err)
	}
	if err := cmdcenter.WritePortsConfig(dataDir); err != nil {
		return err
	}
	svc, err := cmdcenter.Service(bin, dataDir, token)
	if err != nil {
		return err
	}
	if err := gs.svcMgr.Register(svc); err != nil {
		return fmt.Errorf("command center: register: %w", err)
	}
	if err := gs.svcMgr.Start(svc.Name); err != nil {
		return fmt.Errorf("command center: start: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := cmdcenter.WaitHealthy(ctx, svc.Health.URL, token, 500*time.Millisecond); err != nil {
		return err
	}
	cfg, err := cmdcenter.FrontDoorConfig(token)
	if err != nil {
		return err
	}
	fd, err := frontdoor.New(cfg)
	if err != nil {
		return err
	}
	serveCtx, serveCancel := context.WithCancel(context.Background())
	ccState.Lock()
	stopCommandCenterFrontDoorLocked()
	ccState.fd = fd
	ccState.cancel = serveCancel
	ccState.Unlock()
	go func() {
		if err := frontdoor.Serve(serveCtx, cmdcenter.FrontDoorBind(), fd); err != nil {
			log.Printf("command center front door: %v", err)
		}
	}()
	log.Printf("command center: ready at %s", cmdcenter.FrontDoorBase())
	return nil
}

// openCommandCenter opens the Command Center in the browser. The exchange URL
// sets the front-door session cookie and redirects to the app.
func (gs *guiState) openCommandCenter() {
	ccState.Lock()
	fd := ccState.fd
	ccState.Unlock()
	if fd == nil {
		log.Printf("command center: not running yet; see the Services menu or logs")
		return
	}
	u := cmdcenter.FrontDoorBase() + frontdoor.ExchangePath + "?token=" + url.QueryEscape(fd.SessionToken())
	if err := openURL(u); err != nil {
		log.Printf("command center: open browser: %v", err)
	}
}

// stopCommandCenterFrontDoor stops serving the front door. The backend itself
// is stopped by svcMgr.StopAll on quit.
func stopCommandCenterFrontDoor() {
	ccState.Lock()
	defer ccState.Unlock()
	stopCommandCenterFrontDoorLocked()
}

func stopCommandCenterFrontDoorLocked() {
	if ccState.cancel != nil {
		ccState.cancel()
	}
	ccState.cancel = nil
	ccState.fd = nil
}
