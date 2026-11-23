package ledger

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Q91b V2: TruncateTornTailAt must refuse a log with no torn tail even when the
// offset it is given is 0, the value a clean log would produce. Without the
// no-torn-tail check, the offset check alone would pass here and cut the log to
// zero bytes.
func TestTruncateTornTailAtRefusesCleanLogAtOffsetZero(t *testing.T) {
	_, raw, _ := tornFixture(t)
	p := filepath.Join(t.TempDir(), "clean.json")
	if err := os.WriteFile(p, raw, 0600); err != nil {
		t.Fatal(err)
	}
	err := TruncateTornTailAt(p, 0)
	if err == nil || !strings.Contains(err.Error(), "no torn tail") {
		t.Fatalf("clean log must be refused as having no torn tail, got %v", err)
	}
	if got, rerr := os.ReadFile(p); rerr != nil || !bytes.Equal(got, raw) {
		t.Fatalf("clean log changed by a refused truncate: %d bytes, want %d (err %v)", len(got), len(raw), rerr)
	}
}

// Q91b m7: a CreateTemp failure before the rename installs nothing, so it must not
// wrap ErrListInstalled. The directory is made read-only so CreateTemp fails for
// real; the existing list must be untouched. Skipped as root, which ignores
// directory permissions.
func TestWriteLeafListCreateTempFailureDoesNotWrapErrListInstalled(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	path := fixtureLog(t)
	records, _, err := InspectLog(path)
	if err != nil {
		t.Fatal(err)
	}
	target := LeafListPath(path)
	before, berr := os.ReadFile(target)

	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0700) })

	err = WriteLeafList(path, records, true)
	os.Chmod(dir, 0700)
	if err == nil {
		t.Fatal("CreateTemp in a read-only directory must fail")
	}
	if !strings.Contains(err.Error(), "create temp leaf list") {
		t.Fatalf("want the CreateTemp failure, got %v", err)
	}
	if errors.Is(err, ErrListInstalled) {
		t.Fatalf("CreateTemp failure before the rename must not wrap ErrListInstalled, got %v", err)
	}
	after, aerr := os.ReadFile(target)
	if (berr == nil) != (aerr == nil) || !bytes.Equal(before, after) {
		t.Fatalf("existing leaf list changed by a failed write: before (%d bytes, %v) after (%d bytes, %v)",
			len(before), berr, len(after), aerr)
	}
}
