package main

import "github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/cloudflare"

// startTunnelIfDecided runs run with the decision's runner config if, and only
// if, the decision says the tunnel starts. It reports whether run was called and
// returned nil. main.go calls it with the closure that builds and runs the
// runner; that closure is not unit-testable without a live cloudflared, so the
// guard lives here, where a fake run func can check it.
func startTunnelIfDecided(decision cloudflare.TunnelDecision, run func(cloudflare.TunnelRunnerConfig) error) bool {
	if !decision.Start {
		return false
	}
	return run(decision.Config) == nil
}
