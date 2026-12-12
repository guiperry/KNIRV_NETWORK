package oracle

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/replication"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/governance"
	"go.uber.org/zap"
)

// T-196 (M0-R4): authenticated replication pulls are limited by a per-signer
// token bucket (default burst 8, refill 4/s) instead of one pull per second.

func newPullLimitOracle(t *testing.T) *Oracle {
	t.Helper()
	seedSDKCore(t)
	owner, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultOracleConfig()
	cfg.Mode = ModeActive
	cfg.OwnerPrivateKey = owner.PrivateKeyHex()
	cfg.DataDir = t.TempDir()
	cfg.DBBackend = "memory"
	o, err := NewOracle(cfg, zap.NewNop())
	if err != nil {
		t.Fatalf("new oracle: %v", err)
	}
	return o
}

func newPullSigner(t *testing.T) (*crypto.KeyPair, knirvsigning.RemoteSigner) {
	t.Helper()
	key, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(key.PrivateKeyHex())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := knirvsigning.NewLocalSigner(raw)
	if err != nil {
		t.Fatal(err)
	}
	return key, signer
}

func registerPullValidator(t *testing.T, o *Oracle) knirvsigning.RemoteSigner {
	t.Helper()
	key, signer := newPullSigner(t)
	minStake := o.GetGovernanceSystem().GetNetworkParameters().MinValidatorStake
	if _, err := o.GetGovernanceSystem().RegisterValidator(&governance.ValidatorRegistration{
		Address:        key.Address,
		PubKey:         []byte{0x02, 0x04},
		StakedAmount:   new(big.Int).Add(minStake, big.NewInt(1)),
		CommissionRate: 0.1,
	}); err != nil {
		t.Fatalf("register pull validator: %v", err)
	}
	return signer
}

func signedPull(t *testing.T, o *Oracle, signer knirvsigning.RemoteSigner, nonce string, now time.Time) knirvsigning.SignedMessage {
	t.Helper()
	signed, err := replication.SignPull(signer, replication.PullRequest{ChainID: o.config.ChainID, Nonce: nonce, Timestamp: now.Unix()})
	if err != nil {
		t.Fatalf("sign pull: %v", err)
	}
	return signed
}

func pullHeader(t *testing.T, signed knirvsigning.SignedMessage) string {
	t.Helper()
	body, err := json.Marshal(signed)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(body)
}

func pullCount(s *ReplicationSource) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pullBuckets)
}

func TestPullBucketBurstThenRefill(t *testing.T) {
	o := newPullLimitOracle(t)
	signer := registerPullValidator(t, o)
	source := o.Replication()
	now := time.Now()
	n := 0
	pull := func(at time.Time) error {
		n++
		return source.AuthorizePull(pullHeader(t, signedPull(t, o, signer, fmt.Sprintf("burst-%d", n), at)), at)
	}

	// 9 pulls at the same instant: the first 8 (the burst) pass, the 9th is limited.
	for i := 1; i <= DefaultReplicationPullBurst; i++ {
		if err := pull(now); err != nil {
			t.Fatalf("pull %d within the burst refused: %v", i, err)
		}
	}
	err := pull(now)
	var limited *PullRateLimitedError
	if !errors.As(err, &limited) {
		t.Fatalf("9th pull: got %v, want *PullRateLimitedError", err)
	}
	if errors.Is(err, replication.ErrPullAuth) {
		t.Fatalf("rate limit must not be reported as an auth failure: %v", err)
	}
	if limited.RetryAfter != 250*time.Millisecond || limited.RetryAfterSeconds() != 1 {
		t.Fatalf("retry after = %s (%ds), want 250ms (1s)", limited.RetryAfter, limited.RetryAfterSeconds())
	}

	// One token comes back after 1/refill = 250ms, and only one.
	if err := pull(now.Add(250 * time.Millisecond)); err != nil {
		t.Fatalf("pull after refill refused: %v", err)
	}
	if err := pull(now.Add(250 * time.Millisecond)); !errors.As(err, &limited) {
		t.Fatalf("second pull after one refill: got %v, want rate limited", err)
	}

	// A long idle refills to the burst, never above it.
	later := now.Add(time.Hour)
	for i := 1; i <= DefaultReplicationPullBurst; i++ {
		if err := pull(later); err != nil {
			t.Fatalf("pull %d after idle refused: %v", i, err)
		}
	}
	if err := pull(later); !errors.As(err, &limited) {
		t.Fatalf("pull past a refilled burst: got %v, want rate limited", err)
	}

	// A clock that moves backwards refills nothing.
	if err := pull(later.Add(-time.Minute)); !errors.As(err, &limited) {
		t.Fatalf("pull with an earlier clock: got %v, want rate limited", err)
	}
}

func TestPullBucketOnlyAfterSignatureAndValidatorChecks(t *testing.T) {
	o := newPullLimitOracle(t)
	validator := registerPullValidator(t, o)
	source := o.Replication()
	now := time.Now()

	// An unknown (non-validator) signer is refused by the verifier every
	// time, never as rate limited, and gets no bucket. (The SDK classifies the
	// refusal; any non-rate-limit error is a refusal here.)
	var limited *PullRateLimitedError
	_, stranger := newPullSigner(t)
	for i := 0; i < 20; i++ {
		err := source.AuthorizePull(pullHeader(t, signedPull(t, o, stranger, fmt.Sprintf("stranger-%d", i), now)), now)
		if err == nil || errors.As(err, &limited) {
			t.Fatalf("unknown signer pull %d: got %v, want a verifier refusal", i, err)
		}
	}
	// A forged pull that claims the validator's address but is signed by
	// another key is refused and does not spend the validator's bucket.
	for i := 0; i < 20; i++ {
		forged := signedPull(t, o, stranger, fmt.Sprintf("forged-%d", i), now)
		forged.Address = validator.Address()
		if err := source.AuthorizePull(pullHeader(t, forged), now); err == nil || errors.As(err, &limited) {
			t.Fatalf("forged pull %d: got %v, want a verifier refusal", i, err)
		}
	}
	for _, header := range []string{"", "!!not-base64!!", base64.StdEncoding.EncodeToString([]byte("{not json"))} {
		if err := source.AuthorizePull(header, now); !errors.Is(err, replication.ErrPullAuth) {
			t.Fatalf("garbled header %q: got %v, want ErrPullAuth", header, err)
		}
	}
	if got := pullCount(source); got != 0 {
		t.Fatalf("buckets after unauthenticated pulls = %d, want 0", got)
	}

	// The validator's burst is untouched. A replayed nonce is refused before
	// the bucket and spends no token either.
	first := pullHeader(t, signedPull(t, o, validator, "valid-0", now))
	if err := source.AuthorizePull(first, now); err != nil {
		t.Fatalf("first validator pull: %v", err)
	}
	for i := 0; i < 5; i++ {
		if err := source.AuthorizePull(first, now); !errors.Is(err, replication.ErrPullAuth) {
			t.Fatalf("replayed nonce: got %v, want ErrPullAuth", err)
		}
	}
	for i := 1; i < DefaultReplicationPullBurst; i++ {
		if err := source.AuthorizePull(pullHeader(t, signedPull(t, o, validator, fmt.Sprintf("valid-%d", i), now)), now); err != nil {
			t.Fatalf("validator pull %d refused: %v", i, err)
		}
	}
	if err := source.AuthorizePull(pullHeader(t, signedPull(t, o, validator, "valid-over", now)), now); !errors.As(err, &limited) {
		t.Fatalf("validator pull past the burst: got %v, want rate limited", err)
	}
	if got := pullCount(source); got != 1 {
		t.Fatalf("buckets = %d, want 1 (the validator only)", got)
	}
}

func TestPullLimitConfiguration(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		t.Setenv(envReplicationPullBurst, "")
		t.Setenv(envReplicationPullRefill, "")
		burst, refill, err := replicationPullLimits()
		if err != nil || burst != 8 || refill != 4 {
			t.Fatalf("defaults = %v, %v, %v; want 8, 4, nil", burst, refill, err)
		}
	})
	t.Run("set", func(t *testing.T) {
		t.Setenv(envReplicationPullBurst, "2")
		t.Setenv(envReplicationPullRefill, "0.5")
		burst, refill, err := replicationPullLimits()
		if err != nil || burst != 2 || refill != 0.5 {
			t.Fatalf("set = %v, %v, %v; want 2, 0.5, nil", burst, refill, err)
		}
		o := newPullLimitOracle(t)
		signer := registerPullValidator(t, o)
		now := time.Now()
		for i := 0; i < 2; i++ {
			if err := o.Replication().AuthorizePull(pullHeader(t, signedPull(t, o, signer, fmt.Sprintf("cfg-%d", i), now)), now); err != nil {
				t.Fatalf("pull %d within a burst of 2: %v", i, err)
			}
		}
		var limited *PullRateLimitedError
		err = o.Replication().AuthorizePull(pullHeader(t, signedPull(t, o, signer, "cfg-over", now)), now)
		if !errors.As(err, &limited) || limited.RetryAfter != 2*time.Second {
			t.Fatalf("third pull: got %v, want rate limited, retry after 2s", err)
		}
	})
	for _, bad := range []struct{ burst, refill string }{
		{"0", ""}, {"-1", ""}, {"1.5", ""}, {"x", ""},
		{"", "0"}, {"", "-4"}, {"", "x"}, {"", "NaN"}, {"", "Inf"},
	} {
		t.Run("invalid "+bad.burst+"/"+bad.refill, func(t *testing.T) {
			t.Setenv(envReplicationPullBurst, bad.burst)
			t.Setenv(envReplicationPullRefill, bad.refill)
			if _, _, err := replicationPullLimits(); err == nil {
				t.Fatalf("burst %q refill %q accepted", bad.burst, bad.refill)
			}
		})
	}
}
