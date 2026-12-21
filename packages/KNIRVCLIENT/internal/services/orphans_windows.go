//go:build windows

package services

import "errors"

// Windows does not kill orphans in this version: without a process handle
// check, a reused PID cannot be ruled out. CleanOrphans drops the stale record
// and reports it, so nothing is signalled by mistake.
func pidMatches(pid int, command string) bool {
	return false
}

func killOrphan(pid int) error {
	return errors.New("orphan kill is not implemented on windows")
}
