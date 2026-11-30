//go:build !(linux || darwin)

package evidence

import (
	"os"
	"time"
)

// On platforms without the flock lock above (Windows and others) no cross-process
// writer lock is taken: acquireWriterLock succeeds without locking, so every Open is
// writable. Only the models daemon's socket probe in the evidence CLI guards against a
// second writer there. Concurrent writers from separate processes are not detected on
// these platforms.
func acquireWriterLock(dir string, _ time.Duration) (*WriterLock, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	return &WriterLock{}, nil
}
