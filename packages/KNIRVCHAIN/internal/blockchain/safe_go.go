package blockchain

import (
	"KNIRVCHAIN/internal/safego"
)

// safeGo runs fn in a new goroutine. A panic inside fn is recovered and logged
// with the goroutine's name, so a bad peer-supplied input cannot terminate the
// whole node process. The implementation lives in internal/safego, shared with
// the agent, p2p, dataengine and network packages.
//
// Use it for goroutines that process external input (peer blocks, transactions)
// or for long-lived background loops where a panic would kill the node.
func safeGo(name string, fn func()) {
	safego.Go(name, fn)
}
