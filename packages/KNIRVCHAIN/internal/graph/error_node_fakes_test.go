package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"KNIRVCHAIN/internal/database"
	pb "KNIRVCHAIN/internal/protocol/proto"
)

// fakeKV is an in-memory database.LevelDBManager for tests. It is the only
// stand-in for LevelDB in this package; no real database is opened.
type fakeKV struct {
	mu     sync.Mutex
	rows   map[string][]byte
	puts   int
	getErr map[string]error // optional: Get returns this error for the key
}

var errFakeNotFound = errors.New("fake: key not found")

// errFakeUnsupported is returned by interface methods the tests never reach.
// They fail loudly instead of pretending to work.
var errFakeUnsupported = errors.New("fake: method not implemented for tests")

// Compile-time guards: if a real interface in internal/database gains a method,
// or a fake drifts from it, this package fails to build instead of failing at
// runtime (or, as in the first D3-4 draft, not building its tests at all).
var (
	_ database.LevelDBManager   = (*fakeKV)(nil)
	_ database.ChromemDBManager = (*fakeChroma)(nil)
	_ database.Iterator         = (*fakeIter)(nil)
	_ database.Batch            = (*fakeBatch)(nil)
)

func newFakeKV() *fakeKV {
	return &fakeKV{rows: map[string][]byte{}, getErr: map[string]error{}}
}

func isFakeNotFound(err error) bool { return errors.Is(err, errFakeNotFound) }

func (f *fakeKV) Put(key, value []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts++
	f.rows[string(key)] = append([]byte(nil), value...)
	return nil
}

func (f *fakeKV) Get(key []byte) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, ok := f.getErr[string(key)]; ok {
		return nil, err
	}
	v, ok := f.rows[string(key)]
	if !ok {
		return nil, errFakeNotFound
	}
	return append([]byte(nil), v...), nil
}

func (f *fakeKV) Close() error { return nil }

func (f *fakeKV) Delete(key []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.rows, string(key))
	return nil
}

func (f *fakeKV) Has(key []byte) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.rows[string(key)]
	return ok, nil
}

func (f *fakeKV) NewBatch() database.Batch { return &fakeBatch{} }

func (f *fakeKV) WriteBatch(batch database.Batch) error { return errFakeUnsupported }

func (f *fakeKV) CompactRange(start, limit []byte) error { return nil }

func (f *fakeKV) GetProperty(property string) (string, error) { return "", errFakeUnsupported }

func (f *fakeKV) NewIterator(prefix []byte) database.Iterator {
	f.mu.Lock()
	defer f.mu.Unlock()
	var keys []string
	for k := range f.rows {
		if len(k) >= len(prefix) && k[:len(prefix)] == string(prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	vals := make([][]byte, len(keys))
	for i, k := range keys {
		vals[i] = append([]byte(nil), f.rows[k]...)
	}
	return &fakeIter{keys: keys, vals: vals}
}

// fakeBatch is a counting batch; WriteBatch on fakeKV refuses it.
type fakeBatch struct{ n int }

func (b *fakeBatch) Put(key, value []byte) { b.n++ }
func (b *fakeBatch) Delete(key []byte)     { b.n++ }
func (b *fakeBatch) Clear()                { b.n = 0 }
func (b *fakeBatch) Count() int            { return b.n }

// snapshot returns a copy of every row, for before/after comparisons.
func (f *fakeKV) snapshot() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]string, len(f.rows))
	for k, v := range f.rows {
		out[k] = string(v)
	}
	return out
}

func (f *fakeKV) putCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.puts
}

type fakeIter struct {
	keys []string
	vals [][]byte
	i    int
}

func (it *fakeIter) Valid() bool   { return it.i < len(it.keys) }
func (it *fakeIter) Key() []byte   { return []byte(it.keys[it.i]) }
func (it *fakeIter) Value() []byte { return append([]byte(nil), it.vals[it.i]...) }
func (it *fakeIter) Next()         { it.i++ }
func (it *fakeIter) Error() error  { return nil }
func (it *fakeIter) Release()      {}

// fakeChroma records ChromaDB calls so tests can assert what was mirrored.
type fakeChroma struct {
	mu    sync.Mutex
	calls int
	docs  []database.Document
}

func (c *fakeChroma) AddDocuments(collection string, docs []database.Document) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	c.docs = append(c.docs, docs...)
	return nil
}

func (c *fakeChroma) DeleteDocuments(collection string, ids []string) error { return nil }

func (c *fakeChroma) CreateCollection(name string, metadata map[string]interface{}) error {
	return errFakeUnsupported
}

func (c *fakeChroma) DeleteCollection(name string) error { return errFakeUnsupported }

func (c *fakeChroma) GetCollection(name string) (database.Collection, error) {
	return nil, errFakeUnsupported
}

func (c *fakeChroma) ListCollections() ([]string, error) { return nil, errFakeUnsupported }

func (c *fakeChroma) UpdateDocuments(collectionName string, documents []database.Document) error {
	return errFakeUnsupported
}

func (c *fakeChroma) Query(collectionName string, query database.QueryRequest) (*database.QueryResult, error) {
	return nil, errFakeUnsupported
}

// Search returns no hits. Base queries.go calls it; no test depends on hits.
func (c *fakeChroma) Search(collectionName string, searchText string, nResults int) ([]*database.SearchResult, error) {
	return nil, nil
}

func (c *fakeChroma) GenerateEmbeddings(texts []string) ([][]float32, error) {
	return nil, errFakeUnsupported
}

func (c *fakeChroma) Start(ctx context.Context) error { return nil }

func (c *fakeChroma) Stop() error { return nil }

func (c *fakeChroma) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// newTestStore returns a NodeStore on a fake LevelDB. chroma may be nil.
func newTestStore(chroma *fakeChroma) (*NodeStore, *fakeKV) {
	kv := newFakeKV()
	if chroma == nil {
		return NewNodeStore(kv, nil), kv
	}
	return NewNodeStore(kv, chroma), kv
}

// seedRaw writes a raw row under error_node:<id>, bypassing the store. Tests use it to plant legacy shapes.
func seedRaw(t *testing.T, kv *fakeKV, id string, raw string) {
	t.Helper()
	if err := kv.Put([]byte(errorNodeKeyPrefix+id), []byte(raw)); err != nil {
		t.Fatalf("seed %s: %v", id, err)
	}
}

func mustStruct(t *testing.T, m map[string]interface{}) *structpb.Struct {
	t.Helper()
	s, err := structpb.NewStruct(m)
	if err != nil {
		t.Fatalf("NewStruct: %v", err)
	}
	return s
}

// fullErrorNode sets all 28 fields of ErrorNode to non-zero values.
func fullErrorNode(t *testing.T) *pb.ErrorNode {
	t.Helper()
	return &pb.ErrorNode{
		Id:              "err-full-1",
		AnnouncementRef: "sha256:ann",
		ErrorType:       "runtime",
		ErrorSignature:  "sig-1",
		Description:     "a description",
		Domain:          "kernel",
		Complexity:      3,
		Severity:        7,
		ModelOrigin:     "llama-3-8b",
		ResolvedBy:      "miner-1",
		ResolvedBySkill: "skill-1",
		ClusterId:       "cl-9",
		Embedding:       []float64{0.25, -1.5},
		Priority:        0.75,
		QueuePosition:   4,
		FailureContext:  []byte("raw-bytes"),
		Context: mustStruct(t, map[string]interface{}{
			"host":     "example.com",
			"attempts": 3.0,
			"flags":    []interface{}{true, "x"},
			"nested":   map[string]interface{}{"a": 1.5},
		}),
		Metadata:     mustStruct(t, map[string]interface{}{"k": "v"}),
		Status:       ErrorNodeStatusInProgress,
		FailureCount: 12,
		NrnBounty:    "100",
		Resolution: &pb.ResolutionPath{
			Steps: []*pb.ResolutionStep{{
				Action:     "patch",
				Parameters: mustStruct(t, map[string]interface{}{"file": "a.go"}),
				SkillId:    "sk-1",
				Confidence: 0.5,
			}},
			Confidence:    0.9,
			EstimatedCost: 2.5,
		},
		AdaptationRound: 2,
		GenerationScore: 0.33,
		PhenotypeDrift:  []float64{0.1, 0.2},
		CreatedAt:       1700000000,
		Timestamp:       timestamppb.New(time.Unix(1700000100, 0)),
		Source: &pb.SourceRef{
			ProjectId:          "proj-1",
			SessionId:          "sess-1",
			CommitSha:          "abc123",
			Ref:                "main",
			Path:               "pkg/x.go",
			LineStart:          10,
			LineEnd:            12,
			DiffDigest:         "sha256:d",
			WorkspaceBaseHash:  "sha256:b",
			WorkspaceFinalHash: "sha256:f",
		},
	}
}

// legacyRow is a pre-D3-4 row: the encoding/json shape of the old ErrorNodeRecord.
func legacyRow(id, status string, failureCount, createdAt int64, context string) string {
	ctx := ""
	if context != "" {
		ctx = `,"context":` + context
	}
	return fmt.Sprintf(`{"id":%q,"error_type":"runtime","error_signature":"sig-%s","model_origin":"llama-3-8b"%s,"failure_count":%d,"created_at":%d,"status":%q}`,
		id, id, ctx, failureCount, createdAt, status)
}

func mustMarshalJSON(t *testing.T, v interface{}) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}
