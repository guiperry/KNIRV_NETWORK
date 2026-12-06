package stemgrant

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

func TestWriteValidOwnerUpdateAccepted(t *testing.T) {
	dir := t.TempDir()
	rec, pin := ownedRecord(t, fixedKey(0x11))
	if err := WriteOwnerGrant(dir, rec, pin, testChain, base); err != nil {
		t.Fatalf("valid owner update rejected: %v", err)
	}
	back, err := ReadStoredGrant(dir, pin, testChain, base)
	if err != nil {
		t.Fatalf("written record does not verify on read: %v", err)
	}
	if back.Grant.GrantID != rec.Grant.GrantID {
		t.Fatalf("read back wrong grant: %q", back.Grant.GrantID)
	}
	if _, err := os.Stat(filepath.Join(dir, GrantRecordFile)); err != nil {
		t.Fatalf("record file missing: %v", err)
	}
}

func TestWriteUnsignedRejected(t *testing.T) {
	dir := t.TempDir()
	rec, pin := ownedRecord(t, fixedKey(0x11))
	rec.OwnerSignature = signing.SignedMessage{}
	if err := WriteOwnerGrant(dir, rec, pin, testChain, base); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("unsigned update: want ErrUnsigned, got %v", err)
	}
	assertNoRecord(t, dir)
}

func TestWriteStemEditedRejected(t *testing.T) {
	dir := t.TempDir()
	rec, pin := ownedRecord(t, fixedKey(0x11))
	rec.Grant.CapabilityIDs = append(rec.Grant.CapabilityIDs, "cap.deploy")
	if err := WriteOwnerGrant(dir, rec, pin, testChain, base); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("Stem-edited update: want ErrBadSignature, got %v", err)
	}
	assertNoRecord(t, dir)
}

func TestWriteWrongSignerRejected(t *testing.T) {
	dir := t.TempDir()
	rec, _ := ownedRecord(t, fixedKey(0x22))
	_, ownerPin := ownedRecord(t, fixedKey(0x11))
	if err := WriteOwnerGrant(dir, rec, ownerPin, testChain, base); !errors.Is(err, ErrWrongSigner) {
		t.Fatalf("wrong-signer update: want ErrWrongSigner, got %v", err)
	}
	assertNoRecord(t, dir)
}

func TestMountOnlyOwnerSignedUpdate(t *testing.T) {
	dir := t.TempDir()
	rec, _ := ownedRecord(t, fixedKey(0x22))
	_, ownerPin := ownedRecord(t, fixedKey(0x11))
	if err := MountGrant(dir, rec, ownerPin, testChain, base); !errors.Is(err, ErrWrongSigner) {
		t.Fatalf("mount with wrong signer: want ErrWrongSigner, got %v", err)
	}
	assertNoRecord(t, dir)
}

// (a) A rejected update over an existing valid record leaves that record
// byte-identical and leaves no other file (no temp file) in the directory.
func TestRejectedUpdateLeavesExistingRecordIdentical(t *testing.T) {
	dir := t.TempDir()
	rec, pin := ownedRecord(t, fixedKey(0x11))
	if err := WriteOwnerGrant(dir, rec, pin, testChain, base); err != nil {
		t.Fatalf("seed valid record: %v", err)
	}
	before, err := os.ReadFile(filepath.Join(dir, GrantRecordFile))
	if err != nil {
		t.Fatalf("read seeded record: %v", err)
	}

	unsigned, _ := ownedRecord(t, fixedKey(0x11))
	unsigned.OwnerSignature = signing.SignedMessage{}
	stemEdited, _ := ownedRecord(t, fixedKey(0x11))
	stemEdited.Grant.CapabilityIDs = append(stemEdited.Grant.CapabilityIDs, "cap.deploy")
	wrongSigner, _ := ownedRecord(t, fixedKey(0x22))

	cases := []struct {
		name string
		rec  Record
		want error
	}{
		{"unsigned", unsigned, ErrUnsigned},
		{"stem-edited", stemEdited, ErrBadSignature},
		{"wrong-signer", wrongSigner, ErrWrongSigner},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := WriteOwnerGrant(dir, c.rec, pin, testChain, base); !errors.Is(err, c.want) {
				t.Fatalf("want %v, got %v", c.want, err)
			}
			after, err := os.ReadFile(filepath.Join(dir, GrantRecordFile))
			if err != nil {
				t.Fatalf("existing record gone after rejected update: %v", err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("existing record changed by rejected update")
			}
			assertOnlyRecord(t, dir)
		})
	}
}

// (b) Expiry: a grant whose envelope expiresAt is in the past is rejected by
// both the write path and the read path. A control at a valid time shows the
// same record is accepted, so the rejection is caused by time alone.
func TestExpiredGrantRejected(t *testing.T) {
	rec, err := SignGrant(fixedKey(0x11), testChain, "nonce-expiry", sampleGrant(), base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatalf("SignGrant: %v", err)
	}
	pin := rec.OwnerSignature.PublicKey
	late := base.Add(2 * time.Hour)

	if err := VerifyStoredGrant(rec, pin, testChain, base); err != nil {
		t.Fatalf("control: valid-time verify rejected: %v", err)
	}
	if err := VerifyStoredGrant(rec, pin, testChain, late); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("expired grant verify: want ErrBadSignature, got %v", err)
	}

	dir := t.TempDir()
	if err := WriteOwnerGrant(dir, rec, pin, testChain, late); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("expired write: want ErrBadSignature, got %v", err)
	}
	assertNoRecord(t, dir)

	if err := WriteOwnerGrant(dir, rec, pin, testChain, base); err != nil {
		t.Fatalf("control: valid-time write rejected: %v", err)
	}
	if _, err := ReadStoredGrant(dir, pin, testChain, late); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("expired read: want ErrBadSignature, got %v", err)
	}
}

// (c) Chain-ID mismatch: a grant signed for one chain is rejected on another,
// on both the write path and the read path.
func TestChainIDMismatchRejected(t *testing.T) {
	const otherChain = "knirv-other-1"
	dir := t.TempDir()
	rec, pin := ownedRecord(t, fixedKey(0x11))

	if err := WriteOwnerGrant(dir, rec, pin, otherChain, base); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("chain mismatch write: want ErrBadSignature, got %v", err)
	}
	assertNoRecord(t, dir)

	if err := WriteOwnerGrant(dir, rec, pin, testChain, base); err != nil {
		t.Fatalf("control: same-chain write rejected: %v", err)
	}
	if _, err := ReadStoredGrant(dir, pin, otherChain, base); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("chain mismatch read: want ErrBadSignature, got %v", err)
	}
	if _, err := ReadStoredGrant(dir, pin, testChain, base); err != nil {
		t.Fatalf("control: same-chain read rejected: %v", err)
	}
}

// (d) ErrSchema: an unknown or empty schema is refused on write, and a stored
// record whose schema was changed on disk is refused on read.
func TestUnknownSchemaRejected(t *testing.T) {
	for _, schema := range []string{"knirv.stem_grant.v0", ""} {
		t.Run("write-"+schema, func(t *testing.T) {
			dir := t.TempDir()
			rec, pin := ownedRecord(t, fixedKey(0x11))
			rec.Schema = schema
			if err := WriteOwnerGrant(dir, rec, pin, testChain, base); !errors.Is(err, ErrSchema) {
				t.Fatalf("write schema %q: want ErrSchema, got %v", schema, err)
			}
			assertNoRecord(t, dir)
		})
	}

	t.Run("read", func(t *testing.T) {
		dir := t.TempDir()
		rec, pin := ownedRecord(t, fixedKey(0x11))
		if err := WriteOwnerGrant(dir, rec, pin, testChain, base); err != nil {
			t.Fatalf("seed valid record: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, GrantRecordFile))
		if err != nil {
			t.Fatalf("read seeded record: %v", err)
		}
		var stored Record
		if err := json.Unmarshal(data, &stored); err != nil {
			t.Fatalf("decode seeded record: %v", err)
		}
		stored.Schema = "knirv.stem_grant.v0"
		tampered, err := json.MarshalIndent(stored, "", "  ")
		if err != nil {
			t.Fatalf("encode tampered record: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, GrantRecordFile), tampered, 0o600); err != nil {
			t.Fatalf("write tampered record: %v", err)
		}
		if _, err := ReadStoredGrant(dir, pin, testChain, base); !errors.Is(err, ErrSchema) {
			t.Fatalf("read unknown schema: want ErrSchema, got %v", err)
		}
	})
}

// assertOnlyRecord fails unless the directory holds exactly the record file.
func assertOnlyRecord(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != GrantRecordFile {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("want only %s in dir, got %v", GrantRecordFile, names)
	}
}

func assertNoRecord(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, GrantRecordFile)); !os.IsNotExist(err) {
		t.Fatalf("rejected update left a record on disk (err=%v)", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("rejected update left files: %d entries", len(entries))
	}
}

// rewriteStored applies mutate to the record file in dir and writes it back
// without verification, simulating an on-disk edit by a Stem.
func rewriteStored(t *testing.T, dir string, mutate func(*Record)) {
	t.Helper()
	path := filepath.Join(dir, GrantRecordFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read stored record: %v", err)
	}
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("decode stored record: %v", err)
	}
	mutate(&rec)
	out, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatalf("encode stored record: %v", err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatalf("write stored record: %v", err)
	}
}

// (a) A valid owner overwrite of an existing valid record is accepted and
// replaces it.
func TestValidOverwriteAccepted(t *testing.T) {
	dir := t.TempDir()
	first, pin := ownedRecord(t, fixedKey(0x11))
	if err := WriteOwnerGrant(dir, first, pin, testChain, base); err != nil {
		t.Fatalf("seed record: %v", err)
	}
	second := first
	second.Grant.GrantID = "grant-2"
	second, err := SignGrant(fixedKey(0x11), testChain, "nonce-2", second.Grant, base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatalf("SignGrant: %v", err)
	}
	if err := WriteOwnerGrant(dir, second, pin, testChain, base); err != nil {
		t.Fatalf("valid overwrite rejected: %v", err)
	}
	back, err := ReadStoredGrant(dir, pin, testChain, base)
	if err != nil {
		t.Fatalf("overwritten record does not verify: %v", err)
	}
	if back.Grant.GrantID != "grant-2" {
		t.Fatalf("overwrite not applied: grant %q", back.Grant.GrantID)
	}
	assertOnlyRecord(t, dir)
}

// (b) Read-path rejects: an on-disk record edited after signing is refused by
// ReadStoredGrant with the same error the write path gives.
func TestReadRejectsTamperedStoredRecord(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Record)
		pin    func(pin []byte) []byte
		want   error
	}{
		{"stem-edited", func(r *Record) { r.Grant.CapabilityIDs = append(r.Grant.CapabilityIDs, "cap.deploy") }, nil, ErrBadSignature},
		{"unsigned", func(r *Record) { r.OwnerSignature = signing.SignedMessage{} }, nil, ErrUnsigned},
		{"wrong-pinned-owner", func(r *Record) {}, func(pin []byte) []byte { return fixedKey(0x22) }, ErrWrongSigner},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			rec, pin := ownedRecord(t, fixedKey(0x11))
			if err := WriteOwnerGrant(dir, rec, pin, testChain, base); err != nil {
				t.Fatalf("seed record: %v", err)
			}
			rewriteStored(t, dir, c.mutate)
			readPin := pin
			if c.pin != nil {
				// A pin that is not the signer's key: derive it from a different owner.
				_, other := ownedRecord(t, fixedKey(0x22))
				readPin = other
			}
			if _, err := ReadStoredGrant(dir, readPin, testChain, base); !errors.Is(err, c.want) {
				t.Fatalf("read %s: want %v, got %v", c.name, c.want, err)
			}
		})
	}
}

// (b) ReadStoredGrant error paths: a missing file and malformed JSON are errors,
// never a zero-value record.
func TestReadStoredGrantErrorPaths(t *testing.T) {
	_, pin := ownedRecord(t, fixedKey(0x11))

	t.Run("missing-file", func(t *testing.T) {
		dir := t.TempDir()
		rec, err := ReadStoredGrant(dir, pin, testChain, base)
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing file: want os.ErrNotExist, got %v", err)
		}
		if rec.Schema != "" {
			t.Fatalf("missing file returned a non-zero record")
		}
	})

	t.Run("malformed-json", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, GrantRecordFile), []byte("{not json"), 0o600); err != nil {
			t.Fatalf("write malformed record: %v", err)
		}
		if _, err := ReadStoredGrant(dir, pin, testChain, base); err == nil {
			t.Fatalf("malformed JSON: want error, got nil")
		}
	})
}

// (b) MountGrant positive case: an owner-signed update mounts and reads back.
func TestMountGrantPositive(t *testing.T) {
	dir := t.TempDir()
	rec, pin := ownedRecord(t, fixedKey(0x11))
	if err := MountGrant(dir, rec, pin, testChain, base); err != nil {
		t.Fatalf("owner-signed mount rejected: %v", err)
	}
	back, err := ReadStoredGrant(dir, pin, testChain, base)
	if err != nil {
		t.Fatalf("mounted record does not verify on read: %v", err)
	}
	if back.Grant.GrantID != rec.Grant.GrantID {
		t.Fatalf("mounted wrong grant: %q", back.Grant.GrantID)
	}
	assertOnlyRecord(t, dir)
}

// (f) Grant-level expiry on the write, mount and read paths. Expired records
// are refused with ErrExpired and leave the directory unchanged; zero expiry
// is accepted; expires == now is the rejected boundary.
func TestGrantExpiryWriteMountRead(t *testing.T) {
	exp := uint64(base.Add(time.Hour).Unix())
	rec, pin := expiringRecord(t, exp)
	late := base.Add(2 * time.Hour)

	t.Run("write-expired", func(t *testing.T) {
		dir := t.TempDir()
		if err := WriteOwnerGrant(dir, rec, pin, testChain, late); !errors.Is(err, ErrExpired) {
			t.Fatalf("expired write: want ErrExpired, got %v", err)
		}
		assertNoRecord(t, dir)
	})

	t.Run("mount-expired", func(t *testing.T) {
		dir := t.TempDir()
		if err := MountGrant(dir, rec, pin, testChain, late); !errors.Is(err, ErrExpired) {
			t.Fatalf("expired mount: want ErrExpired, got %v", err)
		}
		assertNoRecord(t, dir)
	})

	t.Run("write-boundary-expires-equals-now", func(t *testing.T) {
		dir := t.TempDir()
		if err := WriteOwnerGrant(dir, rec, pin, testChain, base.Add(time.Hour)); !errors.Is(err, ErrExpired) {
			t.Fatalf("expires == now write: want ErrExpired, got %v", err)
		}
		assertNoRecord(t, dir)
	})

	t.Run("read-expired", func(t *testing.T) {
		dir := t.TempDir()
		if err := WriteOwnerGrant(dir, rec, pin, testChain, base); err != nil {
			t.Fatalf("control: valid-time write rejected: %v", err)
		}
		if _, err := ReadStoredGrant(dir, pin, testChain, late); !errors.Is(err, ErrExpired) {
			t.Fatalf("expired read: want ErrExpired, got %v", err)
		}
	})

	t.Run("zero-expiry-accepted", func(t *testing.T) {
		dir := t.TempDir()
		zero, zpin := expiringRecord(t, 0)
		later := base.Add(30 * 24 * time.Hour) // inside the envelope validity window (1 year)
		if err := WriteOwnerGrant(dir, zero, zpin, testChain, later); err != nil {
			t.Fatalf("zero grant expiry write rejected: %v", err)
		}
		if _, err := ReadStoredGrant(dir, zpin, testChain, later); err != nil {
			t.Fatalf("zero grant expiry read rejected: %v", err)
		}
	})
}

// (g) Expires == now on the mount and read paths. The write path and the
// verify path already pin this boundary (TestGrantExpiryWriteMountRead,
// TestGrantExpiryVerify); this covers the remaining two entry points.
func TestGrantExpiryBoundaryReadAndMount(t *testing.T) {
	exp := uint64(base.Add(time.Hour).Unix())
	rec, pin := expiringRecord(t, exp)
	boundary := base.Add(time.Hour)

	t.Run("mount-boundary-expires-equals-now", func(t *testing.T) {
		dir := t.TempDir()
		if err := MountGrant(dir, rec, pin, testChain, boundary); !errors.Is(err, ErrExpired) {
			t.Fatalf("expires == now mount: want ErrExpired, got %v", err)
		}
		assertNoRecord(t, dir)
	})

	t.Run("read-boundary-expires-equals-now", func(t *testing.T) {
		dir := t.TempDir()
		if err := WriteOwnerGrant(dir, rec, pin, testChain, base); err != nil {
			t.Fatalf("control: valid-time write rejected: %v", err)
		}
		if _, err := ReadStoredGrant(dir, pin, testChain, boundary); !errors.Is(err, ErrExpired) {
			t.Fatalf("expires == now read: want ErrExpired, got %v", err)
		}
	})
}

// (h) Negative now. Pins the observed contract: on the current SDK path a
// pre-1970 now fails closed at the signature layer (ErrBadSignature), before
// the expiry branch is reached. If an SDK change makes this pass, review
// record.go's now.Unix() >= 0 guard before accepting it.
func TestGrantExpiryNegativeNowPinned(t *testing.T) {
	exp := uint64(base.Add(time.Hour).Unix())
	rec, pin := expiringRecord(t, exp)
	negative := time.Unix(-10, 0)
	if err := VerifyStoredGrant(rec, pin, testChain, negative); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("negative now, expiring grant: want ErrBadSignature, got %v", err)
	}

	zero, zpin := expiringRecord(t, 0)
	if err := VerifyStoredGrant(zero, zpin, testChain, negative); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("negative now, zero-expiry grant: want ErrBadSignature, got %v", err)
	}
}
