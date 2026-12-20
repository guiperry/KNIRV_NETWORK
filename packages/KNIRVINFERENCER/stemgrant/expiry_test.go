package stemgrant

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

// T-231 C0 r1 (SUP 10:33 X-3): the signed envelope's expiry must equal the
// grant's expires_at. Refused at write; a stored record with a mismatch fails
// closed with a logged reason and is never rewritten.

// captureReasons replaces reasonLog for one test and returns the logged lines.
func captureReasons(t *testing.T) *[]string {
	t.Helper()
	var lines []string
	prev := reasonLog
	reasonLog = func(msg string, args ...any) { lines = append(lines, fmt.Sprint(append([]any{msg}, args...)...)) }
	t.Cleanup(func() { reasonLog = prev })
	return &lines
}

// signWithEnvelopeExpiry is the TEST-ONLY writer that bypasses SignGrant's check:
// a v2 record whose envelope expires at envExp, as an older writer may have stored.
func signWithEnvelopeExpiry(t *testing.T, g Grant, envExp time.Time) Record {
	t.Helper()
	payload, err := CanonicalGrantV2(g)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signing.SignMessage(fixedKey(0x11), signing.MessageEnvelope{
		SchemaVersion: signing.MessageSchemaVersion, Domain: GrantDomain, Purpose: GrantPurpose,
		ChainID: testChain, Nonce: "nonce-env-expiry", IssuedAtUnix: base.Add(-time.Minute).Unix(),
		ExpiresAtUnix: envExp.Unix(), Payload: payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	return Record{Schema: RecordSchemaV2, Grant: g, OwnerSignature: signed}
}

func TestSignGrantEnvelopeExpiryMustEqualGrant(t *testing.T) {
	g := sampleGrant() // expires_at = base + 1h
	grantExp := time.Unix(int64(g.ExpiresAtUnix), 0)
	for _, c := range []struct {
		name   string
		envExp time.Time
	}{
		{"shorter envelope", grantExp.Add(-time.Second)},
		{"longer envelope", grantExp.Add(time.Second)},
	} {
		name, envExp := c.name, c.envExp
		_, err := SignGrant(fixedKey(0x11), testChain, "nonce-"+strings.ReplaceAll(name, " ", "-"), g, base.Add(-time.Minute), envExp)
		if !errors.Is(err, ErrEnvelopeExpiry) {
			t.Fatalf("%s: want ErrEnvelopeExpiry, got %v", name, err)
		}
		want := fmt.Sprintf("(envelope %d, grant %d)", envExp.Unix(), g.ExpiresAtUnix)
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: error %q does not state %s", name, err, want)
		}
	}
	rec, err := SignGrant(fixedKey(0x11), testChain, "nonce-equal", g, base.Add(-time.Minute), grantExp)
	if err != nil {
		t.Fatalf("equal envelope: want accepted, got %v", err)
	}
	if err := VerifyStoredGrant(rec, rec.OwnerSignature.PublicKey, testChain, base); err != nil {
		t.Fatalf("equal envelope record: want verified, got %v", err)
	}
}

func TestStoredGrantEnvelopeExpiryMismatchFailsClosed(t *testing.T) {
	g := sampleGrant()
	grantExp := time.Unix(int64(g.ExpiresAtUnix), 0)
	pin := signWithEnvelopeExpiry(t, g, grantExp).OwnerSignature.PublicKey

	// Control: the bypass writer with EQUAL expiries verifies, so every refusal
	// below comes from the mismatch alone.
	if err := VerifyStoredGrant(signWithEnvelopeExpiry(t, g, grantExp), pin, testChain, base); err != nil {
		t.Fatalf("control: equal stored record: want verified, got %v", err)
	}
	zero := g
	zero.ExpiresAtUnix = 0
	cases := []struct {
		name   string
		g      Grant
		envExp time.Time
	}{
		{"stored shorter", g, grantExp.Add(-30 * time.Minute)},
		{"stored longer", g, grantExp.Add(30 * 24 * time.Hour)},
		{"stored no grant expiry", zero, grantExp},
	}
	for _, c := range cases {
		logs := captureReasons(t)
		rec := signWithEnvelopeExpiry(t, c.g, c.envExp)
		before, _ := json.Marshal(rec)
		err := VerifyStoredGrant(rec, pin, testChain, base)
		if !errors.Is(err, ErrEnvelopeExpiry) {
			t.Fatalf("%s: want ErrEnvelopeExpiry, got %v", c.name, err)
		}
		if len(*logs) != 1 {
			t.Fatalf("%s: want one logged reason, got %d", c.name, len(*logs))
		}
		line := (*logs)[0]
		for _, want := range []string{"envelope_expiry_mismatch", c.g.GrantID, fmt.Sprint(c.envExp.Unix()), fmt.Sprint(c.g.ExpiresAtUnix)} {
			if !strings.Contains(line, want) {
				t.Fatalf("%s: logged reason %q lacks %q", c.name, line, want)
			}
		}
		if after, _ := json.Marshal(rec); !bytes.Equal(before, after) {
			t.Fatalf("%s: record rewritten by verify", c.name)
		}
	}
}

// The store paths: a mismatched record already on disk is refused on read and
// the file is untouched; writing one over a valid record is refused and the
// valid record stays.
func TestStoredGrantEnvelopeExpiryMismatchStorePaths(t *testing.T) {
	g := sampleGrant()
	bad := signWithEnvelopeExpiry(t, g, time.Unix(int64(g.ExpiresAtUnix), 0).Add(-30*time.Minute))
	pin := bad.OwnerSignature.PublicKey

	dir := t.TempDir()
	data, err := json.MarshalIndent(bad, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, GrantRecordFile)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	logs := captureReasons(t)
	if _, err := ReadStoredGrant(dir, pin, testChain, base); !errors.Is(err, ErrEnvelopeExpiry) {
		t.Fatalf("read stored mismatch: want ErrEnvelopeExpiry, got %v", err)
	}
	if len(*logs) != 1 {
		t.Fatalf("read stored mismatch: want one logged reason, got %d", len(*logs))
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
		t.Fatal("read stored mismatch: file rewritten")
	}

	dir2 := t.TempDir()
	good, _ := ownedRecord(t, fixedKey(0x11))
	if err := WriteOwnerGrant(dir2, good, pin, testChain, base); err != nil {
		t.Fatalf("seed valid record: %v", err)
	}
	path2 := filepath.Join(dir2, GrantRecordFile)
	seeded, _ := os.ReadFile(path2)
	if err := WriteOwnerGrant(dir2, bad, pin, testChain, base); !errors.Is(err, ErrEnvelopeExpiry) {
		t.Fatalf("write mismatch: want ErrEnvelopeExpiry, got %v", err)
	}
	if got, _ := os.ReadFile(path2); !bytes.Equal(got, seeded) {
		t.Fatal("write mismatch: valid record replaced")
	}
}

// OQ-32 (SUP 20:02): a grant's validity window (expires_at - issued_at) must be
// in (0, 30 days]. Sign refuses a longer window at write; a stored record whose
// signed envelope carries a longer window fails closed with ErrExpiryWindow.
func TestGrantWindowCappedAt30Days(t *testing.T) {
	g := goldenGrant()
	g.ExpiresAtUnix = uint64(base.Add(30 * 24 * time.Hour).Unix())
	if _, err := SignGrant(fixedKey(0x11), testChain, "nonce-cap-ok", g, base, base.Add(30*24*time.Hour)); err != nil {
		t.Fatalf("window exactly 30 days: want accepted, got %v", err)
	}

	long := goldenGrant()
	long.ExpiresAtUnix = uint64(base.Add(30*24*time.Hour + time.Second).Unix())
	if _, err := SignGrant(fixedKey(0x11), testChain, "nonce-cap-long", long, base, base.Add(30*24*time.Hour+time.Second)); !errors.Is(err, ErrExpiryWindow) {
		t.Fatalf("window 30 days + 1s at sign: want ErrExpiryWindow, got %v", err)
	}

	// A record signed directly with a 31-day envelope (bypassing SignGrant) must fail closed on read.
	payload, err := CanonicalGrantV2(long)
	if err != nil {
		t.Fatalf("CanonicalGrantV2: %v", err)
	}
	signed, err := signing.SignMessage(fixedKey(0x11), signing.MessageEnvelope{
		SchemaVersion: signing.MessageSchemaVersion,
		Domain:        GrantDomain,
		Purpose:       GrantPurpose,
		ChainID:       testChain,
		Nonce:         "nonce-cap-raw",
		IssuedAtUnix:  base.Unix(),
		ExpiresAtUnix: base.Add(30*24*time.Hour + time.Second).Unix(),
		Payload:       payload,
	})
	if err != nil {
		t.Fatalf("raw SignMessage: %v", err)
	}
	rec := Record{Schema: RecordSchemaV2, Grant: long, OwnerSignature: signed}
	if err := VerifyStoredGrant(rec, signed.PublicKey, testChain, base); !errors.Is(err, ErrExpiryWindow) {
		t.Fatalf("stored 31-day window: want ErrExpiryWindow, got %v", err)
	}
}
