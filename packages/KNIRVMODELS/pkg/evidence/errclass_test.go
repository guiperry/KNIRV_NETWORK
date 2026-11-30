package evidence

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"testing"
)

// ErrorClass names the kind of error and never repeats its text, so a path in the error
// cannot reach a log line through it.
func TestErrorClassNeverCarriesText(t *testing.T) {
	const secretPath = "/srv/secret-index-dir/evidence_writes.jsonl"
	cases := []struct {
		err  error
		want string
	}{
		{nil, "none"},
		{fmt.Errorf("evidence: cannot open %s: %w", secretPath, fs.ErrNotExist), "not-found"},
		{&fs.PathError{Op: "open", Path: secretPath, Err: fs.ErrPermission}, "permission"},
		{&fs.PathError{Op: "open", Path: secretPath, Err: fmt.Errorf("other")}, "io"},
		{fmt.Errorf("wrapped: %w", ErrIndexLocked), "index-locked"},
		{ErrReadOnly, "read-only"},
		{json.Unmarshal([]byte("{"), new(map[string]any)), "bad-json"},
		{fmt.Errorf("document %q is too long", secretPath), "failed"},
	}
	for _, c := range cases {
		got := ErrorClass(c.err)
		if got != c.want {
			t.Errorf("ErrorClass(%v) = %q, want %q", c.err, got, c.want)
		}
		if strings.Contains(got, "/") || strings.Contains(got, "secret") {
			t.Errorf("ErrorClass leaked text: %q", got)
		}
	}
}
