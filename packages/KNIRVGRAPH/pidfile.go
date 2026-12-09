package knirvgraph

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// knirvGraphPIDFileName is the pid file the manager keeps under the app data
// directory. It records the one KNIRVGRAPH child this manager started.
const knirvGraphPIDFileName = "knirvgraph.pid"

// linuxCommLen is the kernel's limit on a process name (/proc/<pid>/comm).
const linuxCommLen = 15

// pidRecord is the content of the pid file: the child's pid and its start time
// (/proc/<pid>/stat field 22). A reused pid has a different start time, so the
// start time is part of the identity checked before any signal is sent.
type pidRecord struct {
	pid   int
	start uint64
}

// pidFilePath is where the manager records its child's pid for appDataDir.
func pidFilePath(appDataDir string) string {
	return filepath.Join(appDataDir, "run", knirvGraphPIDFileName)
}

// writePIDFile records pid and its start time at path, creating the directory if
// needed. A pid that has already gone records start 0, which never matches a live
// process, so such a record cannot cause a signal.
func writePIDFile(path string, pid int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	start, _ := procStartTime(pid)
	return os.WriteFile(path, []byte(fmt.Sprintf("%d\n%d\n", pid, start)), 0o644)
}

// parsePIDRecord reads "<pid>" or "<pid> <start>" from b. A file without a start
// time (written before this check existed) parses with start 0.
func parsePIDRecord(b []byte) (pidRecord, bool) {
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return pidRecord{}, false
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return pidRecord{}, false
	}
	rec := pidRecord{pid: pid}
	if len(fields) > 1 {
		start, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return pidRecord{}, false
		}
		rec.start = start
	}
	return rec, true
}

// readPIDFile returns the pid recorded at path, or false when there is none or it
// does not hold a positive integer.
func readPIDFile(path string) (int, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	rec, ok := parsePIDRecord(b)
	return rec.pid, ok
}

// readPIDRecord returns the record at path only when it can identify a process:
// pid above 1 (0 would signal our own group, 1 is init) and a non-zero start time.
func readPIDRecord(path string) (pidRecord, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return pidRecord{}, false
	}
	rec, ok := parsePIDRecord(b)
	if !ok || rec.pid <= 1 || rec.start == 0 {
		return pidRecord{}, false
	}
	return rec, true
}

// removePIDFileFor removes path only when it still records pid. Another manager
// may have written its own pid there since, and that file is not ours to remove.
func removePIDFileFor(path string, pid int) {
	if recorded, ok := readPIDFile(path); ok && recorded == pid {
		_ = os.Remove(path)
	}
}

// processIsNamed reports whether pid is a live process whose kernel name is name.
// A zombie is not live. Without /proc the answer is false, so nothing is signalled.
func processIsNamed(pid int, name string) bool {
	if pid <= 0 || name == "" {
		return false
	}
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return false
	}
	want := name
	if len(want) > linuxCommLen {
		want = want[:linuxCommLen]
	}
	if strings.TrimSpace(string(comm)) != want {
		return false
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	// The state field follows the last ')' of the comm field in /proc/<pid>/stat.
	end := strings.LastIndex(string(stat), ")")
	if end < 0 {
		return false
	}
	fields := strings.Fields(string(stat)[end+1:])
	if len(fields) == 0 {
		return false
	}
	return fields[0] != "Z" && fields[0] != "X"
}

// procStartTime reads the start time (field 22 of /proc/<pid>/stat, in clock ticks
// since boot). ok is false when the process is gone or the value is unreadable.
func procStartTime(pid int) (uint64, bool) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, false
	}
	end := strings.LastIndex(string(stat), ")")
	if end < 0 {
		return 0, false
	}
	// fields[0] is field 3 (state), so field 22 (starttime) is fields[19].
	fields := strings.Fields(string(stat)[end+1:])
	if len(fields) < 20 {
		return 0, false
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || start == 0 {
		return 0, false
	}
	return start, true
}

// isOwnedChild reports whether rec still names a live process called name that
// started at the recorded time. Both checks must hold: the name alone does not
// distinguish a reused pid from the child the manager started.
func isOwnedChild(rec pidRecord, name string) bool {
	if !processIsNamed(rec.pid, name) {
		return false
	}
	start, ok := procStartTime(rec.pid)
	return ok && start == rec.start
}

// waitForProcessExit polls until rec is no longer an owned child or the deadline passes.
func waitForProcessExit(rec pidRecord, name string, deadline time.Duration) bool {
	end := time.Now().Add(deadline)
	for {
		if !isOwnedChild(rec, name) {
			return true
		}
		if time.Now().After(end) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// stopCheck is the platform gate killStaleGraph consults before it reads a record. It is
// stopSupported in production; tests replace it to drive the unsupported-platform path on linux.
var stopCheck = stopSupported

// killStaleGraph stops a KNIRVGRAPH left behind by an earlier run. It signals only
// the pid recorded in pidFile, and only while that pid is still the same process:
// named binaryName and started at the recorded time. A reused pid, a dev instance,
// a record without a start time, or another owner's child is never signalled. The
// pid file is removed either way, except on platforms that cannot stop a process
// (stopSupported): there it returns the error and leaves the record in place.
func killStaleGraph(pidFile, binaryName string) error {
	if pidFile == "" || binaryName == "" {
		return nil
	}
	// With no pid file there is nothing to stop on any platform, so startup must not fail.
	// The platform check runs before the record is parsed: a record written on a platform
	// that cannot stop processes (Windows writes start 0, which readPIDRecord rejects) must
	// fail closed and be kept, not be deleted as if it were garbage.
	//
	// Windows operator note (fail closed, no code change): writePIDFile runs on every start
	// but removePIDFileFor runs only on a clean stop. So after a crash of KNIRVGRAPH on
	// Windows the record stays, stopCheck fails, and every later Start returns "pid file
	// kept" until someone deletes the record by hand: <app data dir>/run/knirvgraph.pid
	// (see pidFilePath). Nothing is signalled, because Windows has no /proc identity check.
	if _, err := os.Lstat(pidFile); err != nil {
		return nil
	}
	if err := stopCheck(); err != nil {
		return err
	}
	rec, ok := readPIDRecord(pidFile)
	if !ok {
		_ = os.Remove(pidFile)
		return nil
	}
	if isOwnedChild(rec, binaryName) {
		_ = signalChild(rec.pid, syscall.SIGTERM)
		if !waitForProcessExit(rec, binaryName, time.Second) {
			_ = signalChild(rec.pid, syscall.SIGKILL)
			waitForProcessExit(rec, binaryName, 2*time.Second)
		}
	}
	_ = os.Remove(pidFile)
	return nil
}
