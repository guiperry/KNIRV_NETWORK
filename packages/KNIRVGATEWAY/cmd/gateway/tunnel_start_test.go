package main

import (
	"errors"
	"reflect"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/cloudflare"
)

// TestStartTunnelIfDecidedRunsOnlyWhenStart checks that the runner is called iff
// the decision says start, and with the decision's config verbatim.
func TestStartTunnelIfDecidedRunsOnlyWhenStart(t *testing.T) {
	cfg := cloudflare.TunnelRunnerConfig{TunnelName: "knirv-gateway", Hostname: "gateway.example.test", ServicePort: 8081}
	cases := []struct {
		name     string
		decision cloudflare.TunnelDecision
		wantRun  bool
	}{
		{"start", cloudflare.TunnelDecision{Start: true, Config: cfg}, true},
		{"no start with a config set", cloudflare.TunnelDecision{Start: false, Config: cfg}, false},
		{"no start, empty", cloudflare.TunnelDecision{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var calls []cloudflare.TunnelRunnerConfig
			run := func(tc cloudflare.TunnelRunnerConfig) error {
				calls = append(calls, tc)
				return nil
			}
			ok := startTunnelIfDecided(c.decision, run)
			if got := len(calls) == 1; got != c.wantRun {
				t.Fatalf("runner called %d times, want called=%v", len(calls), c.wantRun)
			}
			if c.wantRun && !reflect.DeepEqual(calls[0], c.decision.Config) {
				t.Fatalf("runner got %+v, want the decision config %+v", calls[0], c.decision.Config)
			}
			if !c.wantRun && len(calls) != 0 {
				t.Fatalf("runner must not be called: %+v", calls)
			}
			if ok != c.wantRun {
				t.Fatalf("startTunnelIfDecided() = %v, want %v", ok, c.wantRun)
			}
		})
	}
}

// TestStartTunnelIfDecidedRunErrorIsNotStarted checks that a failed run is
// reported as not started, and that the runner is still called once.
func TestStartTunnelIfDecidedRunErrorIsNotStarted(t *testing.T) {
	decision := cloudflare.TunnelDecision{Start: true, Config: cloudflare.TunnelRunnerConfig{ServicePort: 8081}}
	calls := 0
	ok := startTunnelIfDecided(decision, func(cloudflare.TunnelRunnerConfig) error {
		calls++
		return errors.New("synthetic run failure")
	})
	if ok || calls != 1 {
		t.Fatalf("ok=%v calls=%d; want ok=false calls=1", ok, calls)
	}
}
