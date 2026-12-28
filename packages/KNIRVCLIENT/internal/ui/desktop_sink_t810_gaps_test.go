package ui

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	cm "knirv-installer/internal/clientmode"
	knirvhost "knirv-installer/internal/host"
)

// T-810 (T-748c) gap tests by t2j. Scratch only. Covers the failure paths the
// co-author patch (desktop_sink_t810_test.go) leaves open:
//   - deskPairControllerWithHost when host creation fails (bad gateway):
//     failure reaches the host status, hostSink is never called, no runtime kept.
//   - deskStopHostControl with a live runtime: handle cleared synchronously,
//     host closed asynchronously (stop channel closed), no QR/badge/approve calls.
//   - deskRefreshHostBadges with a live runtime whose gateway is unreachable:
//     failure reported on host status through the sink.
// Names are unique (t810Gap...) so this file applies alone on the authored tree.

// t810GapSink is a mutex-guarded statusSink: the desk* actions write from goroutines.
type t810GapSink struct {
	mu          sync.Mutex
	desktop     []string
	modelBridge []string
	host        []string
}

func (s *t810GapSink) SetDesktopStatus(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.desktop = append(s.desktop, text)
}

func (s *t810GapSink) SetModelBridgeStatus(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.modelBridge = append(s.modelBridge, text)
}

func (s *t810GapSink) SetHostStatus(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.host = append(s.host, text)
}

func (s *t810GapSink) RefreshHostBadges() {}

func (s *t810GapSink) hostLines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.host...)
}

// t810GapHostSink counts calls; atomic-free is fine because each test reads
// it only after the goroutine that could write it has reported its host status.
type t810GapHostSink struct {
	mu       sync.Mutex
	qr       int
	badges   int
	approves int
}

func (h *t810GapHostSink) ShowHostQR(png []byte, status string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.qr++
}

func (h *t810GapHostSink) ShowHostBadges(badges []DVEBadge) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.badges++
}

func (h *t810GapHostSink) ApproveHostAction(ctx context.Context, capability, detail string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.approves++
	return false
}

func (h *t810GapHostSink) counts() (int, int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.qr, h.badges, h.approves
}

var (
	_ statusSink = (*t810GapSink)(nil)
	_ hostSink   = (*t810GapHostSink)(nil)
)

// t810GapIsolate points the user config dir at a fresh temp dir (XDG on Linux)
// and empties PATH. Returns the config root used by os.UserConfigDir.
func t810GapIsolate(t *testing.T) string {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := filepath.Join(home, ".config")
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	return cfg
}

// t810GapSwapRuntime installs rt as the active host runtime and restores the
// previous value at cleanup.
func t810GapSwapRuntime(t *testing.T, rt *knirvhost.HostRuntime) {
	t.Helper()
	knirvhost.ActiveRuntime.Lock()
	prev := knirvhost.ActiveRuntime.Runtime
	knirvhost.ActiveRuntime.Runtime = rt
	knirvhost.ActiveRuntime.Unlock()
	t.Cleanup(func() {
		knirvhost.ActiveRuntime.Lock()
		knirvhost.ActiveRuntime.Runtime = prev
		knirvhost.ActiveRuntime.Unlock()
	})
}

// t810GapWaitFor polls cond until it holds or the deadline passes.
func t810GapWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// t810GapLiveRuntime builds a runtime whose gateway is a refused loopback port,
// so every outbound call fails fast without leaving the host.
func t810GapLiveRuntime() *knirvhost.HostRuntime {
	return knirvhost.NewTestHostRuntime(cm.ControllerSession{Gateway: "http://127.0.0.1:1", Token: "t810-gap"}, &http.Client{Timeout: 2 * time.Second}, func(string) {})
}

func TestDeskPairControllerWithHostBadGatewayFailsThroughSinkOnly(t *testing.T) {
	cfg := t810GapIsolate(t)
	t810GapSwapRuntime(t, nil)

	// A loopback gateway passes loadControllerSession (HTTP allowed only for
	// loopback), then deriveHostDVEIdentity fails on connection refused to
	// 127.0.0.1:1 in the goroutine. That is the real failure path. No external
	// network is touched, and the failure is immediate.
	dir := filepath.Join(cfg, "knirv-client")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	session := `{"gateway":"http://127.0.0.1:1","token":"t810-gap"}`
	if err := os.WriteFile(filepath.Join(dir, "controller-session.json"), []byte(session), 0o600); err != nil {
		t.Fatal(err)
	}

	st := &t810GapSink{}
	hs := &t810GapHostSink{}
	deskPairControllerWithHost(st, hs)

	t810GapWaitFor(t, "host pairing failure status", func() bool {
		for _, line := range st.hostLines() {
			if strings.HasPrefix(line, "Host pairing failed: ") {
				return true
			}
		}
		return false
	})

	qr, badges, approves := hs.counts()
	if qr != 0 || badges != 0 || approves != 0 {
		t.Fatalf("host sink called after failed pairing: qr=%d badges=%d approve=%d", qr, badges, approves)
	}
	knirvhost.ActiveRuntime.Lock()
	kept := knirvhost.ActiveRuntime.Runtime
	knirvhost.ActiveRuntime.Unlock()
	if kept != nil {
		t.Fatalf("failed pairing left a runtime in the active handle")
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.desktop) != 0 {
		t.Fatalf("host pairing failure wrote desktop status %q; it must use SetHostStatus only", st.desktop)
	}
}

func TestDeskStopHostControlLiveRuntimeClearsHandleAndClosesAsync(t *testing.T) {
	t810GapIsolate(t)
	rt := t810GapLiveRuntime()
	t810GapSwapRuntime(t, rt)

	st := &t810GapSink{}
	hs := &t810GapHostSink{}
	deskStopHostControl(st)

	// The handle is cleared synchronously, before the async close runs.
	knirvhost.ActiveRuntime.Lock()
	cleared := knirvhost.ActiveRuntime.Runtime == nil
	knirvhost.ActiveRuntime.Unlock()
	if !cleared {
		t.Fatalf("active runtime still set after stop")
	}

	// The async close closes the stop channel.
	select {
	case <-rt.StopChanForTest():
	case <-time.After(5 * time.Second):
		t.Fatalf("host runtime was not closed after stop")
	}

	want := "Host control stopped and the OS DVE was deregistered."
	lines := st.hostLines()
	if len(lines) != 1 || lines[0] != want {
		t.Fatalf("host status = %q, want [%q]", lines, want)
	}
	if qr, badges, approves := hs.counts(); qr+badges+approves != 0 {
		t.Fatalf("stop called the host sink: qr=%d badges=%d approve=%d", qr, badges, approves)
	}
}

func TestDeskRefreshHostBadgesLiveRuntimeUnreachableGatewayReportsFailure(t *testing.T) {
	t810GapIsolate(t)
	rt := t810GapLiveRuntime()
	t810GapSwapRuntime(t, rt)
	t.Cleanup(func() { rt.Close() })

	st := &t810GapSink{}
	deskRefreshHostBadges(st)

	t810GapWaitFor(t, "badge refresh failure status", func() bool {
		for _, line := range st.hostLines() {
			if strings.HasPrefix(line, "Host badge refresh failed: ") {
				return true
			}
		}
		return false
	})

	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.desktop) != 0 {
		t.Fatalf("badge refresh wrote desktop status %q; it must use SetHostStatus only", st.desktop)
	}
}
