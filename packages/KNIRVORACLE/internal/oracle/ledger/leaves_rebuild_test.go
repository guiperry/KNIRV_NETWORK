package ledger

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureLog(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state_log.json")
	lg, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := lg.Append("a", map[string]int{"v": 1}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := lg.AppendBatch([]BatchEntry{{Kind: "b", Payload: 2}, {Kind: "c", Payload: 3}}); err != nil {
		t.Fatalf("batch: %v", err)
	}
	lg.Close()
	// Simulate a pre-PI_R2 node: a state log with no leaf list.
	if err := os.Remove(LeafListPath(path)); err != nil {
		t.Fatalf("remove leaf list: %v", err)
	}
	return path
}

func TestInspectLogCountsBatchRecordsAndLeavesNoFileBehind(t *testing.T) {
	path := fixtureLog(t)
	before, _ := os.ReadDir(filepath.Dir(path))
	records, torn, err := InspectLog(path)
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if torn {
		t.Fatal("clean log reported torn")
	}
	if len(records) != 3 {
		t.Fatalf("want 3 expanded records, got %d", len(records))
	}
	after, _ := os.ReadDir(filepath.Dir(path))
	if len(before) != len(after) {
		t.Fatal("inspection must not create files")
	}
}

func TestInspectLogRejectsTamperedRecord(t *testing.T) {
	path := fixtureLog(t)
	raw, _ := os.ReadFile(path)
	tampered := strings.Replace(string(raw), `"v":1`, `"v":9`, 1)
	if tampered == string(raw) {
		t.Fatal("fixture edit did not apply")
	}
	if err := os.WriteFile(path, []byte(tampered), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InspectLog(path); err == nil {
		t.Fatal("tampered log must be refused")
	}
}

func TestInspectLogReportsTornTail(t *testing.T) {
	path := fixtureLog(t)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"seq":4,"kind":"x","pay`)
	f.Close()
	_, torn, err := InspectLog(path)
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if !torn {
		t.Fatal("undecodable final line must be reported as torn")
	}
}

func TestWriteLeafListMatchesStartupCheckAndRefusesOverwriteByDefault(t *testing.T) {
	path := fixtureLog(t)
	records, _, err := InspectLog(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteLeafList(path, records, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	lg, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer lg.Close()
	if err := lg.VerifyLeafList(); err != nil {
		t.Fatalf("written list must verify at startup: %v", err)
	}
	if lg.Broken() {
		t.Fatal("ledger must not be broken after rebuild")
	}
	if err := WriteLeafList(path, records, false); err == nil {
		t.Fatal("existing list must not be overwritten without replaceExisting")
	}
}

func TestStaleTempLeafFileIsNotTheLeafList(t *testing.T) {
	path := fixtureLog(t)
	stale := LeafListPath(path) + ".tmp-crashed"
	if err := os.WriteFile(stale, []byte("garbage\n"), 0600); err != nil {
		t.Fatal(err)
	}
	lg, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer lg.Close()
	if err := lg.VerifyLeafList(); err == nil {
		t.Fatal("a temp file must not satisfy the leaf-list check")
	}
}

// R3: a directory fsync that fails after the rename must report that the list is
// installed (ErrListInstalled), so the caller can roll it back. A failure before
// the rename must not carry that sentinel.
func TestPostRenameDirFsyncFailureWrapsErrListInstalled(t *testing.T) {
	path := fixtureLog(t)
	records, _, err := InspectLog(path)
	if err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected fsync failure")
	saved := fsyncDirFn
	fsyncDirFn = func(*os.File) error { return injected }
	t.Cleanup(func() { fsyncDirFn = saved })

	err = WriteLeafList(path, records, false)
	if !errors.Is(err, ErrListInstalled) || !errors.Is(err, injected) {
		t.Fatalf("post-rename failure must wrap ErrListInstalled and the cause, got %v", err)
	}
	if got, rerr := os.ReadFile(LeafListPath(path)); rerr != nil || len(got) == 0 {
		t.Fatalf("the list is installed when the post-rename error is returned: %v", rerr)
	}

	// Before the rename: the list already exists and replace is false, so nothing
	// is installed and the error must not claim it was.
	err = WriteLeafList(path, records, false)
	if err == nil || errors.Is(err, ErrListInstalled) {
		t.Fatalf("pre-rename refusal must not wrap ErrListInstalled, got %v", err)
	}
}

// N-1: a rename failure before anything is installed must not claim that the
// list is installed. The target is a non-empty directory, so the rename fails
// and the directory must be left as it was.
func TestPreRenameFailureOverDirectoryDoesNotWrapErrListInstalled(t *testing.T) {
	path := fixtureLog(t)
	records, _, err := InspectLog(path)
	if err != nil {
		t.Fatal(err)
	}
	target := LeafListPath(path)
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(target, "keep")
	if err := os.WriteFile(keep, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}

	err = WriteLeafList(path, records, true)
	if err == nil {
		t.Fatal("rename over a non-empty directory must fail")
	}
	if errors.Is(err, ErrListInstalled) {
		t.Fatalf("pre-rename failure must not wrap ErrListInstalled, got %v", err)
	}
	fi, serr := os.Stat(target)
	if serr != nil || !fi.IsDir() {
		t.Fatalf("target must still be a directory, stat: %v", serr)
	}
	if got, rerr := os.ReadFile(keep); rerr != nil || string(got) != "x" {
		t.Fatalf("directory contents must be unchanged: %q, %v", got, rerr)
	}
	entries, _ := os.ReadDir(target)
	if len(entries) != 1 {
		t.Fatalf("directory must still hold only the original file, got %d entries", len(entries))
	}
}

// N-2: an open of the directory after the rename fails. The list is already
// installed, so the error must wrap ErrListInstalled and the cause.
func TestPostRenameDirOpenFailureWrapsErrListInstalled(t *testing.T) {
	path := fixtureLog(t)
	records, _, err := InspectLog(path)
	if err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected open failure")
	saved := openDirFn
	openDirFn = func(string) (*os.File, error) { return nil, injected }
	t.Cleanup(func() { openDirFn = saved })

	err = WriteLeafList(path, records, false)
	if !errors.Is(err, ErrListInstalled) || !errors.Is(err, injected) {
		t.Fatalf("post-rename open failure must wrap ErrListInstalled and the cause, got %v", err)
	}
	if got, rerr := os.ReadFile(LeafListPath(path)); rerr != nil || len(got) == 0 {
		t.Fatalf("the list is installed when the post-rename error is returned: %v", rerr)
	}
}
