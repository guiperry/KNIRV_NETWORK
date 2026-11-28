//go:build !windows

package bridge

import (
	"os"
	"syscall"
	"time"
)

// orphanAlive reports whether p is still running. On Unix, signal 0 is the liveness
// check: nil means alive, an error (ESRCH once the process has gone) means dead.
func orphanAlive(p *os.Process) (bool, error) {
	return p.Signal(syscall.Signal(0)) == nil, nil
}

// stopOrphan asks p to exit with SIGTERM and waits up to ~5s for it to go. The caller
// force-kills it afterwards if it is still running.
func stopOrphan(p *os.Process) {
	_ = p.Signal(syscall.SIGTERM)
	for i := 0; i < 50; i++ {
		if alive, _ := orphanAlive(p); !alive {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
}
