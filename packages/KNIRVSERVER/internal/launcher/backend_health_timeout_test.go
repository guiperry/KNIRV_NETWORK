package launcher

import (
	"testing"
	"time"
)

func TestConfiguredBackendHealthTimeout(t *testing.T) {
	t.Setenv("KNIRV_BACKEND_HEALTH_TIMEOUT", "")
	if got := configuredBackendHealthTimeout(); got != defaultBackendHealthTimeout {
		t.Fatalf("default timeout = %s, want %s", got, defaultBackendHealthTimeout)
	}
	t.Setenv("KNIRV_BACKEND_HEALTH_TIMEOUT", "10m")
	if got := configuredBackendHealthTimeout(); got != 10*time.Minute {
		t.Fatalf("configured timeout = %s, want 10m", got)
	}
	t.Setenv("KNIRV_BACKEND_HEALTH_TIMEOUT", "not-a-duration")
	if got := configuredBackendHealthTimeout(); got != defaultBackendHealthTimeout {
		t.Fatalf("invalid timeout = %s, want default %s", got, defaultBackendHealthTimeout)
	}
}
