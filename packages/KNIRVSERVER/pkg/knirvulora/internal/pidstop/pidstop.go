// Package pidstop records the pid of a child process this program started and
// stops only that pid. It never matches processes by name, so a stop cannot reach
// a process this program did not start.
//
// The pid file holds three lines: the pid, the binary path the child was started
// with (exec argv[0]), and the child's start time (/proc/<pid>/stat field 22, in
// clock ticks since boot). Before every signal, the live process at that pid must
// show the same argv[0] and the same start time. A reused pid, an exited child or
// a zombie fails that check and is not signalled. A two-line record from an older
// version has no start time, so it is treated as not ours.
package pidstop

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// FileMode is the permission of every pid file.
const FileMode fs.FileMode = 0600

// Grace is how long a child gets to exit after SIGTERM before SIGKILL.
const Grace = 3 * time.Second

// pollInterval is how often the grace period re-checks the process identity.
const pollInterval = 100 * time.Millisecond

// Outcome reports what StopRecorded did.
type Outcome int

const (
	// NotRecorded: there was no pid file. Nothing was signalled.
	NotRecorded Outcome = iota
	// Invalid: the pid file was unreadable or malformed. It was removed. Nothing was signalled.
	Invalid
	// Stale: the recorded pid is gone or no longer our process. The file was removed. Nothing was signalled.
	Stale
	// Stopped: SIGTERM was sent and the child exited.
	Stopped
	// Killed: the child ignored SIGTERM, so SIGKILL was sent.
	Killed
	// Refused: the run dir or the pid file is not trusted, or the platform cannot signal a record. Nothing was signalled and nothing was removed.
	Refused
)

// Ops are the side effects StopRecorded uses. DefaultOps wires them to the real
// kernel and /proc. Tests inject fakes so no real process is ever signalled.
type Ops struct {
	// Signal sends sig to pid (syscall.Kill in production).
	Signal func(pid int, sig syscall.Signal) error
	// Argv0 returns argv[0] of pid. ok is false when the process is gone, is a
	// zombie, or cannot be read.
	Argv0 func(pid int) (argv0 string, ok bool)
	// StartTime returns the start time of pid. ok is false when it cannot be read.
	StartTime func(pid int) (start uint64, ok bool)
	// Sleep pauses between identity checks during the grace period.
	Sleep func(time.Duration)
	// Refuse returns a non-nil error when this platform cannot safely identify and
	// signal a recorded process. nil uses the platform default (refuseUnsupported).
	// DefaultOps sets it, so tests can take the Refused path on any platform.
	Refuse func() error
}

// DefaultOps returns the production implementation.
func DefaultOps() Ops {
	return Ops{Signal: killSignal, Argv0: procArgv0, StartTime: procStartTime, Sleep: time.Sleep, Refuse: refuseUnsupported}
}

// CheckName reports whether name is a plain file name for a pid record: non-empty,
// not "." or "..", and without path separators or NUL bytes.
func CheckName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("pidstop: invalid pid record name %q", name)
	}
	return nil
}

// PathFor returns the pid file path for name under runDir (<app data>/run/<name>.pid).
func PathFor(runDir, name string) (string, error) {
	if err := CheckName(name); err != nil {
		return "", err
	}
	return filepath.Join(runDir, name+".pid"), nil
}

// Record writes the pid file at path for a child started from binary. The start
// time is read from /proc now. It writes a temp file created with os.CreateTemp in
// the same directory (mode 0600, random name, O_EXCL, so a symlink at any name is
// never followed), then renames it into place. A crash mid-write never leaves a
// partial record. The parent directory is created (0700) if missing. It refuses pids <= 1, binaries that would break the format, and
// pids whose start time cannot be read.
func Record(path string, pid int, binary string) error {
	return recordWith(path, pid, binary, procStartTime)
}

func recordWith(path string, pid int, binary string, startOf func(int) (uint64, bool)) error {
	if pid <= 1 {
		return fmt.Errorf("pidstop: refusing to record pid %d", pid)
	}
	if binary == "" || strings.ContainsAny(binary, "\n\x00") {
		return errors.New("pidstop: refusing to record an empty or multi-line binary path")
	}
	start, ok := startOf(pid)
	if !ok {
		return fmt.Errorf("pidstop: cannot read start time of pid %d", pid)
	}
	// The run dir must not be a symlink, must belong to this user and must not be
	// group- or world-writable. A missing dir is created (0700) and then checked again.
	dir := filepath.Dir(path)
	if err := checkRunDir(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := checkRunDir(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, werr := tmp.WriteString(fmt.Sprintf("%d\n%s\n%d\n", pid, binary, start))
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmpName, path)
	}
	if werr != nil {
		_ = os.Remove(tmpName)
		return werr
	}
	return nil
}

// Remove deletes the pid file at path only when it still records pid. A record
// written by a newer start is left in place.
func Remove(path string, pid int) {
	if rec, err := read(path); err == nil && rec.pid == pid {
		_ = os.Remove(path)
	}
}

type record struct {
	pid    int
	binary string
	start  uint64
}

var errInvalid = errors.New("pidstop: pid file holds no valid record")

// errNotRegular is returned when a pid record path is not a regular file. The path is
// left untouched: it is neither followed nor removed.
var errNotRegular = errors.New("pidstop: pid record is not a regular file; not followed")

func read(path string) (record, error) {
	// O_NOFOLLOW: a symbolic link at the record name is an error, never read through.
	f, err := openNoFollow(path)
	if err != nil {
		return record{}, err
	}
	defer f.Close()
	raw, err := readAll(f, 4096)
	if err != nil {
		return record{}, err
	}
	// Expect "pid\nbinary\nstart\n": the last split element is the empty tail.
	lines := strings.Split(string(raw), "\n")
	if len(lines) != 4 || lines[3] != "" || lines[1] == "" {
		return record{}, errInvalid
	}
	pid, err := strconv.Atoi(lines[0])
	if err != nil || pid <= 1 {
		return record{}, errInvalid
	}
	start, err := strconv.ParseUint(lines[2], 10, 64)
	if err != nil || start == 0 {
		return record{}, errInvalid
	}
	return record{pid: pid, binary: lines[1], start: start}, nil
}

// owned reports whether the recorded pid is still the process we started: its live
// argv[0] equals the recorded binary path exactly, and its start time is unchanged.
func owned(rec record, ops Ops) bool {
	argv0, ok := ops.Argv0(rec.pid)
	if !ok || argv0 != rec.binary {
		return false
	}
	start, ok := ops.StartTime(rec.pid)
	return ok && start == rec.start
}

// StopRecorded stops the process recorded at path, if it is still ours. It sends
// SIGTERM, waits up to Grace, then SIGKILL if the process is still ours. Identity
// is re-checked immediately before every signal. The pid file is removed in every
// case that reads it. Pids that are not ours are never signalled.
func StopRecorded(path string, ops Ops) (Outcome, error) {
	if ops.Signal == nil || ops.Argv0 == nil || ops.StartTime == nil || ops.Sleep == nil {
		return NotRecorded, errors.New("pidstop: incomplete Ops")
	}
	// No pid file at all means nothing was recorded, on every platform. Lstat only:
	// no record is read, removed or signalled here.
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return NotRecorded, nil
	}
	// Windows has no /proc identity check and no kill(2): refuse before reading
	// or removing a record, so an unverified process is never signalled.
	refuse := ops.Refuse
	if refuse == nil {
		refuse = refuseUnsupported
	}
	if err := refuse(); err != nil {
		return Refused, err
	}
	// An untrusted run dir is refused before any file in it is read or removed.
	if err := checkRunDir(filepath.Dir(path)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return NotRecorded, nil
		}
		return Refused, err
	}
	rec, err := read(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return NotRecorded, nil
		}
		// A symbolic link or non-regular file at the record name is refused and left alone.
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, errNotRegular) {
			return Refused, err
		}
		_ = os.Remove(path)
		return Invalid, err
	}
	// The calling process is never a child to stop, whatever the record says.
	if rec.pid == os.Getpid() || !owned(rec, ops) {
		_ = os.Remove(path)
		return Stale, nil
	}
	if err := ops.Signal(rec.pid, syscall.SIGTERM); err != nil {
		// ESRCH or similar: the child is already gone.
		_ = os.Remove(path)
		return Stale, nil
	}
	for i := 0; i < int(Grace/pollInterval) && owned(rec, ops); i++ {
		ops.Sleep(pollInterval)
	}
	outcome := Stopped
	if owned(rec, ops) {
		_ = ops.Signal(rec.pid, syscall.SIGKILL)
		outcome = Killed
	}
	_ = os.Remove(path)
	return outcome, nil
}

// procArgv0 reads argv[0] of pid from /proc/<pid>/cmdline. A zombie has an empty
// cmdline and reports ok=false.
func procArgv0(pid int) (string, bool) {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil || len(raw) == 0 {
		return "", false
	}
	argv0, _, _ := strings.Cut(string(raw), "\x00")
	return argv0, true
}

// procStartTime reads field 22 (starttime) of /proc/<pid>/stat. The command name
// in field 2 may contain spaces and parentheses, so fields are counted after the
// last ')'. After it, field 3 (state) is index 0 and field 22 is index 19.
func procStartTime(pid int) (uint64, bool) {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, false
	}
	s := string(raw)
	end := strings.LastIndexByte(s, ')')
	if end < 0 {
		return 0, false
	}
	fields := strings.Fields(s[end+1:])
	if len(fields) < 20 {
		return 0, false
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || start == 0 {
		return 0, false
	}
	return start, true
}
