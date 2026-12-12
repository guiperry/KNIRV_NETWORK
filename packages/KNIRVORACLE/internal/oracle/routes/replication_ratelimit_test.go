package routes

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/replication"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/governance"
	"github.com/knirvcorp/knirvoracle/internal/oracle/replica"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
	"go.uber.org/zap"
)

// T-196 (M0-R4): the production routes + AuthorizePull + the production
// replica.HTTPSource and Follower. Before T-196 one follower sync (state,
// registry, aux: >= 3 authenticated pulls back to back) was refused at the
// second pull by the 1 pull/s limit and the standby stayed Paused at HeadSeq 0.

// pullCounter wraps the Oracle routes and counts authenticated pulls by status.
type pullCounter struct {
	next   http.Handler
	mu     sync.Mutex
	byCode map[int]int
}

func (c *pullCounter) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Header.Get(replicationAuthHeader) == "" {
		c.next.ServeHTTP(w, req)
		return
	}
	rec := httptest.NewRecorder()
	c.next.ServeHTTP(rec, req)
	c.mu.Lock()
	c.byCode[rec.Code]++
	c.mu.Unlock()
	for key, values := range rec.Header() {
		w.Header()[key] = values
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

func (c *pullCounter) count(code int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byCode[code]
}

type pullFixture struct {
	active  *oracle.Oracle
	server  *httptest.Server
	counter *pullCounter
	signer  knirvsigning.RemoteSigner
	head    replication.SignedHead
}

// newPullFixture starts an active Oracle with some ledger state behind the
// production routes on a real HTTP listener, and registers a pull validator.
func newPullFixture(t *testing.T) *pullFixture {
	t.Helper()
	active := newTestOracleWithMode(t, oracle.ModeActive)
	mux := http.NewServeMux()
	NewOracleRoutes(active, zap.NewNop()).RegisterRoutes(mux)
	counter := &pullCounter{next: mux, byCode: map[int]int{}}
	server := httptest.NewServer(counter)
	t.Cleanup(server.Close)

	pullKey, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	minStake := active.GetGovernanceSystem().GetNetworkParameters().MinValidatorStake
	if _, err := active.GetGovernanceSystem().RegisterValidator(&governance.ValidatorRegistration{
		Address:        pullKey.Address,
		PubKey:         []byte{0x02, 0x04},
		StakedAmount:   new(big.Int).Add(minStake, big.NewInt(1)),
		CommissionRate: 0.1,
	}); err != nil {
		t.Fatalf("register pull validator: %v", err)
	}
	raw, err := hex.DecodeString(pullKey.PrivateKeyHex())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := knirvsigning.NewLocalSigner(raw)
	if err != nil {
		t.Fatal(err)
	}

	holder, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	address, err := types.AddressFromString(holder.Address.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := active.GetNRNToken().Mint(address, big.NewInt(1_000_000)); err != nil {
		t.Fatalf("mint: %v", err)
	}
	head, err := active.Replication().ProduceHead()
	if err != nil {
		t.Fatalf("produce head: %v", err)
	}
	return &pullFixture{active: active, server: server, counter: counter, signer: signer, head: head}
}

func (f *pullFixture) follower(t *testing.T) (*replica.Follower, *replica.HTTPSource) {
	t.Helper()
	follower, err := replica.Open(filepath.Join(t.TempDir(), "replica_state.json"), f.head.Head.OwnerAddress)
	if err != nil {
		t.Fatal(err)
	}
	source, err := replica.NewHTTPSource(f.server.URL, f.active.ChainID(), f.signer, f.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	return follower, source
}

// spendBurst uses the pull validator's whole burst directly.
func (f *pullFixture) spendBurst(t *testing.T) {
	t.Helper()
	now := time.Now()
	for i := 0; i < oracle.DefaultReplicationPullBurst; i++ {
		pull, err := replication.SignPull(f.signer, replication.PullRequest{ChainID: f.active.ChainID(), Nonce: fmt.Sprintf("spend-%d", i), Timestamp: now.Unix()})
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(pull)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.active.Replication().AuthorizePull(base64.StdEncoding.EncodeToString(body), now); err != nil {
			t.Fatalf("burst pull %d: %v", i, err)
		}
	}
}

func TestFollowerSyncCompletesOnFreshPullBucket(t *testing.T) {
	f := newPullFixture(t)
	follower, source := f.follower(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := follower.Sync(ctx, source); err != nil {
		t.Fatalf("one follower sync on a fresh bucket: %v", err)
	}
	st := follower.Status()
	if st.HeadSeq != f.head.Head.Seq || st.Diverged {
		t.Fatalf("status after sync = %+v, want head %d", st, f.head.Head.Seq)
	}
	if got := follower.Snapshot().Head.Head.StateRoot; got != f.active.StateRoot() {
		t.Fatalf("mirrored state root %s != active %s", got, f.active.StateRoot())
	}
	if ok := f.counter.count(http.StatusOK); ok < 3 {
		t.Fatalf("authenticated pulls served = %d, want >= 3 (state, registry, aux)", ok)
	}
	if limited := f.counter.count(http.StatusTooManyRequests); limited != 0 {
		t.Fatalf("a single sync on a fresh bucket was rate limited %d times", limited)
	}
	// SyncSources leaves the mirror eligible.
	if err := follower.SyncSources(ctx, []replica.Source{source}); err != nil {
		t.Fatalf("SyncSources: %v", err)
	}
	if follower.Status().Paused {
		t.Fatal("standby still paused after a completed sync")
	}
}

func TestNinthPullInOneSecondIs429WithRetryAfter(t *testing.T) {
	f := newPullFixture(t)
	f.spendBurst(t)
	pull, err := replication.SignPull(f.signer, replication.PullRequest{ChainID: f.active.ChainID(), Nonce: "ninth", Timestamp: time.Now().Unix()})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(pull)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodGet, f.server.URL+"/oracle/v3/replication/registry", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(replicationAuthHeader, base64.StdEncoding.EncodeToString(body))
	res, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("9th pull status = %d, want 429", res.StatusCode)
	}
	if got := res.Header.Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want \"1\"", got)
	}

	// An unauthenticated pull is still 401, not 429.
	res2, err := f.server.Client().Get(f.server.URL + "/oracle/v3/replication/registry")
	if err != nil {
		t.Fatal(err)
	}
	res2.Body.Close()
	if res2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated pull status = %d, want 401", res2.StatusCode)
	}
}

func TestFollowerRecoversAfter429(t *testing.T) {
	f := newPullFixture(t)
	follower, source := f.follower(t)
	f.spendBurst(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := follower.SyncSources(ctx, []replica.Source{source}); err != nil {
		t.Fatalf("sync after an exhausted bucket did not recover: %v", err)
	}
	if limited := f.counter.count(http.StatusTooManyRequests); limited < 1 {
		t.Fatalf("expected at least one 429 before recovery, got %d", limited)
	}
	st := follower.Status()
	if st.HeadSeq != f.head.Head.Seq || st.Paused || st.Diverged {
		t.Fatalf("status after recovery = %+v, want head %d, not paused", st, f.head.Head.Seq)
	}
}
