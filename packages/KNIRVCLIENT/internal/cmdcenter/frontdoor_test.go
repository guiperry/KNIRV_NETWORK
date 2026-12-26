package cmdcenter

import (
	"testing"

	"knirv-installer/internal/frontdoor"
	"knirv-installer/internal/services"
)

func TestFrontDoorConfigLayout(t *testing.T) {
	cfg, err := FrontDoorConfig("tok")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.App != FrontDoorApp {
		t.Fatalf("app %q", cfg.App)
	}
	if got := cfg.Upstream.Port(); got != "47105" {
		t.Fatalf("default upstream port %s, want GUI 47105", got)
	}
	want := map[string]struct {
		port  string
		token string
		strip bool
	}{
		"/api/":       {"47104", "tok", false},
		"/svc/mcp/":   {"47106", "", true},
		"/svc/chain/": {"47107", "", true},
	}
	if len(cfg.Routes) != len(want) {
		t.Fatalf("routes %d, want %d", len(cfg.Routes), len(want))
	}
	for _, r := range cfg.Routes {
		w, ok := want[r.Prefix]
		if !ok {
			t.Fatalf("unexpected route %q", r.Prefix)
		}
		if r.Upstream.Port() != w.port || r.UpstreamToken != w.token || r.StripPrefix != w.strip {
			t.Fatalf("route %q: port=%s token=%q strip=%v", r.Prefix, r.Upstream.Port(), r.UpstreamToken, r.StripPrefix)
		}
	}
}

func TestFrontDoorConfigBuilds(t *testing.T) {
	cfg, err := FrontDoorConfig("tok")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := frontdoor.New(cfg); err != nil {
		t.Fatalf("front door rejects its own layout: %v", err)
	}
}

func TestFrontDoorBindIsLoopbackFixedPort(t *testing.T) {
	if FrontDoorBind() != "127.0.0.1:47101" {
		t.Fatalf("bind %s", FrontDoorBind())
	}
	if services.PortCommandCenter != 47101 {
		t.Fatal("PortCommandCenter moved")
	}
}
