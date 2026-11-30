package evidence

import (
	"encoding/json"
	"errors"
	"io/fs"
)

// ErrorClass names the kind of an index error for a log line. It never returns the text
// of the error: an index error can name a filesystem path, and a write error can echo
// document content, and neither belongs in a daemon log. Unknown errors are "failed".
func ErrorClass(err error) string {
	if err == nil {
		return "none"
	}
	var syn *json.SyntaxError
	switch {
	case errors.Is(err, ErrIndexLocked):
		return "index-locked"
	case errors.Is(err, ErrReadOnly):
		return "read-only"
	case errors.Is(err, fs.ErrPermission):
		return "permission"
	case errors.Is(err, fs.ErrNotExist):
		return "not-found"
	case errors.Is(err, fs.ErrExist):
		return "exists"
	case errors.Is(err, fs.ErrClosed):
		return "closed"
	case errors.As(err, &syn):
		return "bad-json"
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return "io"
	}
	return "failed"
}
