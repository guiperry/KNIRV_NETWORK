package nrvtrainer

import (
	"context"
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// Enforcement tests for option B (T-866): an invalid signature refuses the asset;
// unsigned and no-key frames stay report-only. Fixtures come from
// signature_status_test.go (writeCanonicalSigned, newMLDSAKey, runReportOnly,
// runRefused).

// A valid signature under the trusted key must pass through Train and reach the
// trainer, with no refusal.
func TestEnforceValidSignedTrainsThroughDispatcher(t *testing.T) {
	pk, sk := newMLDSAKey(t)
	pkBytes, err := pk.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "valid.nrv")
	writeCanonicalSigned(t, path, canonicalSpec{signKey: sk})

	result, trained := runReportOnly(t, path, MLDSA65Check(pkBytes))
	if trained != 1 {
		t.Fatalf("trained frames = %d, want 1 (valid signature must train)", trained)
	}
	if result.Asset.SignatureCounts[SignatureVerified] != 1 {
		t.Fatalf("counts = %v, want 1 verified", result.Asset.SignatureCounts)
	}
}

// With no trusted key, a tampered signed frame cannot verify as invalid (no key
// to check against), so it must stay report-only: it trains and is reported as
// verify-error.
func TestEnforceNoKeyTamperedStaysReportOnly(t *testing.T) {
	_, sk := newMLDSAKey(t)
	path := filepath.Join(t.TempDir(), "tampered-nokey.nrv")
	writeCanonicalSigned(t, path, canonicalSpec{signKey: sk, tamper: true})

	result, trained := runReportOnly(t, path, nil)
	if trained != 1 {
		t.Fatalf("trained frames = %d, want 1 (no-key must stay report-only)", trained)
	}
	s := result.Asset.SignatureCounts
	if s[SignatureInvalid] != 0 || s[SignatureVerifyError] != 1 {
		t.Fatalf("counts = %v, want 1 verify-error and 0 invalid", s)
	}
}

// The refusal error must name the frame but must not echo trusted-key material
// (base64 or hex prefix of the public key) into the message.
func TestEnforceRefusalLeaksNoKeyMaterial(t *testing.T) {
	pk, sk := newMLDSAKey(t)
	pkBytes, err := pk.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tampered-leak.nrv")
	writeCanonicalSigned(t, path, canonicalSpec{signKey: sk, tamper: true})

	err = runRefused(t, path, MLDSA65Check(pkBytes))
	msg := err.Error()
	secrets := []string{
		base64.StdEncoding.EncodeToString(pkBytes),
		fmt.Sprintf("%x", pkBytes[:16]),
	}
	for _, s := range secrets {
		if strings.Contains(msg, s) {
			t.Fatalf("refusal error leaks key material %q: %v", s, msg)
		}
	}
	if !strings.Contains(msg, "refusing to train") {
		t.Fatalf("error lacks refusal wording: %v", msg)
	}
}

// A refused asset must not reach any trainer, including every target listed in
// Options.Targets (not just the first).
func TestEnforceRefusedAssetReachesNoTrainer(t *testing.T) {
	pk, sk := newMLDSAKey(t)
	pkBytes, err := pk.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tampered-multi.nrv")
	writeCanonicalSigned(t, path, canonicalSpec{signKey: sk, tamper: true})

	calls := map[Target]int{}
	mk := func(name Target) *FuncTrainer {
		return &FuncTrainer{Name: name, Fn: func(_ context.Context, _ *Asset, _ Options) (TargetResult, error) {
			calls[name]++
			return TargetResult{}, nil
		}}
	}
	dispatcher := New(mk(TargetHASHER), mk(TargetHANDS))
	_, err = dispatcher.Train(context.Background(), path, Options{
		Targets:   []Target{TargetHASHER, TargetHANDS},
		Signature: MLDSA65Check(pkBytes),
	})
	if err == nil {
		t.Fatal("Train succeeded; want refusal")
	}
	if calls[TargetHASHER] != 0 || calls[TargetHANDS] != 0 {
		t.Fatalf("trainer calls = %v, want none on refused asset", calls)
	}
}
