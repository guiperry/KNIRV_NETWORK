//go:build windows

package bridge

import (
	"errors"
	"os"
)

// errOrphanLivenessUnsupported is returned on Windows, where Process.Signal(0) always
// fails, so a live orphan would look dead. Callers refuse and keep the pid file.
var errOrphanLivenessUnsupported = errors.New("liveness check for an orphaned process is not implemented on windows")

// orphanAlive refuses on Windows: the answer is unknown, so the orphan is neither judged
// dead nor signalled.
func orphanAlive(p *os.Process) (bool, error) {
	return false, errOrphanLivenessUnsupported
}

// stopOrphan is never reached on Windows: orphanAlive refuses first.
func stopOrphan(p *os.Process) {}
