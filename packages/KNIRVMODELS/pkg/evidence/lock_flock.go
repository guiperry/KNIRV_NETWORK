//go:build linux || darwin

package evidence

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// flockTry makes one non-blocking flock attempt. It reports false (and no error) when
// another open file description holds a conflicting lock. flock is per open file, so two
// handles in one process conflict too, as two processes do.
func flockTry(f *os.File, how int) (bool, error) {
	for {
		err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB)
		if err == nil {
			return true, nil
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return false, nil
		}
		return false, err
	}
}

// acquireWriterLock takes the exclusive writer lock on dir, waiting up to wait for a
// holder to finish. dir is created if missing.
func acquireWriterLock(dir string, wait time.Duration) (*WriterLock, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, lockFileName), os.O_RDWR|os.O_CREATE, 0o640)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		ok, err := flockTry(f, syscall.LOCK_EX)
		if err != nil {
			f.Close()
			return nil, err
		}
		if ok {
			return &WriterLock{release: func() {
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}}, nil
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, ErrIndexLocked
		}
		time.Sleep(20 * time.Millisecond)
	}
}
