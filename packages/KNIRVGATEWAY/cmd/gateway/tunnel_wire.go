package main

import (
	"context"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/cloudflare"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"go.uber.org/zap"
)

// tunnelRunner is what startConfiguredTunnel needs from a runner: it starts the
// tunnel and returns when it is up or has failed. *cloudflare.TunnelRunner
// satisfies it, and tests pass a fake.
type tunnelRunner interface {
	Run(ctx context.Context) error
}

// startConfiguredTunnel is the testable body of the gateway's tunnel start. It
// gathers the decision inputs from cfg and the resolved public endpoint, decides
// whether the tunnel starts, logs the decision notes in order, and, only when
// the decision says start, builds one runner with newRunner, runs it, and
// returns it in a one-element slice. It returns nil when the tunnel does not
// start or the run fails.
//
// getenv is os.Getenv in production. newRunner is cloudflare.NewTunnelRunner in
// production; the type parameter keeps the caller's concrete runner type, so
// main.go needs no type assertion to keep the runner for shutdown.
//
// Behaviour is the same as the block it replaced in main.go: the same decision
// inputs, the same log messages in the same order, and the same runner config.
func startConfiguredTunnel[R tunnelRunner](
	ctx context.Context,
	logger *zap.Logger,
	cfg *config.Config,
	endpoint publicEndpoint,
	getenv func(string) string,
	newRunner func(cloudflare.TunnelRunnerConfig) R,
) []R {
	decision := cloudflare.DecideTunnelStart(cloudflare.TunnelInputsFromConfig(
		cfg, endpoint.TunnelName, endpoint.Hostname, getenv))
	logTunnelNotes(logger, decision.Notes)

	var started []R
	startTunnelIfDecided(decision, func(tc cloudflare.TunnelRunnerConfig) error {
		runner := newRunner(tc)
		logger.Info("Starting Cloudflare Tunnel",
			zap.String("hostname", tc.Hostname),
			zap.String("tunnel", tc.TunnelName),
			zap.Int("port", tc.ServicePort))
		if err := runner.Run(ctx); err != nil {
			logger.Warn("Cloudflare Tunnel failed",
				zap.String("hostname", tc.Hostname), zap.Error(err))
			return err
		}
		started = append(started, runner)
		logger.Info("Cloudflare Tunnel initialized",
			zap.String("publicUrl", endpoint.URL))
		return nil
	})
	return started
}

// logTunnelNotes writes the decision notes in order, warnings at Warn level and
// everything else at Info, with the note's fields as zap strings.
func logTunnelNotes(logger *zap.Logger, notes []cloudflare.TunnelNote) {
	for _, note := range notes {
		fields := make([]zap.Field, 0, len(note.Fields))
		for _, f := range note.Fields {
			fields = append(fields, zap.String(f.Key, f.Value))
		}
		if note.Level == cloudflare.TunnelNoteWarn {
			logger.Warn(note.Message, fields...)
		} else {
			logger.Info(note.Message, fields...)
		}
	}
}
