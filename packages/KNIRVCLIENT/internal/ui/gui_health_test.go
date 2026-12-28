package ui

import "testing"

func TestServerHealthStatusLabels(t *testing.T) {
	tests := []struct {
		name   string
		status serverHealthStatus
		label  string
		detail string
	}{
		{name: "healthy", status: healthHealthy, label: "Healthy", detail: "Health check is returning HTTP 200."},
		{name: "starting", status: healthStarting, label: "Starting", detail: "Waiting for the health endpoint to respond."},
		{name: "stopped", status: healthStopped, label: "Stopped", detail: "Container is not running."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.status.label(); got != tt.label {
				t.Fatalf("label() = %q, want %q", got, tt.label)
			}
			if got := tt.status.detail(); got != tt.detail {
				t.Fatalf("detail() = %q, want %q", got, tt.detail)
			}
		})
	}
}
