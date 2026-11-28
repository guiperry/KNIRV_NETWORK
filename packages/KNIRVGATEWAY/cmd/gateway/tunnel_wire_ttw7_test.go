package main

// TTW7 tests: meta-tests for the TTW6 stdio capture (the restore must run on
// every exit path) and control checks for the canary forms (the detector must
// catch a leak in the URL and raw base64 forms, which the TTW6 canaries cannot
// tell apart). Like TTW6, none of these may call t.Parallel: the capture swaps
// global state.

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"runtime"
	"strings"
	"testing"
)

// ttw7RestoreErr returns "" when os.Stderr, os.Stdout and the stdlib logger hold
// the values they held before a capture, and that os.Stderr still accepts
// writes. Otherwise it returns a description of the first failed check. It takes
// no *testing.T, so the self-test can feed it a state that must fail.
func ttw7RestoreErr(where string, prevErr, prevStdout *os.File, prevLog io.Writer) string {
	if os.Stderr != prevErr {
		return fmt.Sprintf("%s: os.Stderr was not restored", where)
	}
	if os.Stdout != prevStdout {
		return fmt.Sprintf("%s: os.Stdout was not restored", where)
	}
	if log.Writer() != prevLog {
		return fmt.Sprintf("%s: stdlib log writer was not restored", where)
	}
	if _, err := fmt.Fprintln(os.Stderr, "ttw7 write after capture: "+where); err != nil {
		return fmt.Sprintf("%s: write to restored os.Stderr failed: %v", where, err)
	}
	return ""
}

// ttw7AssertRestored fails the test with the first failed ttw7RestoreErr check.
func ttw7AssertRestored(t *testing.T, where string, prevErr, prevStdout *os.File, prevLog io.Writer) {
	t.Helper()
	if msg := ttw7RestoreErr(where, prevErr, prevStdout, prevLog); msg != "" {
		t.Fatal(msg)
	}
}

// TestTTW7RestoreHelperSelfTest proves the restore check itself can fail. A
// correct state must pass, and each deliberately wrong state (a swapped
// os.Stderr, os.Stdout or log writer) must be reported. Without this, a helper
// that returns "" unconditionally would make the three restore tests vacuous.
func TestTTW7RestoreHelperSelfTest(t *testing.T) {
	prevErr, prevStdout, prevLog := os.Stderr, os.Stdout, log.Writer()
	if msg := ttw7RestoreErr("control", prevErr, prevStdout, prevLog); msg != "" {
		t.Fatalf("correct state reported as not restored: %s", msg)
	}
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer devnull.Close()
	cases := []struct {
		name string
		swap func()
	}{
		{"os.Stderr swapped", func() { os.Stderr = devnull }},
		{"os.Stdout swapped", func() { os.Stdout = devnull }},
		{"log writer swapped", func() { log.SetOutput(io.Discard) }},
	}
	for _, c := range cases {
		c.swap()
		msg := ttw7RestoreErr(c.name, prevErr, prevStdout, prevLog)
		os.Stderr, os.Stdout = prevErr, prevStdout
		log.SetOutput(prevLog)
		if msg == "" {
			t.Fatalf("%s: helper accepted a state that was not restored", c.name)
		}
	}
}

// TestTTW7RestoreHelperReportsClosedStderr proves the helper's write check is
// live: when os.Stderr and the saved value are both a closed pipe end, the write
// fails and the helper must report it. A mutant that sends the write check to
// io.Discard passes every other check, so this case is what kills it.
func TestTTW7RestoreHelperReportsClosedStderr(t *testing.T) {
	prevErr, prevStdout, prevLog := os.Stderr, os.Stdout, log.Writer()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	r.Close()
	w.Close()
	defer func() { os.Stderr = prevErr }()
	os.Stderr = w
	if msg := ttw7RestoreErr("closed-stderr", w, prevStdout, prevLog); msg == "" {
		t.Fatal("ttw7RestoreErr accepted a closed os.Stderr: the write check is not exercised")
	}
}

// TestTTW7StdioRestoredOnNormalPath is the control: the capture sees a stdlib
// line, and the streams are the same values afterwards.
func TestTTW7StdioRestoredOnNormalPath(t *testing.T) {
	prevErr, prevStdout, prevLog := os.Stderr, os.Stdout, log.Writer()
	out := ttw6CaptureStdio(t, func() { log.Print("ttw7-normal-path") })
	if !strings.Contains(out, "ttw7-normal-path") {
		t.Fatalf("capture missed the stdlib line: %q", out)
	}
	ttw7AssertRestored(t, "normal path", prevErr, prevStdout, prevLog)
}

// TestTTW7StdioRestoredOnPanicPath runs the capture with a panicking body and
// recovers outside it, so the deferred restore is what must put the streams back.
func TestTTW7StdioRestoredOnPanicPath(t *testing.T) {
	prevErr, prevStdout, prevLog := os.Stderr, os.Stdout, log.Writer()
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the capture body did not panic, so the panic path was not exercised")
			}
		}()
		ttw6CaptureStdio(t, func() { panic("ttw7-panic-path") })
	}()
	ttw7AssertRestored(t, "panic path", prevErr, prevStdout, prevLog)
}

// TestTTW7StdioRestoredOnFatalPath runs the capture with a body that calls
// runtime.Goexit, which is what t.Fatal does, on a helper goroutine so the parent
// test is not failed.
func TestTTW7StdioRestoredOnFatalPath(t *testing.T) {
	prevErr, prevStdout, prevLog := os.Stderr, os.Stdout, log.Writer()
	// reached is set just before Goexit, and afterGoexit must stay false: if the
	// body ever returned normally (Goexit removed), afterGoexit would be set.
	var reached, afterGoexit bool
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		ttw6CaptureStdio(t, func() {
			reached = true
			runtime.Goexit()
			afterGoexit = true
		})
	}()
	<-exited
	if !reached {
		t.Fatal("the capture body did not run, so the Goexit path was not exercised")
	}
	if afterGoexit {
		t.Fatal("code after runtime.Goexit ran: the body returned normally, so Goexit did not happen")
	}
	ttw7AssertRestored(t, "goexit (t.Fatal) path", prevErr, prevStdout, prevLog)
}

// ttw7OpenFDs counts this process's open file descriptors via /proc/self/fd.
func ttw7OpenFDs(t *testing.T) int {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatalf("read /proc/self/fd: %v", err)
	}
	return len(ents)
}

// TestTTW7GoexitCaptureDoesNotLeakFDs runs the capture on the Goexit path many
// times and checks the open fd count does not grow. Before the reader closed its
// pipe end, each such call leaked one read fd. Linux only: fd counting relies on
// /proc.
func TestTTW7GoexitCaptureDoesNotLeakFDs(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fd counting uses /proc/self/fd, which is linux only")
	}
	goexitCapture := func() {
		exited := make(chan struct{})
		go func() {
			defer close(exited)
			ttw6CaptureStdio(t, func() { runtime.Goexit() })
		}()
		<-exited
	}
	// Warm-up: the first pipes make the runtime create its poller fds (netpoll,
	// wakeup), once. Those are not leaks, so they are counted before the loop.
	for i := 0; i < 3; i++ {
		goexitCapture()
	}
	before := ttw7OpenFDs(t)
	const n = 20
	for i := 0; i < n; i++ {
		goexitCapture()
	}
	after := ttw7OpenFDs(t)
	// A leak is one fd per call, so it grows by n (20). Observed growth is 0 in
	// 210 of 210 runs; a runtime fd created lazily after warm-up adds at most
	// one. Tolerate 2: a one-fd-per-call leak is caught, and a tolerance of n
	// would let exactly that leak through.
	if grew := after - before; grew > 2 {
		t.Fatalf("open fds grew from %d to %d over %d Goexit-path captures (one per call is a leak)", before, after, n)
	}
}

// ttw7ControlForms returns every form of the control canary, computed directly
// from the encoders (not from ttw6Forms, so a dropped form in ttw6Forms shows up).
func ttw7ControlForms() map[string]string {
	b := []byte(ttw7ControlCanary)
	return map[string]string{
		"raw":     ttw7ControlCanary,
		"hex":     hex.EncodeToString(b),
		"HEX":     strings.ToUpper(hex.EncodeToString(b)),
		"std":     base64.StdEncoding.EncodeToString(b),
		"std-raw": base64.RawStdEncoding.EncodeToString(b),
		"url":     base64.URLEncoding.EncodeToString(b),
		"url-raw": base64.RawURLEncoding.EncodeToString(b),
	}
}

func ttw7Contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// TestTTW7ControlCanaryForms checks the control really has the characters the
// forms differ on, and that ttw6Forms returns every base64 form of it, the URL
// raw form included.
func TestTTW7ControlCanaryForms(t *testing.T) {
	forms := ttw7ControlForms()
	if !strings.ContainsAny(forms["std"], "+/") {
		t.Fatalf("control std form %q has no '+' or '/'", forms["std"])
	}
	if !strings.ContainsAny(forms["url-raw"], "-_") {
		t.Fatalf("control URL raw form %q has no '-' or '_'", forms["url-raw"])
	}
	if !strings.HasSuffix(forms["std"], "=") || strings.HasSuffix(forms["std-raw"], "=") {
		t.Fatalf("control must be padded in std (%q) and unpadded in raw (%q)", forms["std"], forms["std-raw"])
	}
	got := ttw6Forms(ttw7ControlCanary)
	for _, name := range []string{"std", "std-raw", "url", "url-raw"} {
		if !ttw7Contains(got, forms[name]) {
			t.Fatalf("ttw6Forms is missing the %s form %q", name, forms[name])
		}
	}
}

// ttw7UniqueWindow returns the first ttw6MinLeak-byte run of form that no other
// form of the control contains, so a text holding only that run can be caught by
// one form alone.
func ttw7UniqueWindow(form string, all map[string]string, self string) (string, bool) {
	for i := 0; i+ttw6MinLeak <= len(form); i++ {
		w := form[i : i+ttw6MinLeak]
		unique := true
		for name, other := range all {
			if name != self && strings.Contains(other, w) {
				unique = false
				break
			}
		}
		if unique {
			return w, true
		}
	}
	return "", false
}

// TestTTW7ControlLeaksDetectedThroughCapture writes one form's run to stdout,
// captures it, and checks the detector reports that run. Where a run is unique to
// its form the check is exact. The raw forms are a prefix of their padded forms,
// so every raw run also sits inside the padded form and has no unique run; for
// them the check uses the form's last run, and detection comes from the padded
// form. The raw URL form's membership in ttw6Forms is checked in
// TestTTW7ControlCanaryForms.
func TestTTW7ControlLeaksDetectedThroughCapture(t *testing.T) {
	forms := ttw7ControlForms()
	for _, name := range []string{"url-raw", "url", "std", "std-raw"} {
		t.Run(name, func(t *testing.T) {
			form := forms[name]
			w, unique := ttw7UniqueWindow(form, forms, name)
			if !unique {
				w = form[len(form)-ttw6MinLeak:]
			}
			out := ttw6CaptureStdio(t, func() { fmt.Fprint(os.Stdout, w) })
			leak, ok := ttw6Leak(out)
			if !ok {
				t.Fatalf("%s form: leaked run %q was not detected through the capture", name, w)
			}
			if leak != w {
				t.Fatalf("%s form: detector reported %q, want %q", name, leak, w)
			}
		})
	}
}
