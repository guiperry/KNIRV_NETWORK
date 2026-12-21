//go:build !windows

package services

import (
	"os/exec"
	"strconv"
	"strings"
)

// pidMatches reports whether pid is alive and its command line still contains
// command. ps works on linux and darwin without parsing /proc.
func pidMatches(pid int, command string) bool {
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), command)
}

// killOrphan signals the orphan's process group, as stopProcess does for a
// child this manager started.
func killOrphan(pid int) error {
	return KillProcessGroup(pid)
}
