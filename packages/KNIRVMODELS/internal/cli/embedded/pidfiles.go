package embedded

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"

	"knirvmodels/internal/pidstop"
)

// WithAppDataDir returns env (os.Environ() when nil) with KNIRV_APP_DATA_DIR set to
// this CLI's app data dir. A pipeline child given this environment resolves the same
// pid record path that RecordPipelineStart wrote.
func WithAppDataDir(env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	dir, err := GetAppDataDir()
	if err != nil {
		return env
	}
	return append(env, "KNIRV_APP_DATA_DIR="+dir)
}

// PipelinePIDPath returns the pid file for a pipeline binary this CLI starts:
// <app data>/run/<bin>.pid. It uses the same app data dir as GetAppDataDir. bin must
// be a plain name: an empty name, "." or "..", or anything with a path separator, is
// rejected before the app data dir is touched.
func PipelinePIDPath(bin string) (string, error) {
	if err := pidstop.CheckName(bin); err != nil {
		return "", err
	}
	dir, err := GetAppDataDir()
	if err != nil {
		return "", err
	}
	return pidstop.PathFor(filepath.Join(dir, "run"), bin)
}

// RecordPipelineStart records the pid of a pipeline binary this process has just
// started directly. The recorded binary is cmd.Args[0], the exact argv[0] the
// child was started with, so the stop path can confirm identity in /proc.
func RecordPipelineStart(bin string, cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil || len(cmd.Args) == 0 {
		return errors.New("no started process to record")
	}
	path, err := PipelinePIDPath(bin)
	if err != nil {
		return err
	}
	return pidstop.Record(path, cmd.Process.Pid, cmd.Args[0])
}

// ForgetPipelineStart removes the pid record for bin once its process has exited.
// It leaves the file alone if it records a different pid.
func ForgetPipelineStart(bin string, pid int) {
	path, err := PipelinePIDPath(bin)
	if err != nil {
		return
	}
	pidstop.Remove(path, pid)
}
