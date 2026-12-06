package checkpoint

// Regression tests for tla/FINDINGS.md M1 (phase 2): a failed post must not
// stall the poster, and a lost acknowledgement must still start the prover.

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"KNIRVCHAIN/internal/blockchain"
	"KNIRVCHAIN/internal/database"
	"github.com/ethereum/go-ethereum/crypto"
)

// fakeOracle is a minimal stateful Oracle: continuity cursor, records, and
// scripted faults for the next checkpoint posts.
type fakeOracle struct {
	mu      sync.Mutex
	cursor  uint64
	prev    [32]byte
	records []OracleCheckpointRecord
	posts   []uint64 // start heights posted
	// faults consumed one per POST /oracle/v3/checkpoints:
	// "lost" = refused before admission (400, not a continuity error),
	// "ackLost" = admitted but answered 503.
	faults []string
}

func (o *fakeOracle) respond(code int, v interface{}) *http.Response {
	body, _ := json.Marshal(v)
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body))}
}

func (o *fakeOracle) RoundTrip(r *http.Request) (*http.Response, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case r.URL.Path == "/oracle/v3/registry/register":
		return o.respond(200, map[string]interface{}{"registered": true}), nil
	case r.URL.Path == "/oracle/v3/checkpoints" && r.Method == http.MethodPost:
		var cp Checkpoint
		if err := json.NewDecoder(r.Body).Decode(&cp); err != nil {
			return o.respond(400, map[string]interface{}{"error": "invalid checkpoint"}), nil
		}
		o.posts = append(o.posts, cp.StartHeight)
		fault := ""
		if len(o.faults) > 0 {
			fault, o.faults = o.faults[0], o.faults[1:]
		}
		if fault == "lost" {
			return o.respond(400, map[string]interface{}{"error": "upstream reset"}), nil
		}
		if cp.StartHeight != o.cursor+1 {
			return o.respond(400, map[string]interface{}{"error": fmt.Sprintf("non-contiguous start: got %d want %d", cp.StartHeight, o.cursor+1)}), nil
		}
		if cp.PrevCheckHash != o.prev {
			return o.respond(400, map[string]interface{}{"error": "prev check hash mismatch"}), nil
		}
		rec := OracleCheckpointRecord{MMRPosition: uint64(len(o.records)), Status: "provisional"}
		rec.Checkpoint.StartHeight, rec.Checkpoint.EndHeight, rec.Checkpoint.Root = cp.StartHeight, cp.EndHeight, cp.Root
		rec.LeafHash[0] = byte(len(o.records) + 1)
		o.records = append(o.records, rec)
		o.cursor, o.prev = cp.EndHeight, cp.Digest()
		if fault == "ackLost" {
			return o.respond(503, map[string]interface{}{"error": "gateway timeout"}), nil
		}
		return o.respond(200, map[string]interface{}{"status": "admitted", "mmr_position": rec.MMRPosition, "leaf_hash": fmt.Sprintf("%x", rec.LeafHash)}), nil
	case strings.HasPrefix(r.URL.Path, "/oracle/v3/checkpoints/"):
		return o.respond(200, map[string]interface{}{"checkpoints": o.records}), nil
	case strings.HasPrefix(r.URL.Path, "/oracle/v3/registry/"):
		return o.respond(200, OracleChainCursor{LastHeight: o.cursor, LastCheckHash: o.prev}), nil
	}
	return o.respond(404, map[string]interface{}{"error": "not found"}), nil
}

func (o *fakeOracle) rewind(height uint64, prev [32]byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.cursor, o.prev = height, prev
	o.records = nil
}

type phase2Runtime struct {
	runtime  *Runtime
	oracle   *fakeOracle
	verifier *countingVerifier
}

type countingVerifier struct {
	mu     sync.Mutex
	starts []uint64
}

func (v *countingVerifier) RoundTrip(r *http.Request) (*http.Response, error) {
	var body struct {
		Checkpoint struct {
			StartHeight uint64 `json:"start_height"`
		} `json:"checkpoint"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	v.mu.Lock()
	v.starts = append(v.starts, body.Checkpoint.StartHeight)
	v.mu.Unlock()
	out, _ := json.Marshal(map[string]interface{}{"approved": true})
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(out))}, nil
}

func (v *countingVerifier) proved() []uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]uint64(nil), v.starts...)
}

func newPhase2Runtime(t *testing.T, nblocks int, faults ...string) *phase2Runtime {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	address := OracleAddress(&key.PublicKey)
	var blocks []*blockchain.Block
	var accum [32]byte
	for i := 1; i <= nblocks; i++ {
		block := &blockchain.Block{BlockNumber: uint64(i), Timestamp: int64(i), ProposerAddress: address}
		block.BlockHash = block.Hash()
		blockchain.PopulateBlockMerkleRoots(block, accum)
		accum = block.Header.AccumRoot
		blocks = append(blocks, block)
	}
	source := &runtimeFixture{chainID: "phase2-chain", blocks: blocks, authors: map[string]bool{address: true}}
	db, err := database.NewLevelDB(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	oracle := &fakeOracle{faults: faults}
	verifier := &countingVerifier{}
	builder := NewBuilder(source, db, 1, 1, address)
	poster := NewPoster(db, "http://oracle", "")
	poster.oracleUnixClient = nil
	poster.failoverURL = "http://oracle"
	poster.httpClient = &http.Client{Transport: oracle}
	poster.verifierClient = &http.Client{Transport: verifier}
	poster.verifierSocket = "/internal-test/verifier.sock"
	runtime, err := NewRuntime(source, builder, poster, map[string]*ecdsa.PrivateKey{address: key})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Close)
	return &phase2Runtime{runtime: runtime, oracle: oracle, verifier: verifier}
}

// step processes one block synchronously (the test does not use the loop).
func (p *phase2Runtime) step(height uint64) { p.runtime.process(height) }

func waitProved(t *testing.T, v *countingVerifier, want int) []uint64 {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(v.proved()) < want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	return v.proved()
}

// M1 NoStrandedGap: a lost post is re-posted before anything new is built.
func TestPhase2LostPostIsRepostedNotSkipped(t *testing.T) {
	p := newPhase2Runtime(t, 4, "lost")
	p.step(2) // builds [1,1]; the post is lost
	if st := p.runtime.Status(); st.LastSubmitStatus != SubmitFailed {
		t.Fatalf("status after lost post: %+v", st)
	}
	p.step(3) // must re-post [1,1] first, then build and post [2,2]
	p.step(4)
	p.oracle.mu.Lock()
	posts, cursor := append([]uint64(nil), p.oracle.posts...), p.oracle.cursor
	p.oracle.mu.Unlock()
	if cursor != 3 {
		t.Fatalf("Oracle cursor = %d (posts %v), want 3: a lost post stalled the poster", cursor, posts)
	}
	if fmt.Sprint(posts) != "[1 1 2 3]" {
		t.Fatalf("posts = %v, want [1 1 2 3]", posts)
	}
	if got := waitProved(t, p.verifier, 3); len(got) != 3 {
		t.Fatalf("prover starts = %v, want one per admitted checkpoint", got)
	}
}

// M1 AdmittedHasProver: the Oracle admits but the response is lost; the
// re-post is refused as non-contiguous and the reconcile starts the prover.
func TestPhase2LostAckStillStartsProver(t *testing.T) {
	p := newPhase2Runtime(t, 3, "ackLost")
	p.step(2)
	got := waitProved(t, p.verifier, 1)
	if len(got) != 1 || got[0] != 1 {
		t.Fatalf("prover starts = %v, want [1]: an admitted checkpoint got no prover", got)
	}
	if st := p.runtime.Status(); st.LastSubmitStatus != SubmitSubmitted || st.LastEndHeight != 1 {
		t.Fatalf("status after reconcile: %+v", st)
	}
	p.step(3)
	if got := waitProved(t, p.verifier, 2); len(got) != 2 || got[1] != 2 {
		t.Fatalf("prover starts = %v, want [1 2]", got)
	}
}

// M1 + Oracle rewind (M2): the Oracle rewinds its cursor after a window miss;
// the runtime rewinds its builder to the Oracle cursor and re-posts the range.
func TestPhase2OracleRewindRewindsBuilder(t *testing.T) {
	p := newPhase2Runtime(t, 4)
	p.step(2) // [1,1] admitted
	p.oracle.rewind(0, [32]byte{})
	p.step(3) // [2,2] refused as non-contiguous -> reconcile rewinds the builder
	if end, _ := p.runtime.builder.Progress(); end != 0 {
		t.Fatalf("builder progress = %d, want 0 (the Oracle cursor)", end)
	}
	p.step(4) // rebuilds and posts [1,1]
	p.step(4) // then [2,2]
	p.oracle.mu.Lock()
	cursor, posts := p.oracle.cursor, append([]uint64(nil), p.oracle.posts...)
	p.oracle.mu.Unlock()
	if cursor != 2 || fmt.Sprint(posts) != "[1 2 1 2]" {
		t.Fatalf("cursor = %d posts = %v, want 2 and [1 2 1 2]", cursor, posts)
	}
}
