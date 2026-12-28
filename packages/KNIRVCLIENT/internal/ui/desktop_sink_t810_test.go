package ui

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	cm "knirv-installer/internal/clientmode"
	knirvhost "knirv-installer/internal/host"
)

// T-810 (T-748c) test patch by t2v. Covers the statusSink/hostSink split:
// failure paths of the desk* actions write only through the sinks, the
// interface method sets stay at the briefed size, and CLIStateText reads PATH.

// nopRuntime stands in for the installer runtime where the test path never
// reaches a runtime call (entitlement checks return first).
type nopRuntime struct{ Runtime }

type fakeStatusSink struct {
	desktop     []string
	modelBridge []string
	host        []string
}

func (f *fakeStatusSink) SetDesktopStatus(text string) { f.desktop = append(f.desktop, text) }
func (f *fakeStatusSink) SetModelBridgeStatus(text string) {
	f.modelBridge = append(f.modelBridge, text)
}
func (f *fakeStatusSink) SetHostStatus(text string) { f.host = append(f.host, text) }
func (f *fakeStatusSink) RefreshHostBadges()        {}

type fakeHostSink struct {
	qrCalls      int
	badgeCalls   int
	approveCalls int
}

func (f *fakeHostSink) ShowHostQR(png []byte, status string) { f.qrCalls++ }
func (f *fakeHostSink) ShowHostBadges(badges []DVEBadge)     { f.badgeCalls++ }
func (f *fakeHostSink) ApproveHostAction(ctx context.Context, capability, detail string) bool {
	f.approveCalls++
	return false
}

var (
	_ statusSink = (*fakeStatusSink)(nil)
	_ hostSink   = (*fakeHostSink)(nil)
)

// isolateDesktopEnv empties PATH (no knirv CLI) and points HOME and the config
// dirs at fresh temp dirs (no Controller session file).
func isolateDesktopEnv(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
}

// writeFakeKNIRVCLI puts an executable named knirv in a fresh dir and returns the dir.
func writeFakeKNIRVCLI(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "knirv"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake knirv: %v", err)
	}
	return dir
}

func TestStatusSinkMethodSetsStayBriefed(t *testing.T) {
	// The brief fixes statusSink at four methods. A silent widening must fail here.
	if n := reflect.TypeOf((*statusSink)(nil)).Elem().NumMethod(); n != 4 {
		t.Fatalf("statusSink has %d methods, brief requires 4", n)
	}
	if n := reflect.TypeOf((*hostSink)(nil)).Elem().NumMethod(); n != 3 {
		t.Fatalf("hostSink has %d methods, ruling OQ-1117 requires 3", n)
	}
}

func TestDeskOpenCLIWithoutCLIReportsAndDoesNotOpen(t *testing.T) {
	isolateDesktopEnv(t)
	st := &fakeStatusSink{}
	deskOpenCLI(st)
	want := []string{"Install the KNIRV CLI before opening it."}
	if !reflect.DeepEqual(st.desktop, want) {
		t.Fatalf("desktop status = %q, want %q", st.desktop, want)
	}
}

func TestDeskStartCLISupervisorPairingFailurePaths(t *testing.T) {
	t.Run("no CLI on PATH", func(t *testing.T) {
		isolateDesktopEnv(t)
		st := &fakeStatusSink{}
		deskStartCLISupervisorPairing(st)
		want := []string{"Install the KNIRV CLI before pairing a controller."}
		if !reflect.DeepEqual(st.desktop, want) {
			t.Fatalf("desktop status = %q, want %q", st.desktop, want)
		}
	})
	t.Run("CLI present, no Controller session", func(t *testing.T) {
		isolateDesktopEnv(t)
		t.Setenv("PATH", writeFakeKNIRVCLI(t))
		st := &fakeStatusSink{}
		deskStartCLISupervisorPairing(st)
		want := []string{"Connect this desktop to KNIRV Controller by QR before pairing the CLI."}
		if !reflect.DeepEqual(st.desktop, want) {
			t.Fatalf("desktop status = %q, want %q", st.desktop, want)
		}
	})
}

func TestDeskPairControllerWithHostNeedsSessionAndNeverShowsQR(t *testing.T) {
	isolateDesktopEnv(t)
	st := &fakeStatusSink{}
	hs := &fakeHostSink{}
	deskPairControllerWithHost(st, hs)
	want := []string{"Connect this desktop to KNIRV Controller by QR before pairing host access."}
	if !reflect.DeepEqual(st.host, want) {
		t.Fatalf("host status = %q, want %q", st.host, want)
	}
	if len(st.desktop) != 0 {
		t.Fatalf("host pairing wrote desktop status %q; it must use SetHostStatus only", st.desktop)
	}
	if hs.qrCalls != 0 || hs.badgeCalls != 0 || hs.approveCalls != 0 {
		t.Fatalf("host sink called without a session: qr=%d badges=%d approve=%d",
			hs.qrCalls, hs.badgeCalls, hs.approveCalls)
	}
}

func TestDeskRefreshHostBadgesWithoutRuntimeReportsOnHostStatus(t *testing.T) {
	knirvhost.ActiveRuntime.Lock()
	prev := knirvhost.ActiveRuntime.Runtime
	knirvhost.ActiveRuntime.Runtime = nil
	knirvhost.ActiveRuntime.Unlock()
	t.Cleanup(func() {
		knirvhost.ActiveRuntime.Lock()
		knirvhost.ActiveRuntime.Runtime = prev
		knirvhost.ActiveRuntime.Unlock()
	})

	st := &fakeStatusSink{}
	deskRefreshHostBadges(st)
	want := []string{"Pair Controller with Host before refreshing host badges."}
	if !reflect.DeepEqual(st.host, want) {
		t.Fatalf("host status = %q, want %q", st.host, want)
	}
}

func TestDeskStopHostControlWithoutRuntimeIsIdempotent(t *testing.T) {
	knirvhost.ActiveRuntime.Lock()
	prev := knirvhost.ActiveRuntime.Runtime
	knirvhost.ActiveRuntime.Runtime = nil
	knirvhost.ActiveRuntime.Unlock()
	t.Cleanup(func() {
		knirvhost.ActiveRuntime.Lock()
		knirvhost.ActiveRuntime.Runtime = prev
		knirvhost.ActiveRuntime.Unlock()
	})

	st := &fakeStatusSink{}
	deskStopHostControl(st)
	deskStopHostControl(st)
	want := "Host control stopped and the OS DVE was deregistered."
	if len(st.host) != 2 || st.host[0] != want || st.host[1] != want {
		t.Fatalf("host status = %q, want two of %q", st.host, want)
	}
	knirvhost.ActiveRuntime.Lock()
	defer knirvhost.ActiveRuntime.Unlock()
	if knirvhost.ActiveRuntime.Runtime != nil {
		t.Fatalf("runtime should stay nil after stop")
	}
}

func TestDeskServerActionsRequireEntitlementThroughSink(t *testing.T) {
	prev := cm.CurrentEntitlement()
	cm.SetCurrentEntitlement(cm.Entitlement{})
	t.Cleanup(func() { cm.SetCurrentEntitlement(prev) })

	t.Run("frontend", func(t *testing.T) {
		st := &fakeStatusSink{}
		deskOpenServerFrontend(st, nopRuntime{})
		want := []string{"Controller entitlement has not been verified yet."}
		if !reflect.DeepEqual(st.desktop, want) {
			t.Fatalf("desktop status = %q, want %q", st.desktop, want)
		}
	})
	t.Run("installer", func(t *testing.T) {
		st := &fakeStatusSink{}
		deskOpenServerInstaller(st)
		want := []string{cm.ServerInstallEntitlementMessage()}
		if !reflect.DeepEqual(st.desktop, want) {
			t.Fatalf("desktop status = %q, want %q", st.desktop, want)
		}
	})
}

func TestCLIStateTextFollowsPATH(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		if got := CLIStateText(); got != "CLI not installed" {
			t.Fatalf("CLIStateText() = %q, want %q", got, "CLI not installed")
		}
	})
	t.Run("present", func(t *testing.T) {
		dir := writeFakeKNIRVCLI(t)
		t.Setenv("PATH", dir)
		want := "CLI ready: " + filepath.Join(dir, "knirv")
		if got := CLIStateText(); got != want {
			t.Fatalf("CLIStateText() = %q, want %q", got, want)
		}
	})
}
