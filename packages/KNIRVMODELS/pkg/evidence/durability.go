package evidence

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// faultHook is a test seam. It is called before each durable step with the step's name and
// the path it acts on, and a non-nil return stops that step as if the process had crashed
// right there. Production leaves it nil.
var faultHook func(step, path string) error

func fault(step, path string) error {
	if faultHook == nil {
		return nil
	}
	return faultHook(step, path)
}

// syncDir makes the directory entries under dir durable: creates, renames and removals.
// An fsync of a file does not cover its own name in the directory, so every publish
// that adds or removes a name needs this as well.
func syncDir(dir string) error {
	if err := fault("syncdir", dir); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		d.Close()
		return err
	}
	return d.Close()
}

// syncDirs makes every directory in dirs durable, in sorted order. It is the group commit
// for a batch of renames made by writeFileAtomicNoDirSync: one directory fsync per
// directory, instead of one per file.
func syncDirs(dirs map[string]bool) error {
	names := make([]string, 0, len(dirs))
	for d := range dirs {
		names = append(names, d)
	}
	sort.Strings(names)
	for _, d := range names {
		if err := syncDir(d); err != nil {
			return err
		}
	}
	return nil
}

// writeFileAtomic replaces path with data. A crash at any step leaves either the old
// file or the new one under path, never a mix: the data goes to a temp file in the same
// directory, the temp file is fsynced and renamed over path, and then the directory is
// fsynced so the rename itself survives a power cut.
func writeFileAtomic(path string, data []byte) (err error) {
	dir, err := writeFileAtomicNoDirSync(path, data)
	if err != nil {
		return err
	}
	return syncDir(dir)
}

// writeFileAtomicNoDirSync is writeFileAtomic up to and including the rename, without the
// final directory fsync. It returns the directory the new name was renamed into. The
// rename is not durable until that directory is synced (syncDir, or syncDirs for a batch),
// so nothing that cites the name may be published before then. The file content is still
// fsynced before the rename, as in writeFileAtomic.
func writeFileAtomicNoDirSync(path string, data []byte) (string, error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			tmp.Close()
			os.Remove(name)
		}
	}()
	if err = tmp.Chmod(0o640); err != nil {
		return "", err
	}
	if err = fault("write", path); err != nil {
		return "", err
	}
	if _, err = tmp.Write(data); err != nil {
		return "", err
	}
	if err = fault("sync", path); err != nil {
		return "", err
	}
	if err = tmp.Sync(); err != nil {
		return "", err
	}
	if err = fault("close", path); err != nil {
		return "", err
	}
	if err = tmp.Close(); err != nil {
		return "", err
	}
	if err = fault("rename", path); err != nil {
		return "", err
	}
	if err = os.Rename(name, path); err != nil {
		return "", err
	}
	renamed = true
	return dir, nil
}

// prepareSegDir readies dir for a fresh build. A COMPLETE left in it by an earlier,
// interrupted build is removed first, and that removal is made durable, so a rewrite that
// is torn cannot pass for a finished segment. The new directory entries are then durable.
func prepareSegDir(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, "COMPLETE")); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	return syncDir(filepath.Dir(dir))
}

// retireSegment removes a segment whose contents a durable merged segment already holds.
// COMPLETE goes first, and that removal is made durable before the rest of the directory
// is removed. So an interrupted retirement leaves a directory Open ignores, never one
// that still looks live.
func retireSegment(dir string) error {
	if err := fault("retire", dir); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, "COMPLETE")); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// segNumber returns N for a path whose base name is seg-N, or -1 for any other name.
func segNumber(path string) int {
	var n int
	if _, err := fmt.Sscanf(filepath.Base(path), "seg-%d", &n); err != nil {
		return -1
	}
	return n
}

// maxSegNumber is the highest N among the seg-N paths, complete or not; 0 when there are none.
func maxSegNumber(paths []string) int {
	max := 0
	for _, p := range paths {
		if n := segNumber(p); n > max {
			max = n
		}
	}
	return max
}

// segDirName is the directory name of segment n.
func segDirName(n int) string { return fmt.Sprintf("seg-%06d", n) }

// supersededSegments takes the roots of each loaded segment and reports, per segment,
// whether its roots are a proper subset of another loaded segment's roots. That is only
// a candidate test. Open never drops a segment on it: a root set can also come from a
// legitimate separate ingest, and dropping on it would hide data. Open logs candidates
// instead (see the upgrade rule in Open). An equal root set is never a candidate.
func supersededSegments(roots [][]string) []bool {
	sets := make([]map[string]bool, len(roots))
	for i, rs := range roots {
		sets[i] = rootSet(rs)
	}
	out := make([]bool, len(roots))
	for i := range sets {
		if len(sets[i]) == 0 {
			continue
		}
		for j := range sets {
			if i != j && properSubset(sets[i], sets[j]) {
				out[i] = true
				break
			}
		}
	}
	return out
}

func rootSet(rs []string) map[string]bool {
	m := make(map[string]bool, len(rs))
	for _, r := range rs {
		if r != "" {
			m[r] = true
		}
	}
	return m
}

// mergedIntoBy returns, for each source directory that a loaded segment names in its
// merged_from record, the name of the loaded segment that names it. Only an explicit record
// counts. A segment that names itself is ignored. A segment that some record names is itself
// merged away, so its own record is not used: its sources are covered by its successor's
// record, which lists them transitively. That also stops a cycle of records from dropping
// both segments. loaded[i] is the directory name of the segment whose record is mergedFrom[i].
func mergedIntoBy(loaded []string, mergedFrom [][]string) map[string]string {
	named := map[string]bool{}
	for i, srcs := range mergedFrom {
		for _, src := range srcs {
			if src != "" && src != loaded[i] {
				named[src] = true
			}
		}
	}
	out := map[string]string{}
	for i, srcs := range mergedFrom {
		if named[loaded[i]] {
			continue
		}
		for _, src := range srcs {
			if src != "" && src != loaded[i] {
				out[src] = loaded[i]
			}
		}
	}
	return out
}

func properSubset(a, b map[string]bool) bool {
	if len(a) >= len(b) {
		return false
	}
	for r := range a {
		if !b[r] {
			return false
		}
	}
	return true
}
