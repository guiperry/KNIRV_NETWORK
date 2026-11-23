package agent

import (
	"testing"
	"time"
)

// StartTransactionDelegator's goroutine takes bc's lock to snapshot the main pool
// on each DelegationScanInterval tick. That closure must release the lock with a
// deferred Unlock. Otherwise the first tick leaves bc locked, and every later
// caller of bc.Lock (pool writers, delegation toggles) blocks forever.
func TestDelegatorReleasesPoolLockAfterTick(t *testing.T) {
	bc := &BlockchainStruct{PoAuDEnabled: true}
	StartTransactionDelegator(bc, &TransactionPoolManager{}, nil, nil)

	// The first tick fires DelegationScanInterval after start. Wait past it.
	// TryLock never blocks, so a leaked lock fails the test instead of hanging it.
	time.Sleep(DelegationScanInterval + 2*time.Second)

	if !bc.mu.TryLock() {
		t.Fatal("delegator tick left the blockchain lock held: snapshot closure lost its deferred Unlock")
	}
	bc.mu.Unlock()
}
