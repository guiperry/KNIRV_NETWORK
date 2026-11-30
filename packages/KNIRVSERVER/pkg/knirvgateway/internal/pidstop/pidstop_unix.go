//go:build !windows

package pidstop

import (
	"io/fs"
	"os"
	"syscall"
)

// killSignal sends sig to pid with the kernel's kill(2). It is the production Signal
// used by DefaultOps on every non-Windows platform.
func killSignal(pid int, sig syscall.Signal) error {
	return syscall.Kill(pid, sig)
}

// refuseUnsupported returns nil: pid records are supported on this platform.
func refuseUnsupported() error {
	return nil
}

// openNoFollow opens a pid record without following a symbolic link at the final path
// element (O_NOFOLLOW). A link fails with ELOOP. The caller then checks the open file is
// a regular file, so nothing is read through a link. O_NONBLOCK keeps the open from
// waiting for a writer when the name is a FIFO: the open returns at once and the fstat
// check refuses it. It has no effect on a regular file, so reads are unchanged.
func openNoFollow(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, errNotRegular
	}
	return f, nil
}
