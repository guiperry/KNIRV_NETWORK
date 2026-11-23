package transformer

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

type chainStubSeen struct {
	body          []byte
	header        string
	headerPresent bool
}

// newChainAuthStub mirrors KNIRVCHAIN's POST /transaction peer check: when
// expectToken is set it recomputes HMAC-SHA256 over the raw body and answers
// 401 unless X-KNIRV-Peer-Auth matches.
func newChainAuthStub(t *testing.T, expectToken string, seen chan<- chainStubSeen) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Literal wire name, not the peerAuthHeader const (see mutant V2).
		_, present := r.Header[http.CanonicalHeaderKey("X-KNIRV-Peer-Auth")]
		got := r.Header.Get("X-KNIRV-Peer-Auth")
		seen <- chainStubSeen{body: body, header: got, headerPresent: present}

		if expectToken != "" {
			mac := hmac.New(sha256.New, []byte(expectToken))
			mac.Write(body)
			if !hmac.Equal([]byte(hex.EncodeToString(mac.Sum(nil))), []byte(got)) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]string{"tx_hash": "stub_tx_hash"})
	}))
}

// The raw body has deliberate whitespace: any re-marshal would change the bytes
// and break the MAC.
const chainAttestationRawTx = `{ "type" : "assertion_attestation",  "assertion_key": "k1" }`

func TestSubmitSignedChainTransaction_PeerAuthOverSentBytes(t *testing.T) {
	const token = "shared-peer-token"
	t.Setenv(internalAuthTokenEnv, token)

	seen := make(chan chainStubSeen, 1)
	srv := newChainAuthStub(t, token, seen)
	defer srv.Close()

	raw := json.RawMessage(chainAttestationRawTx)
	hash, err := SubmitSignedChainTransaction(context.Background(), srv.URL, raw)
	if err != nil {
		t.Fatalf("expected accept with correct peer auth, got %v", err)
	}
	if hash != "stub_tx_hash" {
		t.Errorf("tx hash = %q, want stub_tx_hash", hash)
	}

	got := <-seen
	if !got.headerPresent {
		t.Fatal("X-KNIRV-Peer-Auth missing with token set")
	}
	if !bytes.Equal(got.body, []byte(chainAttestationRawTx)) {
		t.Errorf("received body was re-encoded:\n got %s\nwant %s", got.body, chainAttestationRawTx)
	}
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write(got.body)
	if want := hex.EncodeToString(mac.Sum(nil)); got.header != want {
		t.Errorf("header = %q, want HMAC over received body %q", got.header, want)
	}
}

func TestSubmitSignedChainTransaction_NoPeerAuthWhenTokenUnset(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")

	seen := make(chan chainStubSeen, 1)
	srv := newChainAuthStub(t, "", seen)
	defer srv.Close()

	if _, err := SubmitSignedChainTransaction(context.Background(), srv.URL, json.RawMessage(chainAttestationRawTx)); err != nil {
		t.Fatalf("SubmitSignedChainTransaction: %v", err)
	}
	if got := <-seen; got.headerPresent {
		t.Errorf("X-KNIRV-Peer-Auth sent with token unset: %q", got.header)
	}
}

func TestSubmitSignedChainTransaction_WrongTokenRejected(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "client-token")

	seen := make(chan chainStubSeen, 1)
	srv := newChainAuthStub(t, "chain-token", seen)
	defer srv.Close()

	if _, err := SubmitSignedChainTransaction(context.Background(), srv.URL, json.RawMessage(chainAttestationRawTx)); err == nil {
		t.Fatal("expected rejection when the MAC key differs from the chain's token")
	}
	<-seen
}
