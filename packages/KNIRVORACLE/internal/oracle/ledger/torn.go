package ledger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
)

// A torn tail is the final non-empty line of the state log when that line cannot
// be decoded as a record or a batch frame. It is what a crash during a write
// leaves behind. Startup loads the complete records before it and marks the log
// broken. Only an operator truncation (TruncateTornTailAt) removes it.

// tailMissingNewline reports whether the state log at path is non-empty and its
// last byte is not '\n'. A missing file or an empty file is not missing a newline.
// It never writes.
func tailMissingNewline(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("ledger: read tail of %s: %w", path, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, fmt.Errorf("ledger: stat %s: %w", path, err)
	}
	if st.Size() == 0 {
		return false, nil
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], st.Size()-1); err != nil {
		return false, fmt.Errorf("ledger: read last byte of %s: %w", path, err)
	}
	return last[0] != '\n', nil
}

// lineDecodes reports whether one log line decodes as a record or a batch frame.
// It does not check integrity; readRecords does that for every decodable line.
func lineDecodes(raw []byte) bool {
	var r Record
	if err := json.Unmarshal(raw, &r); err == nil && r.Kind != "" {
		return true
	}
	var frame BatchFrame
	return json.Unmarshal(raw, &frame) == nil
}

// TornTailOffset reports whether the state log at path ends in an undecodable
// line. When it does, it returns the byte offset where that line starts, so that
// truncating the file to offset removes exactly the torn line and nothing before
// it. A missing log, an empty log and a log whose last line decodes are not torn.
// It never writes.
func TornTailOffset(path string) (offset int64, torn bool, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("ledger: read %s: %w", path, err)
	}
	// Split the way readRecords does: lines end at '\n', a trailing '\r' is not
	// part of the line, and empty lines are skipped.
	var last []byte
	lastStart := int64(-1)
	for pos := 0; pos < len(data); {
		line := data[pos:]
		next := len(data)
		if i := bytes.IndexByte(line, '\n'); i >= 0 {
			line = line[:i]
			next = pos + i + 1
		}
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if len(line) > 0 {
			last = line
			lastStart = int64(pos)
		}
		pos = next
	}
	if lastStart < 0 || lineDecodes(last) {
		return 0, false, nil
	}
	return lastStart, true, nil
}

// TruncateTornTailAt cuts the state log at path back to offset, which must be the
// start of its torn final line as reported by TornTailOffset. It re-checks that
// the file is still torn at that offset, so a log that changed since it was
// verified is refused rather than cut. The caller must have backed the file up
// first, and must have checked that no node is writing to it. The file is fsynced
// after the cut. No complete record is ever removed: the cut point is the torn
// line's own start.
func TruncateTornTailAt(path string, offset int64) error {
	nowOffset, torn, err := TornTailOffset(path)
	if err != nil {
		return err
	}
	if !torn {
		return fmt.Errorf("ledger: %s has no torn tail; nothing truncated", path)
	}
	if nowOffset != offset {
		return fmt.Errorf("ledger: torn tail of %s moved from byte %d to %d; nothing truncated", path, offset, nowOffset)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("ledger: open %s for truncate: %w", path, err)
	}
	if err := f.Truncate(offset); err != nil {
		f.Close()
		return fmt.Errorf("ledger: truncate %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("ledger: fsync truncated %s: %w", path, err)
	}
	return f.Close()
}
