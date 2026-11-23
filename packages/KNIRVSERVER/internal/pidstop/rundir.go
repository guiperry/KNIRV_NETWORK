package pidstop

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
)

// errNotRegular is returned when a pid record path is not a regular file. The path is
// left untouched: it is neither followed nor removed.
var errNotRegular = errors.New("pidstop: pid record is not a regular file; not followed")

// checkRunDir refuses a run directory that the current user must not trust to hold
// pid records. It uses Lstat, so a symbolic link is seen as a link and never followed.
// A missing directory returns an error that matches fs.ErrNotExist.
func checkRunDir(dir string) error {
	return checkRunDirAs(dir, os.Getuid())
}

// CheckRunDir reports whether dir is a run directory the current user may hold pid records
// in: not a symbolic link, a directory owned by the current user, and no group or other
// write bit. It is the check RecordCmd and StopRecorded apply, exported so a caller can
// refuse an untrusted run dir before it starts a child. A missing dir returns an error that
// matches fs.ErrNotExist; the caller decides whether that is acceptable.
func CheckRunDir(dir string) error {
	return checkRunDir(dir)
}

// checkRunDirAs is checkRunDir with the expected owner passed in, so tests can exercise
// the owner check without root.
func checkRunDirAs(dir string, uid int) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("pidstop: run dir %s is a symbolic link; refusing to follow it", dir)
	}
	if !fi.IsDir() {
		return fmt.Errorf("pidstop: run dir %s is not a directory; refusing", dir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("pidstop: cannot read the owner of run dir %s; refusing", dir)
	}
	if int(st.Uid) != uid {
		return fmt.Errorf("pidstop: run dir %s is owned by uid %d, not %d; refusing", dir, st.Uid, uid)
	}
	if perm := fi.Mode().Perm(); perm&0022 != 0 {
		return fmt.Errorf("pidstop: run dir %s has mode %04o (group or other write bit set); refusing", dir, perm)
	}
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

// readAll returns at most max bytes of f. A pid record is a few lines, so anything
// larger is cut short and fails the record format check.
func readAll(f *os.File, max int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(f, max))
}
