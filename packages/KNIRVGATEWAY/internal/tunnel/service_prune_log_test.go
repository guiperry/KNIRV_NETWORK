package tunnel

import (
	"fmt"
	"net"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func observedPruneService(t *testing.T) (*Service, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	return &Service{logger: zap.New(core)}, logs
}

func isolatedConnectionRegistry(t *testing.T) {
	t.Helper()
	connectionRegistryMu.Lock()
	saved := connectionRegistry
	connectionRegistry = make(map[string]*ConnectionInfo)
	connectionRegistryMu.Unlock()
	t.Cleanup(func() {
		connectionRegistryMu.Lock()
		connectionRegistry = saved
		connectionRegistryMu.Unlock()
	})
}

func pruneSummaryEntry(t *testing.T, logs *observer.ObservedLogs) observer.LoggedEntry {
	t.Helper()
	entries := logs.FilterMessage("Connection pruning completed").All()
	if len(entries) != 1 {
		t.Fatalf("got %d pruning summary entries; want 1", len(entries))
	}
	return entries[0]
}

func assertPruneSummaryFields(t *testing.T, entry observer.LoggedEntry, active, pruned, skipped int) {
	t.Helper()
	fields := entry.ContextMap()
	for key, want := range map[string]int{"active": active, "pruned": pruned, "skipped": skipped} {
		if got := fmt.Sprint(fields[key]); got != fmt.Sprint(want) {
			t.Errorf("summary field %s = %s; want %d", key, got, want)
		}
	}
}

func TestPruneNoOpLogsAtDebugOnly(t *testing.T) {
	isolatedConnectionRegistry(t)
	connectionRegistryMu.Lock()
	connectionRegistry["active"] = &ConnectionInfo{Type: "regular", LastSeen: time.Now()}
	connectionRegistryMu.Unlock()

	s, logs := observedPruneService(t)
	s.pruneInactiveConnections()

	for _, entry := range logs.All() {
		if entry.Level >= zapcore.InfoLevel {
			t.Errorf("no-op prune logged at %s: %s", entry.Level, entry.Message)
		}
	}
	if got := logs.FilterMessage("Running inactive connection pruning").Len(); got != 1 {
		t.Errorf("got %d start entries; want 1", got)
	}
	assertPruneSummaryFields(t, pruneSummaryEntry(t, logs), 1, 0, 0)
}

func TestPruneWithPrunedConnectionLogsAtInfo(t *testing.T) {
	isolatedConnectionRegistry(t)
	connectionRegistryMu.Lock()
	connectionRegistry["stale"] = &ConnectionInfo{Type: "regular", LastSeen: time.Now().Add(-2 * time.Hour)}
	connectionRegistryMu.Unlock()

	s, logs := observedPruneService(t)
	s.pruneInactiveConnections()

	if got := pruneSummaryEntry(t, logs).Level; got != zapcore.InfoLevel {
		t.Errorf("summary level = %s; want info", got)
	}
	startEntries := logs.FilterMessage("Running inactive connection pruning").All()
	if len(startEntries) != 1 || startEntries[0].Level != zapcore.InfoLevel {
		t.Errorf("got %d start entries with levels %v; want one info entry", len(startEntries), startEntries)
	}
	assertPruneSummaryFields(t, pruneSummaryEntry(t, logs), 0, 1, 0)
}

func TestPruneWithSkippedCriticalConnectionLogsAtInfo(t *testing.T) {
	isolatedConnectionRegistry(t)
	client, server := net.Pipe()
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})
	connectionRegistryMu.Lock()
	connectionRegistry["bootnode"] = &ConnectionInfo{Type: "bootnode", LastSeen: time.Now().Add(-2 * time.Hour), Socket: client}
	connectionRegistryMu.Unlock()

	s, logs := observedPruneService(t)
	s.pruneInactiveConnections()

	if got := pruneSummaryEntry(t, logs).Level; got != zapcore.InfoLevel {
		t.Errorf("summary level = %s; want info", got)
	}
	assertPruneSummaryFields(t, pruneSummaryEntry(t, logs), 0, 0, 1)
}

func TestPruneSummaryReportsExactCounts(t *testing.T) {
	isolatedConnectionRegistry(t)
	client, server := net.Pipe()
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})
	connectionRegistryMu.Lock()
	connectionRegistry["active"] = &ConnectionInfo{Type: "regular", LastSeen: time.Now()}
	connectionRegistry["active-2"] = &ConnectionInfo{Type: "regular", LastSeen: time.Now()}
	connectionRegistry["stale"] = &ConnectionInfo{Type: "regular", LastSeen: time.Now().Add(-2 * time.Hour)}
	connectionRegistry["bootnode"] = &ConnectionInfo{Type: "bootnode", LastSeen: time.Now().Add(-2 * time.Hour), Socket: client}
	connectionRegistryMu.Unlock()

	s, logs := observedPruneService(t)
	s.pruneInactiveConnections()

	assertPruneSummaryFields(t, pruneSummaryEntry(t, logs), 2, 1, 1)
}
