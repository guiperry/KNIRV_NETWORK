package services

import (
	"errors"
	"fmt"
	"time"
)

const (
	defaultBackoffMin = time.Second
	defaultBackoffMax = 30 * time.Second
)

// ClientRoutePrefix is where client-owned HTTP routes live (spec C2.2).
// It never overlaps KNIRVSERVER's /api/ paths.
const ClientRoutePrefix = "/client/v1/"

// RestartPolicy controls how a service that crashes is restarted. A non-zero
// exit or a signal counts as a crash; a clean exit 0 ends the service without a
// restart. MaxRestarts 0 means a crash marks the service failed without a restart.
// Zero BackoffMin or BackoffMax use the defaults (1s and 30s).
type RestartPolicy struct {
	MaxRestarts int
	BackoffMin  time.Duration
	BackoffMax  time.Duration
}

// Delay returns the wait before restart attempt n (0-based): BackoffMin doubled
// n times, capped at BackoffMax.
func (p RestartPolicy) Delay(attempt int) time.Duration {
	lo, hi := p.BackoffMin, p.BackoffMax
	if lo <= 0 {
		lo = defaultBackoffMin
	}
	if hi <= 0 {
		hi = defaultBackoffMax
	}
	if hi < lo {
		hi = lo
	}
	d := lo
	for i := 0; i < attempt && d < hi; i++ {
		d *= 2
	}
	if d > hi {
		d = hi
	}
	return d
}

// HealthCheck describes how readiness is probed. An empty URL means
// process liveness only.
type HealthCheck struct {
	URL      string
	Interval time.Duration
	Timeout  time.Duration
}

// Service is the definition the manager runs.
type Service struct {
	Name    string
	Command string
	Args    []string
	Env     []string
	Ports   []int
	DataDir string
	Health  HealthCheck
	Restart RestartPolicy
}

// Validate reports the first problem that would make the service unrunnable.
func (s Service) Validate() error {
	if s.Name == "" {
		return errors.New("service name is empty")
	}
	if s.Command == "" {
		return fmt.Errorf("service %q: command is empty", s.Name)
	}
	for _, p := range s.Ports {
		if p <= 0 || p > 65535 {
			return fmt.Errorf("service %q: invalid port %d", s.Name, p)
		}
	}
	if s.Restart.MaxRestarts < 0 {
		return fmt.Errorf("service %q: negative MaxRestarts", s.Name)
	}
	if s.Restart.BackoffMin > 0 && s.Restart.BackoffMax > 0 && s.Restart.BackoffMax < s.Restart.BackoffMin {
		return fmt.Errorf("service %q: BackoffMax is below BackoffMin", s.Name)
	}
	return nil
}
