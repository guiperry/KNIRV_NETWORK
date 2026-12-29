package models

import (
	"context"
	"sync"

	"go.uber.org/zap"
)

// embeddedDaemon holds the client's one embedded KNIRVMODELS daemon (S-2 AT0.5, PM2.1).
// The client starts it when Arena opens and stops it on quit. Nothing else calls these.
var embeddedDaemon struct {
	mu  sync.Mutex
	mgr *Manager
}

// StartEmbeddedDaemon starts the embedded models daemon in headless mode. While the daemon
// runs, a second call is a no-op. A nil logger logs nothing.
func StartEmbeddedDaemon(ctx context.Context, logger *zap.Logger) error {
	embeddedDaemon.mu.Lock()
	defer embeddedDaemon.mu.Unlock()

	if embeddedDaemon.mgr != nil && embeddedDaemon.mgr.IsRunning() {
		return nil
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	cfg := DefaultManagerConfig()
	cfg.HeadlessMode = true
	mgr := NewManager(cfg, logger)
	if err := mgr.Start(ctx); err != nil {
		return err
	}
	embeddedDaemon.mgr = mgr
	return nil
}

// StopEmbeddedDaemon stops the daemon started by StartEmbeddedDaemon and clears the handle,
// even when the stop reports an error. With no daemon started it returns nil.
func StopEmbeddedDaemon(ctx context.Context) error {
	embeddedDaemon.mu.Lock()
	defer embeddedDaemon.mu.Unlock()

	mgr := embeddedDaemon.mgr
	if mgr == nil {
		return nil
	}
	err := mgr.Stop(ctx)
	embeddedDaemon.mgr = nil
	return err
}

// EmbeddedDaemonRunning reports whether the embedded models daemon is running.
func EmbeddedDaemonRunning() bool {
	embeddedDaemon.mu.Lock()
	defer embeddedDaemon.mu.Unlock()
	return embeddedDaemon.mgr != nil && embeddedDaemon.mgr.IsRunning()
}
