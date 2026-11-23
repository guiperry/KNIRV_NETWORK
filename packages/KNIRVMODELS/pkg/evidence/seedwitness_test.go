package evidence

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultWitnessSocketPathParity(t *testing.T) {
	// Pin parity with pipeline/3_DATA_SEEDER/pkg/seedwitness.SocketPath (separate
	// module, cannot import). Both must resolve to the same seed-witness socket for
	// the same app-data dir so the verifier reaches the seeder (repo rule 20).
	const wantRel = "sockets/seed-witness.sock"
	const fallback = "/var/lib/knirvserver"

	t.Setenv("KNIRV_APP_DATA_DIR", "/tmp/knirv-appdata")
	if got, want := DefaultWitnessSocketPath(), filepath.Join("/tmp/knirv-appdata", wantRel); got != want {
		t.Fatalf("DefaultWitnessSocketPath() with KNIRV_APP_DATA_DIR set = %q, want %q (must match seedwitness.SocketPath)", got, want)
	}
	t.Setenv("KNIRV_APP_DATA_DIR", "")
	if got, want := DefaultWitnessSocketPath(), filepath.Join(fallback, wantRel); got != want {
		t.Fatalf("DefaultWitnessSocketPath() fallback = %q, want %q (must match seedwitness.SocketPath fallback)", got, want)
	}
}

func TestParseRoot(t *testing.T) {
	raw, _ := hex.DecodeString("deadbeef")
	cases := []string{
		"sha256:" + hex.EncodeToString(raw),
		"0x" + hex.EncodeToString(raw),
		hex.EncodeToString(raw),
	}
	for _, c := range cases {
		got, err := parseRoot(c)
		if err != nil {
			t.Fatalf("parseRoot(%q): %v", c, err)
		}
		if string(got) != string(raw) {
			t.Fatalf("parseRoot(%q)=%x want %x", c, got, raw)
		}
	}
}

// testRootPoWBits is the root PoW difficulty the seeder commits to. It is repeated
// here as a literal, and not taken from witnessRootPoWBits or verifyRootPoW, so the
// helpers below decide which seeds are "good" or "bad" independently of the code
// under test. A mutant of verifyRootPoW therefore cannot make a helper fail in
// setup; it can only make the reason assertions fail.
const testRootPoWBits = 8

// testPoWZeroBits returns the leading zero bits of double-SHA256(root||seed),
// computed inline (independent of verifyRootPoW and leadingZeroBits).
func testPoWZeroBits(root, seed []byte) int {
	first := sha256.Sum256(append(append([]byte(nil), root...), seed...))
	second := sha256.Sum256(first[:])
	bits := 0
	for _, b := range second {
		for i := 7; i >= 0; i-- {
			if b&(1<<uint(i)) != 0 {
				return bits
			}
			bits++
		}
	}
	return bits
}

// mineSeed finds a 32-byte seed whose root PoW meets the difficulty, so the
// "valid" test always exercises an attestation the client should accept.
func mineSeed(t *testing.T, root []byte) []byte {
	t.Helper()
	var seed [32]byte
	for n := uint32(0); n < 1<<22; n++ {
		binary.BigEndian.PutUint32(seed[:4], n)
		if testPoWZeroBits(root, seed[:]) >= testRootPoWBits {
			return seed[:]
		}
	}
	t.Fatal("mineSeed: no valid seed found within bound")
	return nil
}

// badSeed finds a 32-byte seed whose root PoW definitely fails the difficulty,
// so the "invalid PoW" negative test is deterministic.
func badSeed(t *testing.T, root []byte) []byte {
	t.Helper()
	var seed [32]byte
	for n := uint32(0); n < 1<<22; n++ {
		binary.BigEndian.PutUint32(seed[:4], n)
		if testPoWZeroBits(root, seed[:]) < testRootPoWBits {
			return seed[:]
		}
	}
	t.Fatal("badSeed: could not find a failing seed")
	return nil
}

// mineShortSeed finds a seed of the wrong length (n bytes) whose root PoW meets
// difficulty. Such a seed is rejected only by the length check: a PoW-passing seed
// isolates that guard, where a random short seed would usually fail the PoW instead.
func mineShortSeed(t *testing.T, root []byte, n int) []byte {
	t.Helper()
	seed := make([]byte, n)
	for c := uint32(0); c < 1<<22; c++ {
		binary.BigEndian.PutUint32(seed[:4], c)
		if testPoWZeroBits(root, seed) >= testRootPoWBits {
			return seed
		}
	}
	t.Fatal("mineShortSeed: no PoW-passing seed of the wrong length found within bound")
	return nil
}

// assertionJSON builds a seeder /witness/assertion response body for a committed
// root. It mirrors the real server contract (3_DATA_SEEDER/pkg/storage/seed_writer.go
// RootAssertionView): Root and Seed are base64.
func assertionJSON(root, seed []byte) string {
	return fmt.Sprintf(`{"id":"abc","kind":"seeder-pow","root":%q,"ref":"rec-1","seed":%q}`,
		base64.StdEncoding.EncodeToString(root), base64.StdEncoding.EncodeToString(seed))
}

// startFakeSeeder serves an in-process fake of the seeder socket protocol (no
// CUDA, no real seeder) over the canonical /witness/* routes the real server mounts
// (pkg/seedwitness/server.go). Every /witness/assertion returns assertionJSON verbatim.
func startFakeSeeder(t *testing.T, assertionJSON string) string {
	t.Helper()
	// Unix socket paths are capped at 108 bytes. t.TempDir() embeds the (long) subtest
	// name plus a variable-length random suffix, which pushed the path over the limit
	// (bind: invalid argument). A short MkdirTemp dir keeps the path well under it.
	dir, err := os.MkdirTemp("", "sw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "seed-witness.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/witness/submit", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "abc"})
	})
	mux.HandleFunc("/witness/assertion", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("id") != "abc" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(assertionJSON))
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); ln.Close() })
	return sock
}

// TestSeederWitnesser exercises the client against a valid PoW attestation.
func TestSeederWitnesser(t *testing.T) {
	root := []byte{1, 2, 3, 4}
	seed := mineSeed(t, root)
	sock := startFakeSeeder(t, assertionJSON(root, seed))
	w := &SeederWitnesser{SocketPath: sock, PollTimeout: 2 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	att, err := w.Witness(ctx, WitnessEntry{BatchID: "b1", Root: "sha256:" + hex.EncodeToString(root)})
	if err != nil {
		t.Fatalf("Witness: %v", err)
	}
	if att.Kind != "seeder-pow" {
		t.Fatalf("kind = %q want seeder-pow", att.Kind)
	}
	if att.Ref != "rec-1" {
		t.Fatalf("ref = %q want rec-1", att.Ref)
	}
}

// TestSeederWitnesserRejectsForgedAttestation ensures the client does NOT trust a
// 200 from the seeder when the returned root/seed/PoW do not revalidate
// (pi_3_9 audit, finding 2).
//
// Each case asserts the SPECIFIC rejection reason, not just err != nil. The
// production code (seedwitness.go) returns plain errors with no sentinels, so the
// reason is matched by a stable message substring of the check that must fire:
//
//	wrong root  -> "does not match queued root"  root-binding check in committed()
//	seed length -> "seed length 31 != 32"        length guard in verifyRootPoW()
//	invalid PoW -> "leading zero bits"           PoW guard in verifyRootPoW()
//
// (Witness wraps these with %w, so the substring is present in err.Error().)
// The client has no signature check, so there is no signature case here.
func TestSeederWitnesserRejectsForgedAttestation(t *testing.T) {
	root := []byte{1, 2, 3, 4}
	goodSeed := mineSeed(t, root)

	cases := []struct {
		name   string
		json   string
		reason string
	}{
		{
			name:   "wrong root",
			json:   assertionJSON([]byte{9, 9, 9, 9}, goodSeed),
			reason: "does not match queued root",
		},
		{
			name: "seed not 32 bytes",
			json: fmt.Sprintf(`{"id":"abc","kind":"seeder-pow","root":%q,"ref":"rec-1","seed":%q}`,
				base64.StdEncoding.EncodeToString(root), base64.StdEncoding.EncodeToString(mineShortSeed(t, root, 31))),
			reason: "seed length 31 != 32",
		},
		{
			name: "invalid PoW",
			json: fmt.Sprintf(`{"id":"abc","kind":"seeder-pow","root":%q,"ref":"rec-1","seed":%q}`,
				base64.StdEncoding.EncodeToString(root), base64.StdEncoding.EncodeToString(badSeed(t, root))),
			reason: "leading zero bits",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sock := startFakeSeeder(t, c.json)
			w := &SeederWitnesser{SocketPath: sock, PollTimeout: 2 * time.Second}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, err := w.Witness(ctx, WitnessEntry{BatchID: "b1", Root: "sha256:" + hex.EncodeToString(root)})
			if err == nil {
				t.Fatalf("Witness accepted forged attestation (%s)", c.name)
			}
			if !strings.Contains(err.Error(), c.reason) {
				t.Fatalf("Witness rejected forged attestation (%s) for the wrong reason: got %q, want it to contain %q",
					c.name, err.Error(), c.reason)
			}
		})
	}
}
