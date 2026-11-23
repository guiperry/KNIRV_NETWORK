package safego

import (
	"bytes"
	"log"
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

// captureLog points the standard logger (used by internal/log) at a buffer for
// the duration of the test.
func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	sink := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(sink)
	t.Cleanup(func() { log.SetOutput(prev) })
	return sink
}

// waitFor polls until cond is true or the timeout expires.
func waitFor(cond func() bool, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

// secretBox stands in for a panic value that carries sensitive data.
type secretBox struct{ Key string }

func TestGoRunsFnOnce(t *testing.T) {
	done := make(chan int, 4)
	Go("unit.once", func() { done <- 1 })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Go did not run fn")
	}
	select {
	case <-done:
		t.Fatal("fn ran more than once")
	case <-time.After(20 * time.Millisecond):
	}
}

// A panic inside Go must not kill the test binary (an unrecovered panic in a
// goroutine terminates the process, so reaching the assertions proves
// containment), and the log must name the goroutine that panicked.
func TestGoRecoversPanicAndNamesGoroutine(t *testing.T) {
	sink := captureLog(t)
	Go("unit.panicking", func() { panic("boom") })
	if !waitFor(func() bool { return strings.Contains(sink.String(), `"unit.panicking" panic recovered`) }, 5*time.Second) {
		t.Fatalf("expected recovered-panic log naming the goroutine, got: %q", sink.String())
	}
	if !strings.Contains(sink.String(), "boom") {
		t.Fatalf("expected panic message in log, got: %q", sink.String())
	}
}

// Recover, deferred directly by a goroutine, swallows the panic and lets the
// goroutine return normally. The code after the panicking call is skipped.
func TestRecoverDeferredSwallowsPanic(t *testing.T) {
	sink := captureLog(t)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		defer Recover("unit.deferred")
		panic("inner")
	}()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("goroutine with deferred Recover did not return")
	}
	if !strings.Contains(sink.String(), `"unit.deferred" panic recovered: "inner"`) {
		t.Fatalf("expected log line for deferred recover, got: %q", sink.String())
	}
}

// Recover with no panic is a no-op: nothing is logged.
func TestRecoverWithoutPanicLogsNothing(t *testing.T) {
	sink := captureLog(t)
	func() {
		defer Recover("unit.clean")
	}()
	if got := sink.String(); got != "" {
		t.Fatalf("expected no log output without a panic, got: %q", got)
	}
}

// Non-string, non-error panic values are logged by type only, so a struct that
// carries a key or token never reaches the log.
func TestPanicStructValueIsNotLogged(t *testing.T) {
	sink := captureLog(t)
	Go("unit.secret", func() { panic(secretBox{Key: "hunter2-SECRET"}) })
	if !waitFor(func() bool { return strings.Contains(sink.String(), "panic recovered") }, 5*time.Second) {
		t.Fatalf("panic was not logged: %q", sink.String())
	}
	if strings.Contains(sink.String(), "hunter2") {
		t.Fatalf("panic value leaked into the log: %q", sink.String())
	}
	if !strings.Contains(sink.String(), "secretBox") {
		t.Fatalf("expected the type name in the log, got: %q", sink.String())
	}
}

// Long string panic values are truncated so peer-supplied data cannot flood the log.
func TestPanicStringValueIsTruncated(t *testing.T) {
	sink := captureLog(t)
	long := strings.Repeat("A", 10000)
	Go("unit.long", func() { panic(long) })
	if !waitFor(func() bool { return strings.Contains(sink.String(), "panic recovered") }, 5*time.Second) {
		t.Fatalf("panic was not logged")
	}
	out := sink.String()
	if strings.Contains(out, strings.Repeat("A", maxPanicValueBytes+1)) {
		t.Fatalf("panic value was not truncated (%d bytes logged)", len(out))
	}
	if !strings.Contains(out, "(truncated)") {
		t.Fatalf("expected truncation marker, got: %q", out)
	}
}

// A goroutine that panics after the process has done work elsewhere does not
// block later work: the next Go call still runs.
func TestGoContinuesAfterRecoveredPanic(t *testing.T) {
	captureLog(t)
	Go("unit.first", func() { panic("first") })
	done := make(chan struct{})
	Go("unit.second", func() { close(done) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("later Go work did not run after a recovered panic")
	}
}

// Go must return before fn finishes: fn blocks until the test releases it, so a
// synchronous Go would never return and the test fails by timeout.
func TestGoReturnsBeforeFnFinishes(t *testing.T) {
	captureLog(t)
	release := make(chan struct{})
	defer close(release)
	returned := make(chan struct{})
	go func() {
		Go("unit.blocking", func() { <-release })
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("safego.Go did not return while fn was still blocked")
	}
}

// typedNilError is an error whose Error method dereferences its receiver, so a
// nil *typedNilError panics when printed.
type typedNilError struct{ msg string }

func (e *typedNilError) Error() string { return e.msg }

// A panic value whose Error method panics must not re-panic inside Recover. The
// goroutine should recover and log the value by type name.
func TestDescribeSurvivesPanickingError(t *testing.T) {
	var nilErr *typedNilError
	if got := Describe(nilErr); got != "<*safego.typedNilError>" {
		t.Fatalf("Describe(typed nil error) = %q, want type name fallback", got)
	}
	sink := captureLog(t)
	Go("unit.nilerr", func() { panic(nilErr) })
	if !waitFor(func() bool { return strings.Contains(sink.String(), "panic recovered") }, 5*time.Second) {
		t.Fatalf("panic was not logged: %q", sink.String())
	}
	if !strings.Contains(sink.String(), "<*safego.typedNilError>") {
		t.Fatalf("expected type-name fallback in log, got: %q", sink.String())
	}
}

// Newlines in a string panic value are escaped, so peer data cannot forge extra
// log lines.
func TestDescribeEscapesNewlines(t *testing.T) {
	got := Describe("line one\nforged [ERROR] line")
	if strings.Contains(got, "\n") {
		t.Fatalf("Describe kept a raw newline: %q", got)
	}
	if got != `"line one\nforged [ERROR] line"` {
		t.Fatalf("Describe = %q, want quoted and escaped", got)
	}
}

func deepPanic(n int) {
	if n == 0 {
		panic("deep")
	}
	deepPanic(n - 1)
}

// The stack logged for a recovered panic is bounded, so a deep stack cannot flood
// the log, and the stack is still present for diagnosis.
func TestRecoverLogsBoundedStack(t *testing.T) {
	sink := captureLog(t)
	Go("unit.deepstack", func() { deepPanic(500) })
	if !waitFor(func() bool { return strings.Contains(sink.String(), "(stack truncated)") }, 5*time.Second) {
		t.Fatalf("expected a truncated stack in the log, got %d bytes", len(sink.String()))
	}
	out := sink.String()
	idx := strings.Index(out, "stack (bounded")
	if idx < 0 {
		t.Fatalf("no stack section in log: %q", out)
	}
	body := out[idx:]
	if len(body) > maxPanicStackBytes+512 {
		t.Fatalf("stack section is %d bytes, want <= %d", len(body), maxPanicStackBytes+512)
	}
	if !strings.Contains(body, "deepPanic") {
		t.Fatalf("expected the panicking frame in the stack, got: %q", body[:200])
	}
}
