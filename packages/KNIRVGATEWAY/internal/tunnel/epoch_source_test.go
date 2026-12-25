package tunnel

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/dht"
	"github.com/guiperry/knirv-sdk-go/replication"
	"github.com/guiperry/knirv-sdk-go/signing"
)

// T-222 E4 tests. Every key is synthetic (fixed test bytes); no real key or vault.

const (
	esChain   = rgtChain // the Oracle chain: heads and tickets name the same one
	esNetwork = "knirv-testnet"
)

var esNow = time.Unix(1_800_000_000, 0)

// esHead signs a head at epoch with the root key priv, produced at esNow.
func esHead(t *testing.T, priv []byte, epoch uint64, chain, network string) replication.SignedHead {
	t.Helper()
	signer, err := signing.NewLocalSigner(priv)
	if err != nil {
		t.Fatal(err)
	}
	sh, err := replication.SignHead(signer, replication.Head{
		Version: replication.Version, NetworkID: network, OracleChainID: chain,
		OwnerAddress: signer.Address(), Epoch: epoch, Seq: 1,
		MMRSize: 10, MMRRoot: "aa", RegistryHash: "r1", StateLogSize: 4, StateRoot: "s1",
		AuxHash: "x1", ConsensusHeight: 100, ProducedAt: esNow.Unix(),
	})
	if err != nil {
		t.Fatalf("sign head: %v", err)
	}
	return sh
}

type esFake struct {
	name string
	mu   sync.Mutex
	sh   replication.SignedHead
	err  error
}

func (f *esFake) Name() string { return f.name }
func (f *esFake) FetchHead(context.Context) (replication.SignedHead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sh, f.err
}
func (f *esFake) set(sh replication.SignedHead, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sh, f.err = sh, err
}

// esSource wires an EpochSource to a fresh ticket gate and DHT epoch gate.
func esSource(t *testing.T, rootPriv []byte, sources ...HeadSource) (*EpochSource, *ResourceTicketGate, *dht.EpochGate, *[]uint64) {
	t.Helper()
	pub := rgtRootPub(t, rootPriv)
	g, err := NewResourceTicketGate(esChain, [][]byte{pub}, 0)
	if err != nil {
		t.Fatal(err)
	}
	dg := &dht.EpochGate{}
	var calls []uint64
	es, err := NewEpochSource(EpochSourceConfig{
		Sources: sources, TrustedRootKeys: []string{hex.EncodeToString(pub)},
		ChainID: esChain, NetworkID: esNetwork,
		Raise: []func(uint64){g.SetMinRootEpoch, func(e uint64) { dg.Promote(e) }, func(e uint64) { calls = append(calls, e) }},
	})
	if err != nil {
		t.Fatal(err)
	}
	return es, g, dg, &calls
}

func esTicket(t *testing.T, priv []byte, id string, epoch uint64) signing.ResourceTicketRecord {
	t.Helper()
	return rgtSign(t, priv, esNow, signing.ResourceTicket{
		TicketID: id, Resource: "knirv://cortex/c1/stem/s1", Action: "invoke",
		ConnectionID: rgtConn, Audience: "gateway", MaxUses: 1, MaxSpendNRN: 1000, RootEpoch: epoch,
	})
}

func esAdmit(g *ResourceTicketGate, rec signing.ResourceTicketRecord) error {
	return g.Admit(rec, "knirv://cortex/c1/stem/s1", "invoke", "gateway", rgtConn, esNow, nil)
}

// TestGatewayFloorRaisedDespiteStaleLocalSource (§11.3 R6, M12): the local
// socket sits next to the fenced old active and only serves epoch-5 heads; the
// upstream source serves the promoted epoch 6. The floor is the maximum, 6, and
// an epoch-5 ticket is refused.
func TestGatewayFloorRaisedDespiteStaleLocalSource(t *testing.T) {
	root := rgtKey(0x51)
	local := &esFake{name: "local-socket", sh: esHead(t, root, 5, esChain, esNetwork)}
	upstream := &esFake{name: "upstream", sh: esHead(t, root, 6, esChain, esNetwork)}
	es, g, dg, _ := esSource(t, root, local, upstream)
	if got := es.Poll(context.Background(), esNow); got != 6 {
		t.Fatalf("stale local source: floor = %d, want 6 (maximum across sources)", got)
	}
	if dg.Promoted() != 6 {
		t.Fatalf("stale local source: DHT epoch gate = %d, want 6", dg.Promoted())
	}
	if err := esAdmit(g, esTicket(t, root, "tkt-e5", 5)); !errors.Is(err, signing.ErrTicketEpoch) {
		t.Fatalf("stale local source: epoch-5 ticket = %v, want ErrTicketEpoch", err)
	}
	if err := esAdmit(g, esTicket(t, root, "tkt-e6", 6)); err != nil {
		t.Fatalf("stale local source: epoch-6 ticket = %v, want admitted", err)
	}
}

// TestStaleActiveOutputRejectedWithoutRevoke, gateway half (§15.1 R10, M16): the
// old active keeps a valid root key and keeps signing epoch-5 heads and tickets
// after epoch 6 is promoted. Nothing is revoked; once the gateway has seen the
// verified epoch-6 head it refuses the old active's tickets, and later polls that
// see only epoch-5 heads never lower the floor.
func TestStaleActiveOutputRejectedWithoutRevoke(t *testing.T) {
	root := rgtKey(0x52)
	old := &esFake{name: "old-active", sh: esHead(t, root, 5, esChain, esNetwork)}
	promoted := &esFake{name: "promoted", sh: esHead(t, root, 6, esChain, esNetwork)}
	es, g, _, _ := esSource(t, root, old, promoted)
	if err := esAdmit(g, esTicket(t, root, "tkt-before", 5)); err != nil {
		t.Fatalf("stale active: epoch-5 ticket before promotion = %v, want admitted", err)
	}
	es.Poll(context.Background(), esNow)
	if err := esAdmit(g, esTicket(t, root, "tkt-after", 5)); !errors.Is(err, signing.ErrTicketEpoch) {
		t.Fatalf("stale active: old active's epoch-5 ticket after promotion = %v, want ErrTicketEpoch", err)
	}
	promoted.set(replication.SignedHead{}, errors.New("promoted unreachable"))
	if got := es.Poll(context.Background(), esNow); got != 6 {
		t.Fatalf("stale active: floor fell to %d when only the old active answered, want 6", got)
	}
	if err := esAdmit(g, esTicket(t, root, "tkt-later", 5)); !errors.Is(err, signing.ErrTicketEpoch) {
		t.Fatalf("stale active: epoch-5 ticket later = %v, want ErrTicketEpoch", err)
	}
}

// TestEpochGatePromoteNeverDecreases (M5/M9): a verified epoch 7, then only a
// verified epoch 3: the floor stays 7 and the raisers saw exactly one call.
func TestEpochGatePromoteNeverDecreases(t *testing.T) {
	root := rgtKey(0x53)
	src := &esFake{name: "s", sh: esHead(t, root, 7, esChain, esNetwork)}
	es, _, dg, calls := esSource(t, root, src)
	es.Poll(context.Background(), esNow)
	src.set(esHead(t, root, 3, esChain, esNetwork), nil)
	if got := es.Poll(context.Background(), esNow); got != 7 || es.Floor() != 7 {
		t.Fatalf("never decreases: floor = %d, want 7", got)
	}
	if len(*calls) != 1 || (*calls)[0] != 7 {
		t.Fatalf("never decreases: raise calls = %v, want [7]", *calls)
	}
	if dg.Promote(3) || dg.Promoted() != 7 {
		t.Fatalf("never decreases: DHT gate lowered to %d", dg.Promoted())
	}
}

// TestEpochSourceIgnoresUnverifiedHead: a head signed by a key the gate does not
// trust, an expired head, and an edited convenience copy cannot raise the floor;
// only the signed payload's epoch counts.
func TestEpochSourceIgnoresUnverifiedHead(t *testing.T) {
	root := rgtKey(0x54)
	stranger := &esFake{name: "stranger", sh: esHead(t, rgtKey(0x99), 9, esChain, esNetwork)}
	es, g, _, _ := esSource(t, root, stranger)
	if got := es.Poll(context.Background(), esNow); got != 0 {
		t.Fatalf("unverified: untrusted signer raised the floor to %d", got)
	}
	if got := es.Poll(context.Background(), esNow.Add(2*time.Hour)); got != 0 {
		t.Fatalf("unverified: untrusted signer raised the floor to %d later", got)
	}
	edited := esHead(t, root, 4, esChain, esNetwork)
	edited.Head.Epoch = 99 // the copy a relay could edit; the signed payload says 4
	stranger.set(edited, nil)
	if got := es.Poll(context.Background(), esNow); got != 4 {
		t.Fatalf("unverified: edited head copy gave floor %d, want 4 (signed payload)", got)
	}
	expired := &esFake{name: "expired", sh: esHead(t, root, 8, esChain, esNetwork)}
	es2, _, _, _ := esSource(t, root, expired)
	if got := es2.Poll(context.Background(), esNow.Add(replication.HeadValidFor+time.Minute)); got != 0 {
		t.Fatalf("unverified: expired head raised the floor to %d", got)
	}
	if err := esAdmit(g, esTicket(t, root, "tkt-u", 4)); err != nil {
		t.Fatalf("unverified: epoch-4 ticket at floor 4 = %v, want admitted", err)
	}
}

// TestEpochSourceIgnoresForeignHead: a trusted root's head for another Oracle
// chain or replication network is ignored; epoch 0 asserts nothing.
func TestEpochSourceIgnoresForeignHead(t *testing.T) {
	root := rgtKey(0x55)
	chain := &esFake{name: "chain", sh: esHead(t, root, 9, "other-chain", esNetwork)}
	network := &esFake{name: "net", sh: esHead(t, root, 9, esChain, "other-net")}
	es, _, _, _ := esSource(t, root, chain, network)
	if got := es.Poll(context.Background(), esNow); got != 0 {
		t.Fatalf("foreign head: floor raised to %d", got)
	}
	if _, err := es.verify(chain.sh, esNow); !errors.Is(err, ErrHeadForeign) {
		t.Fatalf("foreign head: other chain = %v, want ErrHeadForeign", err)
	}
	if _, err := es.verify(network.sh, esNow); !errors.Is(err, ErrHeadForeign) {
		t.Fatalf("foreign head: other network = %v, want ErrHeadForeign", err)
	}
	if _, err := es.verify(esHead(t, root, 0, esChain, esNetwork), esNow); !errors.Is(err, ErrHeadEpochZero) {
		t.Fatalf("foreign head: epoch 0 = %v, want ErrHeadEpochZero", err)
	}
}

// TestEpochSourceConfigFailsClosed: incomplete config, bad keys and bad URLs
// build nothing; no head network id means no source (floor stays the config).
func TestEpochSourceConfigFailsClosed(t *testing.T) {
	pub := hex.EncodeToString(rgtRootPub(t, rgtKey(0x56)))
	src := []HeadSource{&esFake{name: "s"}}
	raise := []func(uint64){func(uint64) {}}
	full := EpochSourceConfig{Sources: src, TrustedRootKeys: []string{pub}, ChainID: esChain, NetworkID: esNetwork, Raise: raise}
	for name, c := range map[string]EpochSourceConfig{
		"no sources": {TrustedRootKeys: full.TrustedRootKeys, ChainID: esChain, NetworkID: esNetwork, Raise: raise},
		"no roots":   {Sources: src, ChainID: esChain, NetworkID: esNetwork, Raise: raise},
		"no chain":   {Sources: src, TrustedRootKeys: full.TrustedRootKeys, NetworkID: esNetwork, Raise: raise},
		"no network": {Sources: src, TrustedRootKeys: full.TrustedRootKeys, ChainID: esChain, Raise: raise},
		"no raise":   {Sources: src, TrustedRootKeys: full.TrustedRootKeys, ChainID: esChain, NetworkID: esNetwork},
		"nil raise":  {Sources: src, TrustedRootKeys: full.TrustedRootKeys, ChainID: esChain, NetworkID: esNetwork, Raise: []func(uint64){nil}},
	} {
		if _, err := NewEpochSource(c); !errors.Is(err, ErrEpochSourceConfig) {
			t.Fatalf("config: %s = %v, want ErrEpochSourceConfig", name, err)
		}
	}
	bad := full
	bad.TrustedRootKeys = []string{"04" + strings.Repeat("ab", 32)}
	if _, err := NewEpochSource(bad); !errors.Is(err, ErrGateConfigRootKey) {
		t.Fatalf("config: bad root key = %v, want ErrGateConfigRootKey", err)
	}
	for _, u := range []string{"http://gateway.example", "https://u:p@gateway.example", "https://gateway.example?x=1", "ftp://gateway.example", "https://gateway.example#f", ""} {
		if _, err := URLHeadSources("x", []string{u}); !errors.Is(err, ErrHeadURL) {
			t.Fatalf("config: head URL %q = %v, want ErrHeadURL", u, err)
		}
	}
	if s, err := URLHeadSources("x", []string{"https://gateway.example/", "http://127.0.0.1:9", "http://localhost:9"}); err != nil || len(s) != 3 {
		t.Fatalf("config: good head URLs = %d sources, err %v", len(s), err)
	}
	gc := &GateConfig{TrustedRootKeys: []string{pub}}
	if es, err := gc.BuildEpochSource(esChain, "", []string{"https://up.example"}, func(uint64) {}); es != nil || err != nil {
		t.Fatalf("config: no head network id built a source (%v, %v), want none", es, err)
	}
	gc.HeadNetworkID = esNetwork
	gc.OracleHeadURLs = []string{"https://promoted.example"}
	es, err := gc.BuildEpochSource(esChain, "/run/knirv/oracle.sock", []string{"https://up.example"}, func(uint64) {})
	if err != nil || es == nil || len(es.sources) != 3 {
		t.Fatalf("config: built source = %v, err %v, want 3 sources (socket, upstream, configured)", es, err)
	}
	gc.OracleHeadURLs = []string{"http://promoted.example"}
	if _, err := gc.BuildEpochSource(esChain, "", nil, func(uint64) {}); !errors.Is(err, ErrHeadURL) {
		t.Fatalf("config: plain-http head URL = %v, want ErrHeadURL", err)
	}
	if c, err := LoadGateConfig([]byte(`{"trusted_root_keys":["` + pub + `"],"head_network_id":"n","oracle_head_urls":["https://a.example"]}`)); err != nil || c.HeadNetworkID != "n" || len(c.OracleHeadURLs) != 1 {
		t.Fatalf("config: gate config with head fields = %+v, %v", c, err)
	}
}

// TestHTTPHeadSourceFetch: the HTTP source reads the Oracle's head route, and a
// redirect, a non-200 status or an oversized body is not a head.
func TestHTTPHeadSourceFetch(t *testing.T) {
	root := rgtKey(0x57)
	body, err := json.Marshal(esHead(t, root, 6, esChain, esNetwork))
	if err != nil {
		t.Fatal(err)
	}
	var stolen atomic.Int32
	steal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stolen.Add(1)
		_, _ = w.Write(body)
	}))
	defer steal.Close()
	mux := http.NewServeMux()
	mux.HandleFunc(ReplicationHeadPath, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) })
	mux.HandleFunc("/redirect"+ReplicationHeadPath, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, steal.URL+ReplicationHeadPath, http.StatusFound)
	})
	// /fail and /big serve a valid signed head too, so only the status and size
	// checks can refuse them.
	mux.HandleFunc("/fail"+ReplicationHeadPath, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(body)
	})
	mux.HandleFunc("/big"+ReplicationHeadPath, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(append(append([]byte(nil), body...), []byte(strings.Repeat(" ", maxHeadBytes))...))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	srcs, err := URLHeadSources("t", []string{srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	sh, err := srcs[0].FetchHead(context.Background())
	if err != nil || sh.Head.Epoch != 6 {
		t.Fatalf("http source: fetch = epoch %d, err %v", sh.Head.Epoch, err)
	}
	for _, p := range []string{"/redirect", "/fail", "/big"} {
		s := HTTPHeadSource{Label: p, Base: srv.URL + p, Client: headClient(nil)}
		if _, err := s.FetchHead(context.Background()); err == nil {
			t.Fatalf("http source: %s gave a head, want an error", p)
		}
	}
	if n := stolen.Load(); n != 0 {
		t.Fatalf("http source: redirect followed %d times", n)
	}
	es, _, _, _ := esSource(t, root, srcs[0])
	if got := es.Poll(context.Background(), esNow); got != 6 {
		t.Fatalf("http source: floor = %d, want 6", got)
	}
}
