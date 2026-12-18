//go:build !windows

package pidstop

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// RecordCmd records the child cmd, which the caller has already started, as the pid
// file <runDir>/<name>.pid. The recorded binary is the argv[0] the kernel shows for
// the child after exec. That is cmd.Args[0] for a binary, and the interpreter for a
// script with a shebang.
func RecordCmd(runDir, name string, cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil || len(cmd.Args) == 0 {
		return errors.New("pidstop: RecordCmd needs a started command")
	}
	path, err := PathFor(runDir, name)
	if err != nil {
		return err
	}
	argv0, ok := waitExec(cmd.Process.Pid, cmd.Args[0])
	if !ok {
		return fmt.Errorf("pidstop: pid %d did not finish exec of %q; not recorded", cmd.Process.Pid, cmd.Args[0])
	}
	return Record(path, cmd.Process.Pid, argv0)
}

// execWait bounds how long RecordCmd waits for the child to finish exec.
const execWait = 2 * time.Second

// waitExec waits until the child has finished exec and returns the argv[0] it shows.
// Right after fork+exec, /proc/<pid>/cmdline can still show the parent's argv and
// /proc/<pid>/exe the parent's binary, so a record taken at that instant would name
// the wrong binary. The exec is complete once argv[0] equals want, or the executable
// differs from this process's own.
func waitExec(pid int, want string) (string, bool) {
	self, _ := os.Executable()
	deadline := time.Now().Add(execWait)
	for {
		if argv0, ok := procArgv0(pid); ok {
			exe, errExe := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "exe"))
			if argv0 == want || (self != "" && errExe == nil && exe != self) {
				return argv0, true
			}
		}
		if time.Now().After(deadline) {
			return "", false
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// RecordSelf records the calling process as <runDir>/<name>.pid, using os.Args[0] as
// the binary. A later invocation can then stop this process with StopNamed, provided
// it is started with the same argv[0] string it was recorded with.
func RecordSelf(runDir, name string) error {
	path, err := PathFor(runDir, name)
	if err != nil {
		return err
	}
	return Record(path, os.Getpid(), os.Args[0])
}

// StopNamed stops the process recorded as <runDir>/<name>.pid, if it is still ours.
// A missing record signals nothing. See StopRecorded for the identity rules.
func StopNamed(runDir, name string) (Outcome, error) {
	path, err := PathFor(runDir, name)
	if err != nil {
		return NotRecorded, err
	}
	return StopRecorded(path, DefaultOps())
}

// ForgetNamed removes <runDir>/<name>.pid when it still records pid. A newer record
// written by another start is left in place. Call it after the child has exited.
func ForgetNamed(runDir, name string, pid int) error {
	path, err := PathFor(runDir, name)
	if err != nil {
		return err
	}
	Remove(path, pid)
	return nil
}
