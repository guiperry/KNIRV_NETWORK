package device

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// minerPIDs is the set of miner process IDs that this process started itself
// and therefore owns. Only these PIDs may be signalled by stopRecordedMiners.
// Processes are never identified or stopped by name.
var minerPIDs = struct {
	sync.Mutex
	set map[int]struct{}
}{set: make(map[int]struct{})}

// validMinerPID reports whether pid may be recorded or signalled. PID 0 (the
// caller's process group), PID 1 (init) and negative values (process groups or
// every process) are never valid targets.
func validMinerPID(pid int) bool {
	return pid > 1
}

// recordMinerPID records a miner process that this process started, so that
// stopRecordedMiners may stop it later.
func recordMinerPID(pid int) error {
	if !validMinerPID(pid) {
		return fmt.Errorf("refusing to record miner pid %d", pid)
	}
	minerPIDs.Lock()
	defer minerPIDs.Unlock()
	minerPIDs.set[pid] = struct{}{}
	return nil
}

// stopRecordedMiners sends kill to every recorded miner PID and clears the
// record. Processes that were never recorded are not touched. It returns the
// PIDs that were killed successfully and a joined error for every failure.
func stopRecordedMiners(kill func(pid int) error, logf func(string, ...any)) (stopped []int, err error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}

	minerPIDs.Lock()
	pids := make([]int, 0, len(minerPIDs.set))
	for pid := range minerPIDs.set {
		pids = append(pids, pid)
	}
	minerPIDs.set = make(map[int]struct{})
	minerPIDs.Unlock()

	sort.Ints(pids)
	var errs []error
	for _, pid := range pids {
		if !validMinerPID(pid) {
			errs = append(errs, fmt.Errorf("refusing to signal pid %d", pid))
			continue
		}
		logf("Stopping recorded miner process pid=%d", pid)
		if kerr := kill(pid); kerr != nil {
			errs = append(errs, fmt.Errorf("kill pid %d: %w", pid, kerr))
			continue
		}
		stopped = append(stopped, pid)
	}
	return stopped, errors.Join(errs...)
}

// warnUnrecordedMiners scans ps output for cgminer or bmminer processes that
// this process did not record. It only logs a warning for each one and leaves
// it running. It returns the number of unrecorded miner processes it found.
func warnUnrecordedMiners(psOutput string, logf func(string, ...any)) int {
	if logf == nil {
		logf = func(string, ...any) {}
	}

	minerPIDs.Lock()
	defer minerPIDs.Unlock()

	count := 0
	for _, line := range strings.Split(psOutput, "\n") {
		if !strings.Contains(line, "cgminer") && !strings.Contains(line, "bmminer") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err := strconv.Atoi(fields[1])
		if err != nil || !validMinerPID(pid) {
			continue
		}
		if _, recorded := minerPIDs.set[pid]; recorded {
			continue
		}
		count++
		logf("Warning: unrecorded miner process pid=%d was not started by this process; leaving it running", pid)
	}
	return count
}
