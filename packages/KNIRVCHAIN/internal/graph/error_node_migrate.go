package graph

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	pb "KNIRVCHAIN/internal/protocol/proto"
)

// ErrorNodeProtoMigrationMarker is the LevelDB key that records a completed
// migration. Its presence makes the tool refuse to run again.
const ErrorNodeProtoMigrationMarker = "migration:error_node_proto"

// errorNodeProtoMigrationMarkerValue is the value written under the marker.
var errorNodeProtoMigrationMarkerValue = []byte("error_node_proto:v1")

// maxExactJSONInt is 2^53. Integers with a larger magnitude cannot be carried
// exactly by google.protobuf.Struct (which stores numbers as float64).
const maxExactJSONInt = int64(1) << 53

// ErrErrorNodeMigrationAlreadyRun is returned when the marker is already present.
var ErrErrorNodeMigrationAlreadyRun = errors.New("error node proto migration already recorded; refusing to run twice")

// ErrErrorNodeMigrationIncomplete is returned when at least one row is corrupt,
// has an unknown status, or cannot be represented. In that case no row is
// written and no marker is recorded, so the tool exits non-zero.
var ErrErrorNodeMigrationIncomplete = errors.New("error node proto migration found rows it cannot convert; nothing was written")

// MigrateOptions controls one run of MigrateErrorNodeProto.
type MigrateOptions struct {
	// DryRun classifies every row and reports, but writes nothing and records no marker.
	DryRun bool
	// IsNotFound reports whether an error from the database's Get means the key
	// is absent. It is required because the marker check must tell "absent"
	// apart from "unreadable". The real cmd wires this to the LevelDB adapter.
	IsNotFound func(error) bool
}

// MigrationReport counts what one run found. Every row scanned falls into
// exactly one of Converted, Unchanged, Corrupt, UnknownStatus or Unrepresentable.
type MigrationReport struct {
	DryRun          bool
	Scanned         int
	Converted       int // legacy shape or normalised status/id: rewritten (or would be, in dry run)
	Unchanged       int // already canonical: no write
	Corrupt         int // not a decodable ErrorNode, or the id does not match the key
	UnknownStatus   int // status is not one of the canonical strings (no case folding)
	Unrepresentable int // context holds an integer above 2^53
	Written         int
	// Problems has one line per Corrupt, UnknownStatus or Unrepresentable row.
	// Nothing is skipped without a line here.
	Problems []string
}

type legacyAction int

const (
	actionUnchanged legacyAction = iota
	actionConvert
	actionCorrupt
	actionUnknownStatus
	actionUnrepresentable
)

type pendingErrorNodeWrite struct {
	key  []byte
	data []byte
}

// MigrateErrorNodeProto rewrites every error_node:<id> row from the legacy
// encoding/json shape (numeric failure_count and created_at) to the strict
// protojson shape used by StoreErrorNode, and normalises status.
//
// Behaviour:
//   - Refuses to run if the marker is present (idempotent: a second clean run is an error, not a no-op).
//   - Classifies all rows first. If any row is corrupt, has an unknown status, or cannot be
//     represented, it writes nothing, records no marker, and returns ErrErrorNodeMigrationIncomplete.
//   - Otherwise it writes only the rows that change, then records the marker.
//   - Does not touch ChromaDB. The mirrored metadata keys and value types are unchanged, so the
//     chroma copy already agrees with the rewritten rows.
//   - Holds the NodeStore write lock for the rewrite phase. Concurrent in-process writers wait.
//     Another process writing to the same LevelDB is not covered: run this offline.
func MigrateErrorNodeProto(ns *NodeStore, opts MigrateOptions) (*MigrationReport, error) {
	report := &MigrationReport{DryRun: opts.DryRun}
	if opts.IsNotFound == nil {
		return report, errors.New("MigrateOptions.IsNotFound is required")
	}

	// ListNodesByType takes its own read lock, so the list is taken before the write lock.
	ids, err := ns.ListNodesByType("error_node")
	if err != nil {
		return report, fmt.Errorf("list error nodes: %w", err)
	}
	sort.Strings(ids)

	ns.mutex.Lock()
	defer ns.mutex.Unlock()

	if _, err := ns.db.Get([]byte(ErrorNodeProtoMigrationMarker)); err == nil {
		return report, ErrErrorNodeMigrationAlreadyRun
	} else if !opts.IsNotFound(err) {
		return report, fmt.Errorf("read migration marker: %w", err)
	}

	var writes []pendingErrorNodeWrite
	for _, id := range ids {
		report.Scanned++
		key := errorNodeKey(id)

		raw, err := ns.db.Get(key)
		if err != nil {
			return report, fmt.Errorf("read error node %s: %w", id, err)
		}

		action, data, reason := classifyLegacyErrorNode(id, raw)
		switch action {
		case actionUnchanged:
			report.Unchanged++
		case actionConvert:
			report.Converted++
			writes = append(writes, pendingErrorNodeWrite{key: key, data: data})
		case actionCorrupt:
			report.Corrupt++
			report.Problems = append(report.Problems, fmt.Sprintf("%s: corrupt: %s", key, reason))
		case actionUnknownStatus:
			report.UnknownStatus++
			report.Problems = append(report.Problems, fmt.Sprintf("%s: unknown status: %s", key, reason))
		case actionUnrepresentable:
			report.Unrepresentable++
			report.Problems = append(report.Problems, fmt.Sprintf("%s: unrepresentable: %s", key, reason))
		}
	}

	if report.Corrupt+report.UnknownStatus+report.Unrepresentable > 0 {
		return report, ErrErrorNodeMigrationIncomplete
	}
	if opts.DryRun {
		return report, nil
	}

	for _, w := range writes {
		if err := ns.db.Put(w.key, w.data); err != nil {
			// Rows already written are in canonical form. A rerun converts only what is left.
			return report, fmt.Errorf("write %s: %w", w.key, err)
		}
		report.Written++
	}

	if err := ns.db.Put([]byte(ErrorNodeProtoMigrationMarker), errorNodeProtoMigrationMarkerValue); err != nil {
		return report, fmt.Errorf("record migration marker: %w", err)
	}
	return report, nil
}

// classifyLegacyErrorNode decides what to do with one raw row. It returns the
// action, the new bytes when the action is actionConvert, and a reason when the
// action is a problem.
func classifyLegacyErrorNode(id string, raw []byte) (legacyAction, []byte, string) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return actionCorrupt, nil, fmt.Sprintf("not a JSON object (%v)", err)
	}

	// Check context before the strict decode, because the decode would round large integers silently.
	if ctx, ok := fields["context"]; ok {
		unsafe, err := hasUnsafeInteger(ctx)
		if err != nil {
			return actionCorrupt, nil, "context: " + err.Error()
		}
		if unsafe {
			return actionUnrepresentable, nil, "context holds an integer above 2^53"
		}
	}

	var node pb.ErrorNode
	if err := protoJSONRead.Unmarshal(raw, &node); err != nil {
		return actionCorrupt, nil, err.Error()
	}

	idFilled := node.GetId() == ""
	if idFilled {
		node.Id = id
	}
	if node.GetId() != id {
		return actionCorrupt, nil, fmt.Sprintf("stored id %q does not match key", node.GetId())
	}

	status, err := EffectiveErrorNodeStatus(node.GetStatus())
	if err != nil {
		return actionUnknownStatus, nil, err.Error()
	}
	statusChanged := status != node.GetStatus()
	node.Status = status

	// A legacy row has numeric failure_count or created_at. Proto JSON writes these as strings.
	legacyShape := hasJSONNumber(fields, "failure_count") || hasJSONNumber(fields, "created_at")
	if !legacyShape && !statusChanged && !idFilled {
		return actionUnchanged, nil, ""
	}

	data, _, err := EncodeErrorNode(&node)
	if err != nil {
		return actionCorrupt, nil, err.Error()
	}
	return actionConvert, data, ""
}

// hasJSONNumber reports whether fields[key] is present as a JSON number, not a string or null.
func hasJSONNumber(fields map[string]json.RawMessage, key string) bool {
	raw, ok := fields[key]
	if !ok {
		return false
	}
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && (t[0] == '-' || (t[0] >= '0' && t[0] <= '9'))
}

// hasUnsafeInteger reports whether any integer literal in raw has a magnitude
// above 2^53. Literals with a fraction or an exponent are allowed: they are
// float64 values already.
func hasUnsafeInteger(raw json.RawMessage) (bool, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v interface{}
	if err := dec.Decode(&v); err != nil {
		return false, err
	}
	return walkUnsafeInteger(v), nil
}

func walkUnsafeInteger(v interface{}) bool {
	switch t := v.(type) {
	case json.Number:
		s := t.String()
		if strings.ContainsAny(s, ".eE") {
			return false
		}
		i, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return true // outside int64 altogether
		}
		return i > int64(maxExactJSONInt) || i < -int64(maxExactJSONInt)
	case map[string]interface{}:
		for _, x := range t {
			if walkUnsafeInteger(x) {
				return true
			}
		}
	case []interface{}:
		for _, x := range t {
			if walkUnsafeInteger(x) {
				return true
			}
		}
	}
	return false
}
