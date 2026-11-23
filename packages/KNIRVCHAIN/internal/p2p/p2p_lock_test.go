package p2p

import (
	"testing"
	"time"

	"KNIRVCHAIN/config"
)

// stubBlockchain satisfies Blockchain with inert values. requestChainFromPeers only
// reads the chain ID for its log lines.
type stubBlockchain struct{}

func (stubBlockchain) GetChainID() string                        { return "test-chain" }
func (stubBlockchain) GetChainAddress() string                   { return "" }
func (stubBlockchain) IsActivelyMining() bool                    { return false }
func (stubBlockchain) Lock()                                     {}
func (stubBlockchain) Unlock()                                   {}
func (stubBlockchain) GetChainLength() int                       { return 0 }
func (stubBlockchain) GetLatestBlockNumber() uint64              { return 0 }
func (stubBlockchain) GetLatestBlockHash() string                { return "" }
func (stubBlockchain) AddBlockFromJSON(data []byte) error        { return nil }
func (stubBlockchain) AddTransactionFromJSON(data []byte) error  { return nil }
func (stubBlockchain) GetBlocksJSONAfter(uint64) ([]byte, error) { return nil, nil }

// requestChainFromPeers takes pcm.mu to set isSyncing and releases it on return.
// If the start-check lock is not released, pcm.mu stays held and every later sync
// check (and the mining lock) blocks forever. The check runs in a goroutine with a
// timeout so a leaked lock fails the test instead of hanging it.
func TestRequestChainFromPeersReleasesLock(t *testing.T) {
	pcm := &P2PConsensusManager{blockchain: stubBlockchain{}, nodeRole: config.Root}

	// Run the call itself under a timeout: a leaked lock makes its own cleanup block.
	returned := make(chan struct{})
	go func() {
		pcm.requestChainFromPeers()
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("requestChainFromPeers blocked: pcm.mu not released by its start-check lock")
	}

	result := make(chan bool, 1)
	go func() {
		pcm.mu.Lock()
		idle := !pcm.isSyncing
		pcm.mu.Unlock()
		result <- idle
	}()
	select {
	case idle := <-result:
		if !idle {
			t.Fatal("isSyncing still set after requestChainFromPeers returned")
		}
	case <-time.After(time.Second):
		t.Fatal("pcm.mu still held after requestChainFromPeers returned: lock not released")
	}
}
