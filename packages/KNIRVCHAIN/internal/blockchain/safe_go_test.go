package blockchain

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a log sink safe for concurrent writes and reads.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// waitForLog polls sink until it contains want or the timeout expires.
func waitForLog(sink *syncBuffer, want string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(sink.String(), want) {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return strings.Contains(sink.String(), want)
}

// captureLog redirects the standard logger (used by agentlog) into a buffer for
// the duration of the test.
func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	sink := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(sink)
	t.Cleanup(func() { log.SetOutput(prev) })
	return sink
}

const recoveredMarker = "panic recovered"

func TestSafeGoRunsFnOnce(t *testing.T) {
	done := make(chan int, 4)
	safeGo("unit.once", func() { done <- 1 })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("safeGo did not run fn")
	}
	select {
	case <-done:
		t.Fatal("fn ran more than once")
	case <-time.After(20 * time.Millisecond):
	}
}

// A panic inside a safeGo goroutine must not kill the test binary, and the log
// must name the goroutine that panicked.
func TestSafeGoRecoversPanicAndLogsName(t *testing.T) {
	sink := captureLog(t)
	safeGo("unit.panicking", func() { panic("boom") })
	if !waitForLog(sink, `"unit.panicking" `+recoveredMarker, 5*time.Second) {
		t.Fatalf("expected recovered-panic log naming the goroutine, got: %q", sink.String())
	}
	if !strings.Contains(sink.String(), "boom") {
		t.Fatalf("expected panic value in log, got: %q", sink.String())
	}
}

const safeGoChildEnv = "KNIRV_SAFEGO_CHILD"

// TestSafeGoChildHandleChainReorg is only executed as a subprocess by
// TestHandleChainReorganizationPanicSurvives. It drives HandleChainReorganization
// into a real panic: a nil *Block in orphanedBlocks makes the goroutine's error
// path dereference b.BlockNumber. If the panic is not recovered the child process
// exits non-zero and the parent test fails.
func TestSafeGoChildHandleChainReorg(t *testing.T) {
	if os.Getenv(safeGoChildEnv) != "1" {
		t.Skip("subprocess helper; run via TestHandleChainReorganizationPanicSurvives")
	}
	sink := &syncBuffer{}
	log.SetOutput(io.MultiWriter(os.Stderr, sink))

	bc := &BlockchainStruct{ChromemSync: &ChromemManager{}}
	if err := bc.HandleChainReorganization([]*Block{nil}, nil); err != nil {
		t.Fatalf("HandleChainReorganization returned error: %v", err)
	}
	if !waitForLog(sink, `"HandleChainReorganization.OnBlockOrphaned" `+recoveredMarker, 5*time.Second) {
		t.Fatalf("panic was not recovered and logged; log: %q", sink.String())
	}

	// The chain must stay usable: the lock is free and later reorg work still runs.
	locked := make(chan struct{})
	go func() {
		bc.Lock()
		bc.Unlock()
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(5 * time.Second):
		t.Fatal("blockchain lock is held after the recovered panic")
	}
	if err := bc.HandleChainReorganization([]*Block{{BlockNumber: 42}}, nil); err != nil {
		t.Fatalf("second HandleChainReorganization returned error: %v", err)
	}
	if !waitForLog(sink, "[ChromemManager] Block 42 orphaned", 5*time.Second) {
		t.Fatalf("follow-up reorg work did not run; log: %q", sink.String())
	}
}

func TestHandleChainReorganizationPanicSurvives(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestSafeGoChildHandleChainReorg$", "-test.v")
	cmd.Env = append(os.Environ(), safeGoChildEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child process died (panic not contained): %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"HandleChainReorganization.OnBlockOrphaned" `+recoveredMarker) {
		t.Fatalf("child did not log the recovered panic by name:\n%s", out)
	}
	if !strings.Contains(string(out), "--- PASS: TestSafeGoChildHandleChainReorg") {
		t.Fatalf("child helper did not pass:\n%s", out)
	}
}

// safeGo must return to its caller while fn is still running. A wrapper that
// runs fn inline would keep the caller blocked until fn finished. The call runs
// in its own goroutine so that such a wrapper fails this test instead of hanging it.
func TestSafeGoReturnsBeforeFnFinishes(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFn := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseFn)

	fnDone := make(chan struct{})
	returned := make(chan struct{})
	go func() {
		safeGo("unit.blocking", func() {
			<-release
			close(fnDone)
		})
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("safeGo did not return while fn was still blocked")
	}

	releaseFn()
	select {
	case <-fnDone:
	case <-time.After(5 * time.Second):
		t.Fatal("fn did not finish after release")
	}
}

// Every orphaned block gets its own notification. The notification goroutines
// capture the loop variable, so each must log its own block number. A closure
// that reads orphanedBlocks[0] logs the first block more than once and never logs
// the others.
func TestHandleChainReorganizationNotifiesEachOrphanedBlock(t *testing.T) {
	sink := captureLog(t)
	bc := &BlockchainStruct{ChromemSync: &ChromemManager{}}
	nums := []uint64{101, 102, 103}
	orphans := make([]*Block, 0, len(nums))
	for _, n := range nums {
		orphans = append(orphans, &Block{BlockNumber: n})
	}
	if err := bc.HandleChainReorganization(orphans, nil); err != nil {
		t.Fatalf("HandleChainReorganization returned error: %v", err)
	}
	for _, n := range nums {
		want := fmt.Sprintf("[ChromemManager] Block %d orphaned", n)
		if !waitForLog(sink, want, 5*time.Second) {
			t.Fatalf("missing notification for orphaned block %d; log: %q", n, sink.String())
		}
	}
	got := sink.String()
	for _, n := range nums {
		want := fmt.Sprintf("[ChromemManager] Block %d orphaned", n)
		if c := strings.Count(got, want); c != 1 {
			t.Fatalf("expected exactly one %q, got %d; log: %q", want, c, got)
		}
	}
}

const safeGoCanonChildEnv = "KNIRV_SAFEGO_CANON_CHILD"

// TestSafeGoChildCanonicalReorg is only executed as a subprocess by
// TestHandleChainReorganizationCanonicalPanicSurvives. A nil *Block in
// newCanonicalBlocks makes ChromemManager.OnNewBlockConfirmed return an error, and
// the notification's error log then dereferences the nil block. If that panic is
// not recovered the child exits non-zero and the parent test fails.
func TestSafeGoChildCanonicalReorg(t *testing.T) {
	if os.Getenv(safeGoCanonChildEnv) != "1" {
		t.Skip("subprocess helper; run via TestHandleChainReorganizationCanonicalPanicSurvives")
	}
	sink := &syncBuffer{}
	log.SetOutput(io.MultiWriter(os.Stderr, sink))

	bc := &BlockchainStruct{ChromemSync: &ChromemManager{}}
	if err := bc.HandleChainReorganization(nil, []*Block{nil}); err != nil {
		t.Fatalf("HandleChainReorganization returned error: %v", err)
	}
	if !waitForLog(sink, `"HandleChainReorganization.OnNewBlockConfirmed" `+recoveredMarker, 5*time.Second) {
		t.Fatalf("canonical panic was not recovered and logged; log: %q", sink.String())
	}

	// The chain must stay usable: the lock is free and later canonical work still runs.
	locked := make(chan struct{})
	go func() {
		bc.Lock()
		bc.Unlock()
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(5 * time.Second):
		t.Fatal("blockchain lock is held after the recovered canonical panic")
	}
	if err := bc.HandleChainReorganization(nil, []*Block{{BlockNumber: 77}}); err != nil {
		t.Fatalf("second HandleChainReorganization returned error: %v", err)
	}
	if !waitForLog(sink, "[ChromemManager] Block 77 confirmed", 5*time.Second) {
		t.Fatalf("follow-up canonical work did not run; log: %q", sink.String())
	}
}

func TestHandleChainReorganizationCanonicalPanicSurvives(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestSafeGoChildCanonicalReorg$", "-test.v")
	cmd.Env = append(os.Environ(), safeGoCanonChildEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child process died (canonical panic not contained): %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"HandleChainReorganization.OnNewBlockConfirmed" `+recoveredMarker) {
		t.Fatalf("child did not log the recovered canonical panic by name:\n%s", out)
	}
	if !strings.Contains(string(out), "--- PASS: TestSafeGoChildCanonicalReorg") {
		t.Fatalf("child helper did not pass:\n%s", out)
	}
}
