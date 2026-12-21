package services

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// helperEnv selects the behaviour of the child process. The child is this test
// binary re-run with -test.run=TestHelperProcess.
const helperEnv = "KNIRV_SVC_HELPER"

// TestHelperProcess is not a real test. It is the child body used by the
// manager tests and does nothing unless helperEnv is set.
func TestHelperProcess(t *testing.T) {
	mode := os.Getenv(helperEnv)
	if mode == "" {
		return
	}
	switch mode {
	case "sleep":
		fmt.Println("ready")
		time.Sleep(time.Minute)
		os.Exit(0)
	case "crash":
		fmt.Println("boom")
		os.Exit(3)
	case "exit0":
		fmt.Println("done")
		os.Exit(0)
	}
	os.Exit(0)
}

func helperService(name, mode string, restart RestartPolicy) Service {
	return Service{
		Name:    name,
		Command: os.Args[0],
		Args:    []string{"-test.run=^TestHelperProcess$"},
		Env:     []string{helperEnv + "=" + mode},
		Restart: restart,
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestStartStopLeavesNoChild(t *testing.T) {
	m := NewManager()
	if err := m.Register(helperService("sleepy", "sleep", RestartPolicy{})); err != nil {
		t.Fatal(err)
	}
	if err := m.Start("sleepy"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitFor(t, "running with a pid", func() bool {
		st, _ := m.Status("sleepy")
		return st.State == StateRunning && st.PID > 0
	})
	waitFor(t, "child output", func() bool {
		lines, _ := m.Logs("sleepy", 0)
		return len(lines) > 0 && strings.Contains(strings.Join(lines, "\n"), "ready")
	})

	if err := m.Stop("sleepy"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	st, err := m.Status("sleepy")
	if err != nil {
		t.Fatal(err)
	}
	if st.State != StateStopped || st.PID != 0 {
		t.Fatalf("after Stop: state=%s pid=%d, want stopped and pid 0", st.State, st.PID)
	}
}

func TestStartTwiceIsRefused(t *testing.T) {
	m := NewManager()
	if err := m.Register(helperService("sleepy", "sleep", RestartPolicy{})); err != nil {
		t.Fatal(err)
	}
	if err := m.Start("sleepy"); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Stop("sleepy") }()
	if err := m.Start("sleepy"); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second Start error = %v, want ErrAlreadyRunning", err)
	}
}

// TestConcurrentStartSpawnsOneChild is the regression test for the Start race:
// simultaneous Start calls must yield exactly one child. The other calls get
// ErrAlreadyRunning, and Stop must leave no child behind.
func TestConcurrentStartSpawnsOneChild(t *testing.T) {
	m := NewManager()
	if err := m.Register(helperService("racy", "sleep", RestartPolicy{})); err != nil {
		t.Fatal(err)
	}
	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- m.Start("racy")
		}()
	}
	wg.Wait()
	close(errs)

	started, refused := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			started++
		case errors.Is(err, ErrAlreadyRunning):
			refused++
		default:
			t.Fatalf("unexpected Start error: %v", err)
		}
	}
	if started != 1 || refused != callers-1 {
		t.Fatalf("started=%d refused=%d, want 1 and %d", started, refused, callers-1)
	}
	if err := m.Stop("racy"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	st, _ := m.Status("racy")
	if st.State != StateStopped || st.PID != 0 {
		t.Fatalf("after Stop: state=%s pid=%d, want stopped and pid 0", st.State, st.PID)
	}
}

func TestStopDuringStartLeavesNoChild(t *testing.T) {
	m := NewManager()
	if err := m.Register(helperService("quick", "sleep", RestartPolicy{})); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = m.Start("quick")
	}()
	_ = m.Stop("quick") // may be ErrNotRunning if Start has not begun yet
	wg.Wait()
	// Start may have raced ahead of Stop. Stop once more so the end state is
	// deterministic, then check that no child remains.
	_ = m.Stop("quick")
	st, _ := m.Status("quick")
	if st.State != StateStopped || st.PID != 0 {
		t.Fatalf("after Stop: state=%s pid=%d, want stopped and pid 0", st.State, st.PID)
	}
}

// A clean exit 0 ends the service: it is not a crash, so it is not restarted
// and does not count toward MaxRestarts.
func TestCleanExitDoesNotRestart(t *testing.T) {
	m := NewManager()
	policy := RestartPolicy{MaxRestarts: 3, BackoffMin: 5 * time.Millisecond, BackoffMax: 10 * time.Millisecond}
	if err := m.Register(helperService("finisher", "exit0", policy)); err != nil {
		t.Fatal(err)
	}
	if err := m.Start("finisher"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "state stopped after clean exit", func() bool {
		st, _ := m.Status("finisher")
		return st.State == StateStopped
	})
	st, _ := m.Status("finisher")
	if st.Restarts != 0 || st.PID != 0 {
		t.Fatalf("Restarts=%d PID=%d, want 0 and 0", st.Restarts, st.PID)
	}
}

func TestCrashRestartsThenFails(t *testing.T) {
	m := NewManager()
	policy := RestartPolicy{MaxRestarts: 2, BackoffMin: 5 * time.Millisecond, BackoffMax: 10 * time.Millisecond}
	if err := m.Register(helperService("crashy", "crash", policy)); err != nil {
		t.Fatal(err)
	}
	if err := m.Start("crashy"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "state failed after max restarts", func() bool {
		st, _ := m.Status("crashy")
		return st.State == StateFailed
	})
	st, _ := m.Status("crashy")
	if st.Restarts != 2 {
		t.Fatalf("Restarts = %d, want 2", st.Restarts)
	}
	if st.LastError == "" {
		t.Fatal("LastError empty after crash")
	}
}

func TestStopDuringBackoffStops(t *testing.T) {
	m := NewManager()
	policy := RestartPolicy{MaxRestarts: 5, BackoffMin: time.Hour, BackoffMax: time.Hour}
	if err := m.Register(helperService("waiting", "crash", policy)); err != nil {
		t.Fatal(err)
	}
	if err := m.Start("waiting"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "backoff state", func() bool {
		st, _ := m.Status("waiting")
		return st.State == StateBackoff
	})
	start := time.Now()
	if err := m.Stop("waiting"); err != nil {
		t.Fatalf("Stop during backoff: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Stop during backoff took %v", elapsed)
	}
	st, _ := m.Status("waiting")
	if st.State != StateStopped {
		t.Fatalf("state after Stop = %s, want stopped", st.State)
	}
}

func TestStopWhenNotRunning(t *testing.T) {
	m := NewManager()
	if err := m.Register(helperService("idle", "sleep", RestartPolicy{})); err != nil {
		t.Fatal(err)
	}
	if err := m.Stop("idle"); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("Stop on stopped service = %v, want ErrNotRunning", err)
	}
}

func TestUnknownServiceAndDuplicateRegister(t *testing.T) {
	m := NewManager()
	if err := m.Start("nope"); !errors.Is(err, ErrUnknownService) {
		t.Fatalf("Start unknown = %v, want ErrUnknownService", err)
	}
	if err := m.Register(helperService("dup", "sleep", RestartPolicy{})); err != nil {
		t.Fatal(err)
	}
	if err := m.Register(helperService("dup", "sleep", RestartPolicy{})); err == nil {
		t.Fatal("duplicate Register succeeded")
	}
}

func TestListIsSortedByName(t *testing.T) {
	m := NewManager()
	for _, n := range []string{"c", "a", "b"} {
		if err := m.Register(helperService(n, "sleep", RestartPolicy{})); err != nil {
			t.Fatal(err)
		}
	}
	list := m.List()
	got := make([]string, 0, len(list))
	for _, st := range list {
		got = append(got, st.Name)
	}
	if strings.Join(got, ",") != "a,b,c" {
		t.Fatalf("List order = %v", got)
	}
}
