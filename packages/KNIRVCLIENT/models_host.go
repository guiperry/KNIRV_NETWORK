package main

// models_host.go runs KNIRVMODELS inside the desktop client, the way KNIRVSERVER
// does (package knirv-installer/models is the copied management package). The
// daemon is embedded from the release build (make client-models) and extracted to
// the client's app-data folder. Two instances run from that binary:
//
//   - the daemon (Manager), serving HASHER, HEART and HEAD on knirvmodels.sock;
//   - the inference instance (Inference), serving the pre-trained chat models
//     (Colibri first, llama.cpp as fallback) on llama.sock. Chat stays on these
//     backends, as it does in KNIRVSERVER.
//
// KNIRV_APP_DATA_DIR is pointed at the client's own folder so the management
// package never reads or migrates KNIRVSERVER's data.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"go.uber.org/zap"

	"knirv-installer/models"
)

type modelsStatusView struct {
	Running       bool   `json:"running"`
	Daemon        string `json:"daemon"`
	Inference     string `json:"inference"`
	SocketPath    string `json:"socketPath"`
	InferenceSock string `json:"inferenceSocket"`
}

var modelsHost struct {
	sync.Mutex
	mgr    *models.Manager
	inf    *models.Inference
	cancel context.CancelFunc
	logs   []*os.File
}

// modelsRoot is the client-owned folder for the models daemon, its sockets, data and logs.
func modelsRoot() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve client configuration directory: %w", err)
	}
	return filepath.Join(dir, "knirv-client", "models"), nil
}

// ensureModelsRunning extracts the embedded daemon and starts both instances.
// It is idempotent: a running daemon is reused.
func ensureModelsRunning(ctx context.Context, status func(string)) error {
	if status == nil {
		status = func(string) {}
	}
	modelsHost.Lock()
	defer modelsHost.Unlock()
	if modelsHost.mgr != nil && modelsHost.mgr.IsRunning() {
		return nil
	}

	root, err := modelsRoot()
	if err != nil {
		return err
	}
	for _, sub := range []string{"bin", "sockets", "knirvmodels", "logs"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
			return fmt.Errorf("create models directory: %w", err)
		}
	}
	// The management package resolves its app-data folder from this variable. Keep
	// it on the client's own folder so KNIRVSERVER's data is never read or migrated.
	if err := os.Setenv("KNIRV_APP_DATA_DIR", root); err != nil {
		return err
	}

	status("Preparing KNIRVMODELS…")
	binPath, err := models.ExtractEmbeddedBinary(filepath.Join(root, "bin"))
	if err != nil {
		return fmt.Errorf("KNIRVMODELS is unavailable: %w", err)
	}

	daemonLog, err := os.OpenFile(filepath.Join(root, "logs", "knirvmodels.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open KNIRVMODELS log: %w", err)
	}
	inferenceLog, err := os.OpenFile(filepath.Join(root, "logs", "inference.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		daemonLog.Close()
		return fmt.Errorf("open inference log: %w", err)
	}

	socketPath := filepath.Join(root, "sockets", "knirvmodels.sock")
	mgr := models.NewManager(&models.ManagerConfig{
		BinaryPath:   binPath,
		SocketPath:   socketPath,
		DataPath:     filepath.Join(root, "knirvmodels"),
		SocketPerm:   models.DefaultSocketPerm,
		HeadlessMode: true,
		Stdout:       daemonLog,
		Stderr:       daemonLog,
	}, zap.NewNop())

	status("Starting KNIRVMODELS daemon…")
	startCtx, cancelStart := context.WithTimeout(ctx, 60*time.Second)
	defer cancelStart()
	if err := mgr.Start(startCtx); err != nil {
		daemonLog.Close()
		inferenceLog.Close()
		return fmt.Errorf("start KNIRVMODELS: %w", err)
	}

	inf := models.NewInference(models.InferenceConfig{
		BinDir:     filepath.Join(root, "bin"),
		SocketPath: filepath.Join(root, "sockets", "llama.sock"),
		Stdout:     inferenceLog,
		Stderr:     inferenceLog,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(inferenceLog, time.Now().Format(time.RFC3339)+" "+format+"\n", args...)
		},
	})
	runCtx, cancel := context.WithCancel(context.Background())
	go func() {
		if err := inf.Run(runCtx); err != nil && runCtx.Err() == nil {
			status("KNIRVMODELS inference stopped: " + err.Error())
		}
	}()

	modelsHost.mgr = mgr
	modelsHost.inf = inf
	modelsHost.cancel = cancel
	modelsHost.logs = []*os.File{daemonLog, inferenceLog}
	status("KNIRVMODELS running (daemon " + socketPath + ")")
	return nil
}

// stopModels stops the inference instance and then the daemon.
func stopModels(ctx context.Context) error {
	modelsHost.Lock()
	defer modelsHost.Unlock()
	if modelsHost.mgr == nil {
		return nil
	}
	if modelsHost.cancel != nil {
		modelsHost.cancel()
	}
	err := modelsHost.mgr.Stop(ctx)
	for _, f := range modelsHost.logs {
		f.Close()
	}
	modelsHost.mgr = nil
	modelsHost.inf = nil
	modelsHost.cancel = nil
	modelsHost.logs = nil
	return err
}

// modelsStatus reports both instances' state.
func modelsStatus() modelsStatusView {
	modelsHost.Lock()
	defer modelsHost.Unlock()
	view := modelsStatusView{Daemon: "stopped", Inference: "stopped"}
	if modelsHost.mgr != nil && modelsHost.mgr.IsRunning() {
		view.Running = true
		view.Daemon = "running"
		view.SocketPath = modelsHost.mgr.GetSocketPath()
	}
	if modelsHost.inf != nil && modelsHost.inf.PID() != 0 {
		view.Inference = "running"
		view.InferenceSock = modelsHost.inf.SocketPath()
	}
	return view
}
