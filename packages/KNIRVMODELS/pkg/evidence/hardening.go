package evidence

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// maxLineBytes bounds one registry or witness line, including its newline. A longer
// line is an error. The old bufio.Scanner also stopped at its cap, but it dropped the
// rest of the file without saying so, and this reader never does.
const maxLineBytes = 16 << 20

var errLineTooLong = errors.New("line is longer than the registry line limit")

// lineFunc receives one non-blank line without its terminator. terminated is false only
// for a final line that ends without a newline, which is what a torn append leaves.
type lineFunc func(line []byte, terminated bool) error

// readLinesStrict streams path to f through a bufio.Reader. A missing file is empty.
// Read errors, over-long lines and callback errors are all returned; none is skipped.
func readLinesStrict(path string, f lineFunc) error {
	fh, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer fh.Close()
	return scanLines(path, fh, f)
}

func scanLines(name string, r io.Reader, f lineFunc) error {
	br := bufio.NewReaderSize(r, 1<<20)
	for lineNo := 1; ; lineNo++ {
		raw, terminated, err := readBoundedLine(br)
		if errors.Is(err, errLineTooLong) {
			return fmt.Errorf("evidence: %s line %d: %w", name, lineNo, err)
		}
		if err != nil {
			return fmt.Errorf("evidence: read %s line %d: %w", name, lineNo, err)
		}
		if len(raw) == 0 {
			return nil
		}
		line := trimTerminator(raw)
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if err := f(line, terminated); err != nil {
			return fmt.Errorf("evidence: %s line %d: %w", name, lineNo, err)
		}
	}
}

// readBoundedLine returns the next physical line (with its newline if it has one). It
// returns an empty slice at end of input and errLineTooLong past maxLineBytes.
func readBoundedLine(br *bufio.Reader) (raw []byte, terminated bool, err error) {
	var buf []byte
	for {
		chunk, rerr := br.ReadSlice('\n')
		if len(buf)+len(chunk) > maxLineBytes {
			return nil, false, errLineTooLong
		}
		buf = append(buf, chunk...)
		switch {
		case rerr == nil:
			return buf, true, nil
		case errors.Is(rerr, bufio.ErrBufferFull):
			continue
		case errors.Is(rerr, io.EOF):
			return buf, false, nil
		default:
			return nil, false, rerr
		}
	}
}

// trimTerminator drops one trailing "\n" and then one "\r", as bufio.ScanLines does.
func trimTerminator(raw []byte) []byte {
	b := raw
	if n := len(b); n > 0 && b[n-1] == '\n' {
		b = b[:n-1]
	}
	if n := len(b); n > 0 && b[n-1] == '\r' {
		b = b[:n-1]
	}
	return b
}

// tornTail is the unfinished final append: the bytes after the last newline. It is nil
// when data is empty or ends with a newline.
func tornTail(data []byte) []byte {
	tail := data[bytes.LastIndexByte(data, '\n')+1:]
	if len(tail) == 0 {
		return nil
	}
	return tail
}

// cutTornTail handles an unfinished final append in a line-oriented file opened O_RDWR.
// A tail that is valid JSON is a complete record that lost only its newline, so it is
// kept. Any other tail is a torn write: its bytes are copied to <file>.torn first, then
// truncated away, so later appends cannot glue onto it. It reports whether it cut anything.
func cutTornTail(f *os.File) (bool, error) {
	data, err := os.ReadFile(f.Name())
	if err != nil {
		return false, err
	}
	tail := tornTail(data)
	if len(tail) == 0 || json.Valid(tail) {
		return false, nil
	}
	side, err := os.OpenFile(f.Name()+".torn", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640)
	if err != nil {
		return false, err
	}
	if _, err := side.Write(append(append([]byte{}, tail...), '\n')); err != nil {
		side.Close()
		return false, err
	}
	if err := side.Sync(); err != nil {
		side.Close()
		return false, err
	}
	if err := side.Close(); err != nil {
		return false, err
	}
	if err := f.Truncate(int64(len(data) - len(tail))); err != nil {
		return false, err
	}
	return true, f.Sync()
}

// appendLineTo writes line and a newline to f, which must be opened O_RDWR|O_APPEND.
// It first makes sure the file ends on a line boundary (see cutTornTail).
func appendLineTo(f *os.File, line []byte) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	prefix := []byte{}
	if st.Size() > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], st.Size()-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			cut, err := cutTornTail(f)
			if err != nil {
				return err
			}
			if !cut {
				prefix = []byte{'\n'}
			}
		}
	}
	out := append(prefix, line...)
	out = append(out, '\n')
	_, err = f.Write(out)
	return err
}

// hitKey scopes a duplicate check to one tier. The same span id in two tiers is two
// hits on purpose: tiers are never merged (see Tier).
type hitKey struct {
	tier   Tier
	spanID string
}

// firstInTier records (tier, spanID) in seen and reports whether it was new. Duplicates
// are dropped before they are appended, so they do not use up the rerank cap.
func firstInTier(seen map[hitKey]bool, tier Tier, spanID string) bool {
	k := hitKey{tier, spanID}
	if seen[k] {
		return false
	}
	seen[k] = true
	return true
}
