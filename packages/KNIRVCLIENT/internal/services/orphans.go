package services

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// pidFileName is written in a service's data dir while its child runs (S-1 C2.5).
const pidFileName = "service.pid.json"

// pidRecord names the live child of one service.
type pidRecord struct {
	Service string `json:"service"`
	PID     int    `json:"pid"`
	Command string `json:"command"`
}

func pidRecordPath(s Service) string {
	return filepath.Join(s.DataDir, pidFileName)
}

// writePIDRecord records the live child so a later client start can find it.
// A service without a data dir keeps no record, so it gets no orphan cleanup.
func writePIDRecord(s Service, pid int) error {
	if s.DataDir == "" {
		return nil
	}
	b, err := json.Marshal(pidRecord{Service: s.Name, PID: pid, Command: s.Command})
	if err != nil {
		return err
	}
	return os.WriteFile(pidRecordPath(s), b, 0o600)
}

// removePIDRecord deletes the record once the service has finished for good.
func removePIDRecord(s Service) {
	if s.DataDir == "" {
		return
	}
	_ = os.Remove(pidRecordPath(s))
}

// CleanOrphans handles children that a previous client left running because it
// died before stopping them. Call it once at client start, before any Start.
// A recorded PID is signalled only while it is alive and its command line still
// names the recorded command, so a reused PID is never touched. It returns one
// line per record it acted on, for the log.
func (m *Manager) CleanOrphans() []string {
	m.mu.Lock()
	entries := make([]*entry, 0, len(m.entries))
	for _, e := range m.entries {
		entries = append(entries, e)
	}
	m.mu.Unlock()

	var report []string
	for _, e := range entries {
		s := e.svc
		if s.DataDir == "" {
			continue
		}
		b, err := os.ReadFile(pidRecordPath(s))
		if err != nil {
			continue // no record, nothing to clean
		}
		var rec pidRecord
		if err := json.Unmarshal(b, &rec); err != nil || rec.PID <= 0 {
			_ = os.Remove(pidRecordPath(s))
			report = append(report, fmt.Sprintf("%s: removed unreadable pid record", s.Name))
			continue
		}
		if !pidMatches(rec.PID, rec.Command) {
			_ = os.Remove(pidRecordPath(s))
			report = append(report, fmt.Sprintf("%s: pid %d is not ours any more; record removed", s.Name, rec.PID))
			continue
		}
		if err := killOrphan(rec.PID); err != nil {
			// Keep the record so the next start can retry.
			report = append(report, fmt.Sprintf("%s: could not kill orphan pid %d: %v", s.Name, rec.PID, err))
			continue
		}
		_ = os.Remove(pidRecordPath(s))
		report = append(report, fmt.Sprintf("%s: killed orphan pid %d", s.Name, rec.PID))
	}
	return report
}
