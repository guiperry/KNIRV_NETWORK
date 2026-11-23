package evidence

import (
	"path/filepath"
	"testing"
)

// EvBatch: a deferred snapshot write must be ordered data fsync, then rename, then the
// directory fsync that makes the rename durable. The batch sync is only ever run after
// that, so an inverted order (directory synced before the file's own fsync) is a bug even
// when the directory is synced exactly once.
func TestBatchDirSyncFollowsDataFsync(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	events := recordSteps(t)
	dirs := map[string]bool{}
	d, err := s.putDeferred([]byte("a snapshot that is not yet durable"), dirs)
	if err != nil {
		t.Fatal(err)
	}
	if err := syncDirs(dirs); err != nil {
		t.Fatal(err)
	}
	p := s.path(d)
	dir := filepath.Dir(p)
	syncAt, renameAt, dirAt := -1, -1, -1
	for i, e := range *events {
		switch {
		case e.step == "sync" && e.path == p && syncAt < 0:
			syncAt = i
		case e.step == "rename" && e.path == p && renameAt < 0:
			renameAt = i
		case e.step == "syncdir" && e.path == dir && dirAt < 0:
			dirAt = i
		}
	}
	if syncAt < 0 || renameAt < 0 || dirAt < 0 {
		t.Fatalf("missing steps: sync=%d rename=%d syncdir=%d in %+v", syncAt, renameAt, dirAt, *events)
	}
	if !(syncAt < renameAt && renameAt < dirAt) {
		t.Fatalf("order must be data sync < rename < directory sync, got sync=%d rename=%d syncdir=%d", syncAt, renameAt, dirAt)
	}
}
