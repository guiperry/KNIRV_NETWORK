package pidstop

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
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
	ownerUID, ok := fileOwnerUID(fi)
	if !ok {
		return fmt.Errorf("pidstop: cannot read the owner of run dir %s; refusing", dir)
	}
	if int(ownerUID) != uid {
		return fmt.Errorf("pidstop: run dir %s is owned by uid %d, not %d; refusing", dir, ownerUID, uid)
	}
	if perm := fi.Mode().Perm(); perm&0022 != 0 {
		return fmt.Errorf("pidstop: run dir %s has mode %04o (group or other write bit set); refusing", dir, perm)
	}
	return nil
}

// readAll returns at most max bytes of f. A pid record is a few lines, so anything
// larger is cut short and fails the record format check.
func readAll(f *os.File, max int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(f, max))
}
