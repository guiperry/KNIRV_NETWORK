package nrvtrainer

import (
	"context"
	"testing"
)

func TestDatasetVersionOrderIndependent(t *testing.T) {
	a := []Record{{ID: "r2", Payload: []byte("b")}, {ID: "r1", Payload: []byte("a")}}
	b := []Record{{ID: "r1", Payload: []byte("a")}, {ID: "r2", Payload: []byte("b")}}
	if DatasetVersion(a) != DatasetVersion(b) {
		t.Fatal("version depends on record order")
	}
	if len(DatasetVersion(a)) != 64 {
		t.Fatalf("want 64 hex chars, got %d", len(DatasetVersion(a)))
	}
}

func TestDatasetVersionChangesOnContent(t *testing.T) {
	base := []Record{{ID: "r1", Payload: []byte("a")}}
	v := DatasetVersion(base)
	if v == DatasetVersion([]Record{{ID: "r1", Payload: []byte("b")}}) {
		t.Fatal("payload change not reflected")
	}
	if v == DatasetVersion([]Record{{ID: "r2", Payload: []byte("a")}}) {
		t.Fatal("ID change not reflected")
	}
	if v == DatasetVersion(append(base, Record{ID: "r3", Payload: []byte("c")})) {
		t.Fatal("record count change not reflected")
	}
}

// Length prefixes stop ("ab","c") and ("a","bc") from hashing alike.
func TestDatasetVersionNoConcatenationCollision(t *testing.T) {
	x := DatasetVersion([]Record{{ID: "ab", Payload: []byte("c")}})
	y := DatasetVersion([]Record{{ID: "a", Payload: []byte("bc")}})
	if x == y {
		t.Fatal("ID/payload boundary collision")
	}
}

func TestTrainGatedRecordsDatasetVersion(t *testing.T) {
	r := NewRegistry()
	recs := mkRecords(200, "ds")
	if _, err := r.TrainGated(context.Background(), "ds", recs, fixedTrainer("a1"),
		scoreMap(map[string]float64{"a1": 0.8})); err != nil {
		t.Fatal(err)
	}
	if got := r.DatasetVersionOf("a1"); got != DatasetVersion(recs) {
		t.Fatalf("recorded version %q, want %q", got, DatasetVersion(recs))
	}
}

func TestDatasetVersionPersistsAndDeleteClears(t *testing.T) {
	dir := t.TempDir()
	r, err := NewPersistentRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	recs := mkRecords(200, "ds")
	if _, err := r.TrainGated(context.Background(), "ds", recs, fixedTrainer("a1"),
		scoreMap(map[string]float64{"a1": 0.8})); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewPersistentRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.DatasetVersionOf("a1") != DatasetVersion(recs) {
		t.Fatal("version lost across reopen")
	}
	if _, err := reopened.DeleteDataset("ds"); err != nil {
		t.Fatal(err)
	}
	if reopened.DatasetVersionOf("a1") != "" {
		t.Fatal("version kept after dataset delete")
	}
}

// Duplicate IDs with different payloads must hash the same in either input order.
func TestDatasetVersionDuplicateIDsOrderIndependent(t *testing.T) {
	a := []Record{{ID: "r1", Payload: []byte("x")}, {ID: "r1", Payload: []byte("y")}, {ID: "r0", Payload: []byte("z")}}
	b := []Record{{ID: "r0", Payload: []byte("z")}, {ID: "r1", Payload: []byte("y")}, {ID: "r1", Payload: []byte("x")}}
	if DatasetVersion(a) != DatasetVersion(b) {
		t.Fatal("duplicate-ID version depends on input order")
	}
}
