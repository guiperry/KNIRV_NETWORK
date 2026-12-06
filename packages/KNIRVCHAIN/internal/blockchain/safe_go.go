package blockchain

import (
	"fmt"

	agentlog "KNIRVCHAIN/internal/log"
)

// safeGo runs fn in a new goroutine. A panic inside fn is recovered and logged
// with the goroutine's name, so a bad peer-supplied input cannot terminate the
// whole node process. The goroutine's semantics are otherwise unchanged: fn runs
// once, concurrently, and nothing is returned to the caller.
//
// Use it for goroutines that process external input (peer blocks, transactions)
// or for long-lived background loops where a panic would kill the node.
func safeGo(name string, fn func()) {
	go func() {
		defer recoverGoroutine(name)
		fn()
	}()
}

// recoverGoroutine must be deferred directly (not wrapped in another closure)
// so that recover() sees the panic. It logs the panic value and swallows it.
func recoverGoroutine(name string) {
	r := recover()
	if r == nil {
		return
	}
	agentlog.LogError(fmt.Sprintf("Goroutine %q panic recovered: %v", name, r), nil)
}
