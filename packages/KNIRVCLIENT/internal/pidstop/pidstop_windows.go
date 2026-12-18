//go:build windows

// Package pidstop provides a conservative Windows compatibility layer.
// Persisted PIDs are never killed on Windows because the standard library
// cannot prove process identity after PID reuse as the Unix /proc
// implementation does. Callers retain direct exec.Cmd ownership while records
// remain useful for idempotent cleanup.
package pidstop

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const FileMode fs.FileMode = 0600
const Grace = 3 * time.Second

type Outcome int

const (
	NotRecorded Outcome = iota
	Invalid
	Stale
	Stopped
	Killed
	Refused
)

type Ops struct {
	Signal    func(pid int, sig syscall.Signal) error
	Argv0     func(pid int) (argv0 string, ok bool)
	StartTime func(pid int) (start uint64, ok bool)
	Sleep     func(time.Duration)
}

func DefaultOps() Ops { return Ops{Sleep: time.Sleep} }

func CheckName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("pidstop: invalid pid record name %q", name)
	}
	return nil
}

func PathFor(runDir, name string) (string, error) {
	if err := CheckName(name); err != nil {
		return "", err
	}
	if !filepath.IsAbs(runDir) {
		return "", fmt.Errorf("pidstop: run dir %q is not an absolute path", runDir)
	}
	return filepath.Join(runDir, name+".pid"), nil
}

func Record(path string, pid int, binary string) error {
	if pid <= 1 || binary == "" || strings.ContainsAny(binary, "\n\x00") {
		return errors.New("pidstop: invalid child record")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(fmt.Sprintf("%d\n%s\n", pid, binary)), FileMode)
}

func Remove(path string, _ int) { _ = os.Remove(path) }

func RecordCmd(runDir, name string, cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil || len(cmd.Args) == 0 {
		return errors.New("pidstop: RecordCmd needs a started command")
	}
	path, err := PathFor(runDir, name)
	if err != nil {
		return err
	}
	return Record(path, cmd.Process.Pid, cmd.Args[0])
}

func RecordSelf(runDir, name string) error {
	path, err := PathFor(runDir, name)
	if err != nil {
		return err
	}
	return Record(path, os.Getpid(), os.Args[0])
}

func StopRecorded(path string, _ Ops) (Outcome, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return NotRecorded, nil
	} else if err != nil {
		return Invalid, err
	}
	_ = os.Remove(path)
	return Stale, nil
}

func StopNamed(runDir, name string) (Outcome, error) {
	path, err := PathFor(runDir, name)
	if err != nil {
		return NotRecorded, err
	}
	return StopRecorded(path, DefaultOps())
}

func ForgetNamed(runDir, name string, pid int) error {
	path, err := PathFor(runDir, name)
	if err != nil {
		return err
	}
	Remove(path, pid)
	return nil
}
