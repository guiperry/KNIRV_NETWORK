package services

import (
	"testing"
	"time"
)

func TestServiceValidate(t *testing.T) {
	cases := []struct {
		name    string
		svc     Service
		wantErr bool
	}{
		{"ok", Service{Name: "a", Command: "/bin/true"}, false},
		{"empty name", Service{Command: "/bin/true"}, true},
		{"empty command", Service{Name: "a"}, true},
		{"port zero", Service{Name: "a", Command: "x", Ports: []int{0}}, true},
		{"port too large", Service{Name: "a", Command: "x", Ports: []int{70000}}, true},
		{"negative restarts", Service{Name: "a", Command: "x", Restart: RestartPolicy{MaxRestarts: -1}}, true},
		{"backoff max below min", Service{Name: "a", Command: "x", Restart: RestartPolicy{
			BackoffMin: 2 * time.Second, BackoffMax: time.Second}}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.svc.Validate()
			if (err != nil) != c.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, c.wantErr)
			}
		})
	}
}

func TestRestartPolicyDelayDoublesAndCaps(t *testing.T) {
	p := RestartPolicy{BackoffMin: 100 * time.Millisecond, BackoffMax: 500 * time.Millisecond}
	want := []time.Duration{
		100 * time.Millisecond,
		200 * time.Millisecond,
		400 * time.Millisecond,
		500 * time.Millisecond,
		500 * time.Millisecond,
	}
	for i, w := range want {
		if got := p.Delay(i); got != w {
			t.Fatalf("Delay(%d) = %v, want %v", i, got, w)
		}
	}
}

func TestRestartPolicyDefaults(t *testing.T) {
	var p RestartPolicy
	if got := p.Delay(0); got != defaultBackoffMin {
		t.Fatalf("Delay(0) = %v, want default min %v", got, defaultBackoffMin)
	}
	if got := p.Delay(50); got != defaultBackoffMax {
		t.Fatalf("Delay(50) = %v, want default max %v", got, defaultBackoffMax)
	}
}

func TestClientRoutePrefixIsNotKNIRVServerAPI(t *testing.T) {
	if ClientRoutePrefix != "/client/v1/" {
		t.Fatalf("ClientRoutePrefix = %q", ClientRoutePrefix)
	}
}
