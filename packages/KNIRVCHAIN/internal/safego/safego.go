// Package safego contains a goroutine panic inside the goroutine that raised it.
//
// A panic in any goroutine terminates the whole node process, and several of
// KNIRVCHAIN's goroutines process remote peer input or run long-lived loops.
// Go runs such work with a deferred recover, so a bad input or a bug degrades
// one task instead of taking the node down.
//
// The package is a leaf: it imports only internal/log, so every package in the
// chain can use it without an import cycle.
package safego

import (
	"fmt"
	"runtime/debug"

	agentlog "KNIRVCHAIN/internal/log"
)

// maxPanicValueBytes caps how much of a string or error panic value is logged.
// Panic values can carry peer-supplied data, so the log never gets the whole thing.
const maxPanicValueBytes = 256

// maxPanicStackBytes caps the stack trace logged for a recovered panic.
const maxPanicStackBytes = 4096

// Go runs fn in a new goroutine. A panic inside fn is recovered and logged under
// name, and the goroutine ends. The panic is never re-raised, so the process
// keeps running. Otherwise fn runs once, concurrently, with no return value.
func Go(name string, fn func()) {
	go func() {
		defer Recover(name)
		fn()
	}()
}

// Recover must be deferred directly by the goroutine that may panic, not called
// from a wrapper closure, because recover only sees a panic when the deferred
// function is the one that calls it. It swallows the panic and logs it under name.
// It is a no-op when nothing panicked.
//
//	go func() {
//		defer safego.Recover("agent.delegator")
//		...
//	}()
func Recover(name string) {
	r := recover()
	if r == nil {
		return
	}
	// debug.Stack must run here, inside the deferred call, to include the panic site.
	logPanic(name, r, debug.Stack())
}

// logPanic writes one recovered panic: the summary, then the stack bounded to
// maxPanicStackBytes. Callers pass the stack taken inside their deferred call.
func logPanic(name string, r any, stack []byte) {
	stackTruncated := ""
	if len(stack) > maxPanicStackBytes {
		stack = stack[:maxPanicStackBytes]
		stackTruncated = "...(stack truncated)"
	}
	agentlog.LogError(
		fmt.Sprintf("Goroutine %q panic recovered: %s", name, Describe(r)),
		fmt.Errorf("stack (bounded to %d bytes): %s%s", maxPanicStackBytes, stack, stackTruncated),
	)
}

// Describe returns a bounded, escaped summary of a panic value. Strings and errors
// are truncated to maxPanicValueBytes and quoted with %q, so a newline in a
// peer-supplied value cannot forge extra log lines. Any other value is reduced to
// its type name, so a struct carrying a key or a token is never written to the log.
// Describe never panics: an error whose Error method panics is reported by type.
func Describe(r any) string {
	var s string
	switch v := r.(type) {
	case string:
		s = v
	case error:
		text, ok := errorText(v)
		if !ok {
			return fmt.Sprintf("<%T>", r)
		}
		s = text
	default:
		return fmt.Sprintf("<%T>", r)
	}
	suffix := ""
	if len(s) > maxPanicValueBytes {
		s = s[:maxPanicValueBytes]
		suffix = "...(truncated)"
	}
	return fmt.Sprintf("%q", s) + suffix
}

// errorText calls err.Error() and reports false if that call panics. Without this
// guard, a typed-nil error whose Error method dereferences its receiver would
// re-panic inside Recover and kill the process.
func errorText(err error) (text string, ok bool) {
	defer func() {
		if recover() != nil {
			text, ok = "", false
		}
	}()
	return err.Error(), true
}
