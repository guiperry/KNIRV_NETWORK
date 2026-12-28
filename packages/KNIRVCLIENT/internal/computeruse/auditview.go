package computeruse

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ReadAudit returns the newest audit events from the JSON-lines file at path,
// newest first, at most limit. Malformed lines are skipped. A missing file is an
// empty log, not an error. The file is read-only here.
func ReadAudit(path string, limit int) ([]Event, error) {
	if limit <= 0 {
		return nil, errors.New("computeruse: audit limit must be positive")
	}
	fh, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer fh.Close()

	ring := make([]Event, 0, limit)
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		if len(ring) == limit {
			ring = ring[1:]
		}
		ring = append(ring, e)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(ring)-1; i < j; i, j = i+1, j-1 {
		ring[i], ring[j] = ring[j], ring[i]
	}
	return ring, nil
}

// Line renders one event for the audit viewer. It carries ids, risk class and
// reason only, the same fields the log stores. No argument bytes.
func (e Event) Line() string {
	parts := []string{
		e.Time.UTC().Format("2006-01-02 15:04:05Z"),
		e.Kind,
	}
	if e.App != "" || e.Action != "" {
		parts = append(parts, fmt.Sprintf("%s/%s", e.App, e.Action))
	}
	if e.Risk != "" {
		parts = append(parts, "risk="+string(e.Risk))
	}
	if e.Requester != "" {
		parts = append(parts, "by="+e.Requester)
	}
	if e.Reason != "" {
		parts = append(parts, "("+e.Reason+")")
	}
	return strings.Join(parts, "  ")
}
