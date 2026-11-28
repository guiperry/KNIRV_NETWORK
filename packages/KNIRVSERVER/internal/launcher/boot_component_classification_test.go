package launcher

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBootComponentClassificationTable(t *testing.T) {
	tests := []struct {
		name       string
		component  bootComponent
		configured string
		found      bool
		production bool
		wantState  bootComponentState
		wantReq    bool
		wantText   string
	}{
		{
			name:       "text-embedder required in testnet",
			component:  bootComponents[0],
			configured: "",
			found:      false,
			production: false,
			wantState:  bootComponentStateRequiredUnavailable,
			wantReq:    true,
			wantText:   "TEXT_EMBEDDER_BINARY_PATH",
		},
		{
			name:       "text-embedder cannot be disabled",
			component:  bootComponents[0],
			configured: "disabled",
			found:      false,
			production: false,
			wantState:  bootComponentStateRequiredUnavailable,
			wantReq:    true,
			wantText:   "http://127.0.0.1:8089",
		},
		{
			name:       "IPFS not configured in testnet",
			component:  bootComponents[1],
			configured: "",
			found:      false,
			production: false,
			wantState:  bootComponentStateNotConfigured,
			wantReq:    false,
			wantText:   "IPFS_BINARY_PATH",
		},
		{
			name:       "Xion not configured in testnet",
			component:  bootComponents[2],
			configured: "",
			found:      false,
			production: false,
			wantState:  bootComponentStateNotConfigured,
			wantReq:    false,
			wantText:   "XION_BINARY_PATH",
		},
		{
			name:       "IPFS explicitly disabled",
			component:  bootComponents[1],
			configured: "off",
			found:      false,
			production: false,
			wantState:  bootComponentStateDisabled,
			wantReq:    false,
			wantText:   "ipfs on PATH",
		},
		{
			name:       "IPFS not promoted to required in production",
			component:  bootComponents[1],
			configured: "",
			found:      false,
			production: true,
			wantState:  bootComponentStateNotConfigured,
			wantReq:    false,
			wantText:   "IPFS_BINARY_PATH",
		},
		{
			name:       "Xion not promoted to required in production",
			component:  bootComponents[2],
			configured: "",
			found:      false,
			production: true,
			wantState:  bootComponentStateNotConfigured,
			wantReq:    false,
			wantText:   "XION_BINARY_PATH",
		},
		{
			name:       "available component",
			component:  bootComponents[1],
			configured: "",
			found:      true,
			production: false,
			wantState:  bootComponentStateAvailable,
			wantReq:    false,
			wantText:   "IPFS_BINARY_PATH",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyBootComponent(tc.component, tc.configured, tc.found, tc.production)
			if got.Component != tc.component.Name {
				t.Fatalf("Component = %q, want %q", got.Component, tc.component.Name)
			}
			if got.State != tc.wantState {
				t.Fatalf("State = %q, want %q", got.State, tc.wantState)
			}
			if got.Required != tc.wantReq {
				t.Fatalf("Required = %t, want %t", got.Required, tc.wantReq)
			}
			if !strings.Contains(got.Message, tc.wantText) {
				t.Fatalf("Message = %q, want it to contain %q", got.Message, tc.wantText)
			}
			if !strings.Contains(got.Message, tc.component.Enablement) {
				t.Fatalf("Message = %q, want exact enablement %q", got.Message, tc.component.Enablement)
			}
		})
	}
}

func TestBootComponentTableCoversAllLauncherServices(t *testing.T) {
	want := []struct {
		name     string
		envVar   string
		required bool
	}{
		{"text-embedder", "TEXT_EMBEDDER_BINARY_PATH", true},
		{"IPFS", "IPFS_BINARY_PATH", false},
		{"Xion", "XION_BINARY_PATH", false},
	}
	if len(bootComponents) != len(want) {
		t.Fatalf("bootComponents has %d rows, want %d", len(bootComponents), len(want))
	}
	for i, expected := range want {
		component, ok := bootComponentForName(expected.name)
		if !ok {
			t.Fatalf("bootComponentForName(%q) not found", expected.name)
		}
		if component.Name != bootComponents[i].Name || component.EnvVar != bootComponents[i].EnvVar {
			t.Fatalf("row %d = %+v, want table entry %+v", i, component, bootComponents[i])
		}
		if component.EnvVar != expected.envVar || component.Required != expected.required {
			t.Fatalf("row %d = %+v, want env %q required %t", i, component, expected.envVar, expected.required)
		}
	}
}

func TestBootComponentAvailabilityUsesEnvPathAndPATH(t *testing.T) {
	component, ok := bootComponentForName("IPFS")
	if !ok {
		t.Fatal("IPFS row missing from classification table")
	}
	binary := filepath.Join(t.TempDir(), "ipfs")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(component.EnvVar, binary)
	configured, found := bootComponentAvailability(component)
	if !found || configured != binary {
		t.Fatalf("availability = (%q, %t), want (%q, true)", configured, found, binary)
	}

	t.Setenv(component.EnvVar, "disabled")
	configured, found = bootComponentAvailability(component)
	if found || configured != "disabled" {
		t.Fatalf("disabled availability = (%q, %t), want (disabled, false)", configured, found)
	}
}

func TestHandleBootStartFailureRequiredIsFatal(t *testing.T) {
	t.Setenv("TEXT_EMBEDDER_BINARY_PATH", "disabled")
	startErr := errors.New("text-embedder binary not found")
	err := handleBootStartFailure("text-embedder", startErr, false)
	if err == nil {
		t.Fatal("handleBootStartFailure() = nil, want required-but-unavailable error")
	}
	if !strings.Contains(err.Error(), "required-but-unavailable") || !strings.Contains(err.Error(), startErr.Error()) {
		t.Fatalf("error = %q, want classification and original error", err)
	}
}

func TestHandleBootStartFailureOptionalIsDegraded(t *testing.T) {
	t.Setenv("IPFS_BINARY_PATH", "disabled")
	startErr := errors.New("ipfs binary not found")
	if err := handleBootStartFailure("IPFS", startErr, false); err != nil {
		t.Fatalf("handleBootStartFailure() = %v, want nil for disabled optional component", err)
	}
}

func TestHandleBootStartFailureUnknownComponentIsFatal(t *testing.T) {
	startErr := errors.New("unknown failed")
	err := handleBootStartFailure("unknown-component", startErr, false)
	if err == nil || !strings.Contains(err.Error(), "no classification row") {
		t.Fatalf("error = %v, want no-classification-row error", err)
	}
}

// TestBootComponentProductionRequiredColumn checks each component in testnet
// and production. Only the ProductionRequired column adds production requirements.
func TestBootComponentProductionRequiredColumn(t *testing.T) {
	tests := []struct {
		name       string
		component  bootComponent
		found      bool
		production bool
		wantState  bootComponentState
		wantReq    bool
	}{
		{"text-embedder testnet missing", bootComponents[0], false, false, bootComponentStateRequiredUnavailable, true},
		{"text-embedder production missing", bootComponents[0], false, true, bootComponentStateRequiredUnavailable, true},
		{"text-embedder production found", bootComponents[0], true, true, bootComponentStateAvailable, true},
		{"IPFS testnet missing", bootComponents[1], false, false, bootComponentStateNotConfigured, false},
		{"IPFS production missing", bootComponents[1], false, true, bootComponentStateNotConfigured, false},
		{"IPFS production found", bootComponents[1], true, true, bootComponentStateAvailable, false},
		{"Xion testnet missing", bootComponents[2], false, false, bootComponentStateNotConfigured, false},
		{"Xion production missing", bootComponents[2], false, true, bootComponentStateNotConfigured, false},
		{"Xion production found", bootComponents[2], true, true, bootComponentStateAvailable, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyBootComponent(tc.component, "", tc.found, tc.production)
			if got.State != tc.wantState || got.Required != tc.wantReq {
				t.Fatalf("got (%q, required=%t), want (%q, required=%t)", got.State, got.Required, tc.wantState, tc.wantReq)
			}
		})
	}
}

// writeFailingBinary writes an executable that exists and can be located, so
// the start failure happens after discovery.
func writeFailingBinary(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// F1: a binary that was found but failed to start must not be labelled available.
func TestHandleBootStartFailureFoundRequiredIsStartFailed(t *testing.T) {
	t.Setenv("TEXT_EMBEDDER_BINARY_PATH", writeFailingBinary(t, "text-embedder"))
	err := handleBootStartFailure("text-embedder", errors.New("exit status 1"), false)
	if err == nil {
		t.Fatal("handleBootStartFailure() = nil, want start-failed error for required component")
	}
	if !strings.Contains(err.Error(), "(start-failed)") {
		t.Fatalf("error = %q, want start-failed label", err)
	}
	if strings.Contains(err.Error(), "text-embedder: available") {
		t.Fatalf("error = %q, found binary must not be labelled available", err)
	}
}

func TestHandleBootStartFailureFoundOptionalIsDegradedStartFailed(t *testing.T) {
	t.Setenv("IPFS_BINARY_PATH", writeFailingBinary(t, "ipfs"))
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	if err := handleBootStartFailure("IPFS", errors.New("exit status 1"), false); err != nil {
		t.Fatalf("handleBootStartFailure() = %v, want nil: optional component stays degraded", err)
	}
	out := buf.String()
	if !strings.Contains(out, "ERROR [DEGRADED]") || !strings.Contains(out, "(start-failed)") {
		t.Fatalf("log = %q, want DEGRADED start-failed line", out)
	}
	if strings.Contains(out, "IPFS: available") {
		t.Fatalf("log = %q, found binary must not be labelled available", out)
	}
}
