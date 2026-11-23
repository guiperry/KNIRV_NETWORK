package blockchain

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"KNIRVCHAIN/internal/utils"
)

// Regression: verifyBlockContext must not unlock the lock that addBlockInternal
// releases on its error path. Before the fix, AddBlock on a node with a nil DB
// double-unlocked bc (fatal "sync: unlock of unlocked mutex"). It must return
// an error and leave the lock released.
func TestHardening_AddBlock_NilDB_ReturnsErrorAndReleasesLock(t *testing.T) {
	bc := createTestBlockchain(t)
	bc.db = nil

	blk := NewBlock(bc.Blocks[0].Hash(), 0, 1)
	blk.ProposerAddress = "peer"
	blk.MineBlock()

	if err := bc.AddBlock(blk); err == nil {
		t.Fatalf("AddBlock with nil db returned nil error")
	}

	done := make(chan struct{})
	go func() {
		bc.Lock()
		bc.Unlock()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("bc lock still held after AddBlock error")
	}
}

// Peer-gate on the network-author routes (F-4). Token set: unauthenticated and
// wrong-token requests are refused and change nothing; the right token works.
func TestHardening_PoAudNetworkAuthors_TokenGate(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, peerTestToken)
	bc := createTestBlockchain(t)
	bcs := peerTestServer(bc)
	const addr = "0xnewauthor"

	post := func(handler func(http.ResponseWriter, *http.Request), path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"address":"`+addr+`"}`))
		if token != "" {
			req.Header.Set(internalTokenHeader, token)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}

	if rec := post(bcs.AddNetworkAuthor, "/poaud/network-authors/add", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("add without token: got %d, want 401", rec.Code)
	}
	if rec := post(bcs.AddNetworkAuthor, "/poaud/network-authors/add", "wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("add with wrong token: got %d, want 401", rec.Code)
	}
	if bc.NetworkAuthors[addr] {
		t.Fatalf("rejected add changed NetworkAuthors")
	}
	if rec := post(bcs.AddNetworkAuthor, "/poaud/network-authors/add", peerTestToken); rec.Code != http.StatusOK {
		t.Fatalf("add with token: got %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if !bc.NetworkAuthors[addr] {
		t.Fatalf("authorised add did not store %s", addr)
	}

	if rec := post(bcs.RemoveNetworkAuthor, "/poaud/network-authors/remove", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("remove without token: got %d, want 401", rec.Code)
	}
	if !bc.NetworkAuthors[addr] {
		t.Fatalf("rejected remove changed NetworkAuthors")
	}
	if rec := post(bcs.RemoveNetworkAuthor, "/poaud/network-authors/remove", peerTestToken); rec.Code != http.StatusOK {
		t.Fatalf("remove with token: got %d, want 200", rec.Code)
	}
	if bc.NetworkAuthors[addr] {
		t.Fatalf("authorised remove did not delete %s", addr)
	}
}

// With the token unset the management routes fail closed (503), so an add
// with no token configured changes nothing.
func TestHardening_PoAudNetworkAuthors_TokenUnset_FailsClosed(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc := createTestBlockchain(t)
	bcs := peerTestServer(bc)

	req := httptest.NewRequest(http.MethodPost, "/poaud/network-authors/add", strings.NewReader(`{"address":"0xopen"}`))
	rec := httptest.NewRecorder()
	bcs.AddNetworkAuthor(rec, req)
	if rec.Code != http.StatusServiceUnavailable || bc.NetworkAuthors["0xopen"] {
		t.Fatalf("token unset add: code %d (want 503), authors %v", rec.Code, bc.NetworkAuthors)
	}
}

// Reflection address validation (table). Applies with or without the token.
func TestHardening_ValidateReflectionAddress(t *testing.T) {
	valid := []string{
		"host:3000",
		"peer.example:3000",
		"10.0.0.5:3000",    // private: allowed
		"192.168.1.2:3000", // private: allowed
		"127.0.0.1:3000",   // loopback: allowed
		"[fd00::1]:3000",   // ULA: allowed
		"http://peer.example:8080",
		"http://peer.example",
		"https://peer.example/path",
		"https://[2001:db8::1]:443/x",
		"http://10.1.2.3:9000",
	}
	invalid := []string{
		"",
		"   ",
		"169.254.169.254:80",
		"http://169.254.169.254/latest/meta-data",
		"http://169.254.169.254",
		"http://[fe80::1]:80",
		"[fe80::1%eth0]:80",
		"http://user:pw@host",
		"http://user@host:3000",
		"a@b:3000",
		"0.0.0.0:3000",
		"::",
		"[::]:3000",
		"http://0.0.0.0",
		"http://[::]:3000",
		"ftp://peer.example",
		"javascript:alert(1)",
		"peer.example",
		"fe80::1",
		"host:0",
		"host:65536",
		"host:abc",
		"http://host:99999",
		"host:3000/path",
		"http://:3000",
		"host\x00:3000",
		"http://host\n:3000",
		"2852039166:80",
		"169.254.1:80",
		"http://0xa9fea9fe/",
	}
	for _, a := range valid {
		if err := validateReflectionAddress(a); err != nil {
			t.Errorf("valid %q refused: %v", a, err)
		}
	}
	for _, a := range invalid {
		if err := validateReflectionAddress(a); err == nil {
			t.Errorf("invalid %q accepted", a)
		}
	}
}

// /add_reflection refuses bad addresses with 400 and stores nothing, token unset.
func TestHardening_AddReflection_HandlerRefusesInvalid(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc := &BlockchainStruct{Reflections: map[string]bool{}}
	bcs := peerTestServer(bc)

	for _, a := range []string{"169.254.169.254:80", "http://user:pw@host", "0.0.0.0:3000", "::"} {
		body, _ := json.Marshal(a)
		req := httptest.NewRequest(http.MethodPost, "/add_reflection", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		bcs.handleAddReflection(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%q: got %d, want 400", a, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "invalid reflection address") {
			t.Fatalf("%q: body %q lacks a clear message", a, rec.Body.String())
		}
	}
	if got := bc.reflectionsSnapshot(); len(got) != 0 {
		t.Fatalf("refused addresses were stored: %v", got)
	}

	body, _ := json.Marshal("host:3000")
	rec := httptest.NewRecorder()
	bcs.handleAddReflection(rec, httptest.NewRequest(http.MethodPost, "/add_reflection", bytes.NewReader(body)))
	if rec.Code != http.StatusOK || !bc.reflectionsSnapshot()["host:3000"] {
		t.Fatalf("valid host:3000: code %d, state %v", rec.Code, bc.reflectionsSnapshot())
	}
}

// AddReflection (the Go method) also refuses metadata and unspecified addresses.
func TestHardening_AddReflection_MethodRefusesLinkLocal(t *testing.T) {
	bc := &BlockchainStruct{Reflections: map[string]bool{}}
	bc.AddReflection("169.254.169.254:80")
	bc.AddReflection("0.0.0.0:3000")
	bc.AddReflection("peer.example:3000")
	got := bc.reflectionsSnapshot()
	if len(got) != 1 || !got["http://peer.example:3000"] {
		t.Fatalf("AddReflection stored %v, want only http://peer.example:3000", got)
	}
}

// Token set: the raw internal token pasted into the peer-auth header is not a
// valid HMAC and must be refused before decode (401).
func TestHardening_RawTokenIsNotPeerSignature(t *testing.T) {
	const tok = "0a1b2c3d4e5f60718293a4b5c6d7e8f9"
	t.Setenv(internalAuthTokenEnv, tok)
	bcs := peerTestServer(&BlockchainStruct{})
	body := []byte(`{"block":{}}`)

	req := httptest.NewRequest(http.MethodPost, "/block", bytes.NewReader(body))
	req.Header.Set(peerAuthHeader, tok)
	rec := httptest.NewRecorder()
	bcs.handleReceiveBlock(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/block with raw token as peer sig: got %d, want 401", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/transaction", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(peerAuthHeader, tok)
	rec = httptest.NewRecorder()
	bcs.HandleReceiveTransaction(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/transaction with raw token as peer sig: got %d, want 401", rec.Code)
	}
}

// mineRewardBlock mines a block above genesis. VerifyBlock requires exactly one
// protocol_mining_reward paid to the proposer when BlockNumber > 0.
func mineRewardBlock(prev []byte, number uint64) *Block {
	const miner = "miner"
	blk := NewBlock(prev, 0, number)
	blk.ProposerAddress = miner
	reward := NewTransaction(utils.BLOCKCHAIN_ADDRESS, miner, utils.MINING_REWARD, nil)
	reward.Type = "protocol_mining_reward"
	blk.Transactions = []*Transaction{reward}
	blk.MineBlock()
	return blk
}

// Chain with a real tip: genesis (0) then tip (1).
func hardeningChainWithTip(t *testing.T) (*BlockchainStruct, *Block) {
	t.Helper()
	bc := createTestBlockchain(t)
	tip := mineRewardBlock(bc.Blocks[0].Hash(), 1)
	if !tip.VerifyBlock() {
		t.Fatalf("test setup: tip does not verify")
	}
	bc.Blocks = append(bc.Blocks, tip)
	return bc, tip
}

func postBlock(t *testing.T, bcs *BlockchainServer, blk *Block) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]interface{}{"block": blk})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	bcs.handleReceiveBlock(rec, httptest.NewRequest(http.MethodPost, "/block", bytes.NewReader(body)))
	return rec
}

// A block that extends the tip but whose number is not above it is a
// "not greater than current last block number" rejection: 409.
func TestHardening_Block_NotGreaterThanTip_Is409(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc, tip := hardeningChainWithTip(t)
	bcs := peerTestServer(bc)

	blk := NewBlock(tip.Hash(), 0, 0)
	blk.ProposerAddress = "peer"
	blk.MineBlock()
	if !blk.VerifyBlock() {
		t.Fatalf("test setup: block does not verify")
	}
	if rec := postBlock(t, bcs, blk); rec.Code != http.StatusConflict {
		t.Fatalf("not-greater block: got %d, want 409 (body %q)", rec.Code, rec.Body.String())
	}
}

// Other validation failures stay 400. Re-sending the current tip fails the
// PrevHash check first (the tip's PrevHash is its parent's hash), so it is 400,
// not 409. This pins the behaviour that the earlier report got wrong.
func TestHardening_Block_ResentTip_IsPrevHash400(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc, tip := hardeningChainWithTip(t)
	bcs := peerTestServer(bc)

	rec := postBlock(t, bcs, tip)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("re-sent tip: got %d, want 400 (body %q)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "PrevHash") {
		t.Fatalf("re-sent tip: body %q does not report the PrevHash mismatch", rec.Body.String())
	}
}

// A re-sent genesis block is refused as an invalid block (400), not 409.
// The deterministic genesis (blockchain_struct.go init) is never mined, so it
// fails VerifyBlock's difficulty check (MINING_DIFFICULTY=1) before the
// "genesis block already present" branch in verifyBlockContext can run. That
// branch, and the 409 "already" mapping that serves it, is therefore not
// reachable through POST /block; this test pins the real behaviour.
func TestHardening_Block_ResentGenesis_IsInvalidBlock400(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc := createTestBlockchain(t) // Blocks[0] is the test genesis
	bcs := peerTestServer(bc)

	rec := postBlock(t, bcs, trueGenesisBlock.DeepCopy())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("re-sent genesis: got %d, want 400 (body %q)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "invalid block") {
		t.Fatalf("re-sent genesis: body %q does not report an invalid block", rec.Body.String())
	}
	if len(bc.Blocks) != 1 {
		t.Fatalf("re-sent genesis changed the chain: %d blocks", len(bc.Blocks))
	}
}

// Body caps, pinned with literal boundaries (not derived from the constants).
// Exactly at the cap: not 413 (the body reaches decode and fails there, 400).
// One byte over: 413.
func TestHardening_TxBodyCap_Boundaries(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bcs := peerTestServer(&BlockchainStruct{})
	send := func(n int) int {
		req := httptest.NewRequest(http.MethodPost, "/transaction", bytes.NewReader(bytes.Repeat([]byte("a"), n)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		bcs.HandleReceiveTransaction(rec, req)
		return rec.Code
	}
	if got := send(4 * 1024 * 1024); got == http.StatusRequestEntityTooLarge {
		t.Fatalf("tx body exactly 4 MiB refused as too large")
	}
	if got := send(4*1024*1024 + 1); got != http.StatusRequestEntityTooLarge {
		t.Fatalf("tx body 4 MiB + 1: got %d, want 413", got)
	}
}

func TestHardening_BlockBodyCap_Boundaries(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bcs := peerTestServer(&BlockchainStruct{})
	send := func(n int) int {
		req := httptest.NewRequest(http.MethodPost, "/block", bytes.NewReader(bytes.Repeat([]byte("a"), n)))
		rec := httptest.NewRecorder()
		bcs.handleReceiveBlock(rec, req)
		return rec.Code
	}
	if got := send(64 * 1024 * 1024); got == http.StatusRequestEntityTooLarge {
		t.Fatalf("block body exactly 64 MiB refused as too large")
	}
	if got := send(64*1024*1024 + 1); got != http.StatusRequestEntityTooLarge {
		t.Fatalf("block body 64 MiB + 1: got %d, want 413", got)
	}
}
