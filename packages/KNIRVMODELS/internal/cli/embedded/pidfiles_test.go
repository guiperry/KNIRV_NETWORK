package embedded

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"knirvmodels/internal/pidstop"
)

// setAppDir points the app data dir at a fresh temp dir for this test only.
func setAppDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("KNIRV_APP_DATA_DIR", dir)
	return dir
}

// ownCmd describes a child whose pid is this test process. Nothing is ever
// signalled: RecordPipelineStart only reads /proc for the pid's start time.
func ownCmd(argv0 string) *exec.Cmd {
	return &exec.Cmd{Args: []string{argv0}, Process: &os.Process{Pid: os.Getpid()}}
}

func TestPipelinePIDPathRejectsBadNames(t *testing.T) {
	setAppDir(t)
	for _, bin := range []string{"", ".", "..", "/", "../x", "a/b"} {
		if _, err := PipelinePIDPath(bin); err == nil {
			t.Fatalf("PipelinePIDPath(%q) accepted, want error", bin)
		}
	}
}

func TestPipelinePIDPathUsesAppDataRun(t *testing.T) {
	dir := setAppDir(t)
	got, err := PipelinePIDPath("data-mapper")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "run", "data-mapper.pid"); got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}
}

func TestRecordPipelineStartWritesOwnRecord(t *testing.T) {
	dir := setAppDir(t)
	argv0 := "/opt/knirv/bin/data-mapper"
	if err := RecordPipelineStart("data-mapper", ownCmd(argv0)); err != nil {
		t.Fatalf("RecordPipelineStart: %v", err)
	}
	path := filepath.Join(dir, "run", "data-mapper.pid")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("record not written: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) != 4 || lines[0] != strconv.Itoa(os.Getpid()) || lines[1] != argv0 {
		t.Fatalf("record lines = %q", lines)
	}
	ForgetPipelineStart("data-mapper", os.Getpid())
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("ForgetPipelineStart with the recorded pid kept the file")
	}
}

func TestRecordPipelineStartRejectsMissingProcess(t *testing.T) {
	setAppDir(t)
	cases := map[string]*exec.Cmd{
		"nil cmd":    nil,
		"no process": {Args: []string{"/x/data-mapper"}},
		"no argv":    {Process: &os.Process{Pid: os.Getpid()}},
	}
	for name, cmd := range cases {
		if err := RecordPipelineStart("data-mapper", cmd); err == nil {
			t.Fatalf("%s accepted, want error", name)
		}
	}
}

func TestForgetPipelineStartKeepsOtherPid(t *testing.T) {
	dir := setAppDir(t)
	if err := RecordPipelineStart("data-mapper", ownCmd("/opt/knirv/bin/data-mapper")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "run", "data-mapper.pid")
	ForgetPipelineStart("data-mapper", os.Getpid()+1)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("ForgetPipelineStart with another pid removed the record: %v", err)
	}
	ForgetPipelineStart("data-mapper", os.Getpid())
}

func TestForgetPipelineStartRejectsBadNameWithoutTouchingDisk(t *testing.T) {
	dir := setAppDir(t)
	ForgetPipelineStart("../data-mapper", os.Getpid())
	if _, err := os.Stat(filepath.Join(dir, "run")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("bad name created or touched the run dir: %v", err)
	}
}

func TestWithAppDataDirSetsVariable(t *testing.T) {
	dir := setAppDir(t)
	env := WithAppDataDir([]string{"A=1"})
	if env[0] != "A=1" {
		t.Fatalf("existing entries dropped: %v", env)
	}
	last := ""
	for _, kv := range env {
		if strings.HasPrefix(kv, "KNIRV_APP_DATA_DIR=") {
			last = kv
		}
	}
	if last != "KNIRV_APP_DATA_DIR="+dir {
		t.Fatalf("KNIRV_APP_DATA_DIR = %q, want %q", last, dir)
	}
}

func TestPipelinePIDPathMatchesPidstopPath(t *testing.T) {
	dir := setAppDir(t)
	got, err := PipelinePIDPath("data-encoder")
	if err != nil {
		t.Fatal(err)
	}
	want, err := pidstop.PathFor(filepath.Join(dir, "run"), "data-encoder")
	if err != nil || got != want {
		t.Fatalf("got %q, want %q (%v)", got, want, err)
	}
}
