package cloudflare

import (
	"bytes"
	"errors"
	"log"
	"net/http"
	"strings"
	"testing"
)

func blockCloudflaredMaintenance(t *testing.T) {
	t.Helper()
	oldGet, oldFind, oldUpdate, oldOutput := httpGet, findCloudflaredForBoot, updateCloudflaredForBoot, versionOutput
	t.Cleanup(func() {
		httpGet, findCloudflaredForBoot, updateCloudflaredForBoot, versionOutput = oldGet, oldFind, oldUpdate, oldOutput
	})
	httpGet = func(string) (*http.Response, error) {
		t.Fatal("normal boot used network")
		return nil, errors.New("network")
	}
	versionOutput = func(string) (string, error) {
		t.Fatal("normal boot spawned cloudflared")
		return "", errors.New("runner")
	}
}

func TestEnsureCloudflaredAutoUpdateRequiresExactOne(t *testing.T) {
	for _, tc := range []struct {
		name       string
		value      string
		wantUpdate bool
	}{
		{name: "enabled", value: "1", wantUpdate: true},
		{name: "ten", value: "10"},
		{name: "trailing-space", value: "1 "},
		{name: "suffix", value: "1x"},
		{name: "true", value: "true"},
		{name: "yes", value: "yes"},
		{name: "empty", value: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KNIRV_CLOUDFLARED_AUTO_UPDATE", tc.value)
			blockCloudflaredMaintenance(t)
			findCloudflaredForBoot = func() (string, error) { return "/pinned/cloudflared", nil }
			updates := 0
			updateCloudflaredForBoot = func(path string) string {
				updates++
				return path
			}

			got, err := EnsureCloudflared()
			if err != nil || got != "/pinned/cloudflared" {
				t.Fatalf("EnsureCloudflared = %q, %v", got, err)
			}
			if (updates == 1) != tc.wantUpdate {
				t.Fatalf("updates = %d, want enabled=%t", updates, tc.wantUpdate)
			}
		})
	}
}

func TestEnsureCloudflaredPathOverrideSkipsAutoUpdate(t *testing.T) {
	t.Setenv("KNIRV_CLOUDFLARED_AUTO_UPDATE", "1")
	t.Setenv("CLOUDFLARED_PATH", "/pinned/cloudflared")
	blockCloudflaredMaintenance(t)
	findCloudflaredForBoot = func() (string, error) { return "/pinned/cloudflared", nil }
	updates := 0
	updateCloudflaredForBoot = func(path string) string {
		updates++
		return path
	}

	got, err := EnsureCloudflared()
	if err != nil || got != "/pinned/cloudflared" {
		t.Fatalf("EnsureCloudflared = %q, %v", got, err)
	}
	if updates != 0 {
		t.Fatalf("updates = %d, want 0 when CLOUDFLARED_PATH is set", updates)
	}
}

func TestEnsureCloudflaredLogsAutoUpdateStateOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		state string
	}{
		{name: "enabled", value: "1", state: "enabled"},
		{name: "disabled", value: "", state: "disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blockCloudflaredMaintenance(t)
			t.Setenv("KNIRV_CLOUDFLARED_AUTO_UPDATE", tc.value)
			findCloudflaredForBoot = func() (string, error) { return "/pinned/cloudflared", nil }
			updateCloudflaredForBoot = func(path string) string { return path }

			oldOutput := log.Writer()
			var logs bytes.Buffer
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(oldOutput) })

			if _, err := EnsureCloudflared(); err != nil {
				t.Fatalf("EnsureCloudflared error = %v", err)
			}
			message := "[cloudflare] cloudflared auto update " + tc.state
			if got := strings.Count(logs.String(), message); got != 1 {
				t.Fatalf("%s log count = %d, want 1", tc.state, got)
			}
			otherState := "enabled"
			if tc.state == "enabled" {
				otherState = "disabled"
			}
			if strings.Contains(logs.String(), otherState) {
				t.Fatalf("auto-update log unexpectedly reported %s: %q", otherState, logs.String())
			}
		})
	}
}

func TestEnsureCloudflaredNormalBootReturnsErrorWhenMissing(t *testing.T) {
	for _, value := range []string{"", "2"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("KNIRV_CLOUDFLARED_AUTO_UPDATE", value)
			blockCloudflaredMaintenance(t)
			findCloudflaredForBoot = func() (string, error) { return "", errors.New("missing") }
			_, err := EnsureCloudflared()
			if err == nil || !strings.Contains(err.Error(), "cloudflared not found") {
				t.Fatalf("EnsureCloudflared missing binary error = %v", err)
			}
		})
	}
}

func TestEnsureCloudflaredNormalBootDoesNotMaintainPresentBinary(t *testing.T) {
	for _, value := range []string{"", "0", "2", "true"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("KNIRV_CLOUDFLARED_AUTO_UPDATE", value)
			blockCloudflaredMaintenance(t)
			findCloudflaredForBoot = func() (string, error) { return "/pinned/cloudflared", nil }
			got, err := EnsureCloudflared()
			if err != nil || got != "/pinned/cloudflared" {
				t.Fatalf("EnsureCloudflared = %q, %v", got, err)
			}
		})
	}
}
