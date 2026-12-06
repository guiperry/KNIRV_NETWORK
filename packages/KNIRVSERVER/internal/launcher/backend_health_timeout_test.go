package launcher

import (
	"errors"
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
	t.Setenv("KNIRV_BACKEND_HEALTH_TIMEOUT", "45m")
	if got := configuredBackendHealthTimeout(); got != 45*time.Minute {
		t.Fatalf("configured timeout = %s, want 45m", got)
	}
	t.Setenv("KNIRV_BACKEND_HEALTH_TIMEOUT", "61m")
	if got := configuredBackendHealthTimeout(); got != defaultBackendHealthTimeout {
		t.Fatalf("out-of-range timeout = %s, want %s", got, defaultBackendHealthTimeout)
	}
}

func TestConfiguredBackendStartAttempts(t *testing.T) {
	t.Setenv("KNIRV_BACKEND_START_ATTEMPTS", "")
	if got := configuredBackendStartAttempts(); got != defaultBackendStartAttempts {
		t.Fatalf("default attempts = %d, want %d", got, defaultBackendStartAttempts)
	}
	t.Setenv("KNIRV_BACKEND_START_ATTEMPTS", "3")
	if got := configuredBackendStartAttempts(); got != 3 {
		t.Fatalf("configured attempts = %d, want 3", got)
	}
	for _, invalid := range []string{"0", "4", "not-a-number"} {
		t.Setenv("KNIRV_BACKEND_START_ATTEMPTS", invalid)
		if got := configuredBackendStartAttempts(); got != defaultBackendStartAttempts {
			t.Fatalf("attempts for %q = %d, want %d", invalid, got, defaultBackendStartAttempts)
		}
	}
}

func TestRetryBackendStartRetriesOnlyTimeouts(t *testing.T) {
	previousSleep := backendRetrySleep
	backendRetrySleep = func(time.Duration) {}
	t.Cleanup(func() { backendRetrySleep = previousSleep })

	starts, stops := 0, 0
	err := retryBackendStart(2, func() error {
		starts++
		if starts == 1 {
			return &backendHealthTimeoutError{timeout: time.Minute, blocking: "backend=starting"}
		}
		return nil
	}, func() { stops++ })
	if err != nil {
		t.Fatalf("retryBackendStart returned %v", err)
	}
	if starts != 2 || stops != 1 {
		t.Fatalf("starts=%d stops=%d, want 2 and 1", starts, stops)
	}

	starts, stops = 0, 0
	launchErr := errors.New("bad configuration")
	err = retryBackendStart(2, func() error {
		starts++
		return launchErr
	}, func() { stops++ })
	if !errors.Is(err, launchErr) {
		t.Fatalf("retryBackendStart error = %v, want %v", err, launchErr)
	}
	if starts != 1 || stops != 0 {
		t.Fatalf("non-timeout starts=%d stops=%d, want 1 and 0", starts, stops)
	}
}
