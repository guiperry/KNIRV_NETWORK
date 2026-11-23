package ledger

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// tornFixture writes a three-record log under a fresh temp dir and returns its
// path, its bytes, and the byte offset where its last line starts. Fixture only.
func tornFixture(t *testing.T) (path string, raw []byte, lastStart int) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "state_log.json")
	lg, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	for _, to := range []string{"a1", "b2", "c3"} {
		if _, err := lg.Append(KindWalletRegister, WalletRegister{Address: to}); err != nil {
			t.Fatalf("append %s: %v", to, err)
		}
	}
	if err := lg.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := raw[:len(raw)-1] // drop the final '\n'
	lastStart = bytes.LastIndexByte(body, '\n') + 1
	return path, raw, lastStart
}

// Every cut strictly inside the last line (after its first byte, before its closing
// brace) is a torn write: the log must load the two complete records, be marked
// broken, refuse appends with ErrTornTail, and leave the file unchanged.
func TestTornTailAtEveryOffsetInsideLastLineMarksBrokenAndRefusesAppend(t *testing.T) {
	_, raw, lastStart := tornFixture(t)
	end := len(raw) - 1 // index of the final '\n'
	dir := t.TempDir()
	cuts := 0
	for cut := lastStart + 1; cut <= end-1; cut++ {
		cuts++
		p := filepath.Join(dir, fmt.Sprintf("cut_%d.json", cut))
		if err := os.WriteFile(p, raw[:cut], 0600); err != nil {
			t.Fatal(err)
		}
		lg, err := Open(p)
		if err != nil {
			t.Fatalf("cut %d: open must load the complete prefix, got %v", cut, err)
		}
		if !lg.Broken() {
			t.Fatalf("cut %d: torn tail must mark the ledger broken", cut)
		}
		if !errors.Is(lg.broken, ErrTornTail) {
			t.Fatalf("cut %d: broken cause = %v, want ErrTornTail", cut, lg.broken)
		}
		if lg.Len() != 2 {
			t.Fatalf("cut %d: loaded %d records, want the 2 complete ones", cut, lg.Len())
		}
		if !bytes.Contains([]byte(lg.broken.Error()), []byte("after 2 complete records")) {
			t.Fatalf("cut %d: broken message must count the loaded records: %v", cut, lg.broken)
		}
		_, err = lg.Append(KindWalletRegister, WalletRegister{Address: "d4"})
		if !errors.Is(err, errLogBroken) || !errors.Is(err, ErrTornTail) {
			t.Fatalf("cut %d: append err = %v, want errLogBroken and ErrTornTail", cut, err)
		}
		if _, err := lg.AppendBatch([]BatchEntry{{KindWalletRegister, WalletRegister{Address: "e5"}}}); !errors.Is(err, ErrTornTail) {
			t.Fatalf("cut %d: batch append err = %v, want ErrTornTail", cut, err)
		}
		lg.Close()
		if st, _ := os.Stat(p); st.Size() != int64(cut) {
			t.Fatalf("cut %d: refused append changed the file (size %d)", cut, st.Size())
		}
		off, torn, err := TornTailOffset(p)
		if err != nil || !torn || off != int64(lastStart) {
			t.Fatalf("cut %d: TornTailOffset = (%d,%v,%v), want (%d,true,nil)", cut, off, torn, err, lastStart)
		}
	}
	if cuts == 0 {
		t.Fatal("no cuts exercised")
	}
}

// A last line that decodes is never torn, even without its final newline. Its
// record must load and the ledger must stay writable.
func TestCompleteLastRecordIsNeverTorn(t *testing.T) {
	_, raw, _ := tornFixture(t)
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"with newline", raw},
		{"newline missing", raw[:len(raw)-1]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "state_log.json")
			if err := os.WriteFile(p, tc.data, 0600); err != nil {
				t.Fatal(err)
			}
			lg, err := Open(p)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			defer lg.Close()
			if lg.Broken() {
				t.Fatal("complete last record must not mark the ledger broken")
			}
			if lg.Len() != 3 {
				t.Fatalf("loaded %d records, want 3", lg.Len())
			}
			if off, torn, err := TornTailOffset(p); err != nil || torn {
				t.Fatalf("TornTailOffset = (%d,%v,%v) for a complete record", off, torn, err)
			}
		})
	}
}

// A clean ledger is not broken, the torn check reports nothing, and the file is not
// changed by either.
func TestCleanLedgerIsNotBrokenAndUntouched(t *testing.T) {
	path, raw, _ := tornFixture(t)
	lg, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if lg.Broken() {
		t.Fatal("clean ledger must not be broken")
	}
	if _, err := lg.Append(KindWalletRegister, WalletRegister{Address: "d4"}); err != nil {
		t.Fatalf("clean ledger must accept appends: %v", err)
	}
	lg.Close()
	if _, torn, _ := TornTailOffset(path); torn {
		t.Fatal("clean ledger reported torn")
	}
	after, _ := os.ReadFile(path)
	if !bytes.HasPrefix(after, raw) {
		t.Fatal("clean ledger bytes changed by the check or by an unrelated append")
	}
}

// TruncateTornTailAt cuts exactly the torn line and nothing else, and refuses any
// other offset or any log that has no torn tail.
func TestTruncateTornTailAtCutsOnlyTheTornLine(t *testing.T) {
	_, raw, lastStart := tornFixture(t)
	end := len(raw) - 1
	dir := t.TempDir()
	for _, cut := range []int{lastStart + 1, (lastStart + end) / 2, end - 1} {
		p := filepath.Join(dir, fmt.Sprintf("cut_%d.json", cut))
		if err := os.WriteFile(p, raw[:cut], 0600); err != nil {
			t.Fatal(err)
		}
		if err := TruncateTornTailAt(p, int64(lastStart)+1); err == nil {
			t.Fatalf("cut %d: wrong offset must be refused", cut)
		}
		if st, _ := os.Stat(p); st.Size() != int64(cut) {
			t.Fatalf("cut %d: refused truncate changed the file", cut)
		}
		if err := TruncateTornTailAt(p, int64(lastStart)); err != nil {
			t.Fatalf("cut %d: truncate at torn line start: %v", cut, err)
		}
		got, _ := os.ReadFile(p)
		if !bytes.Equal(got, raw[:lastStart]) {
			t.Fatalf("cut %d: after truncate file is %d bytes, want the %d-byte complete prefix", cut, len(got), lastStart)
		}
		lg, err := Open(p)
		if err != nil {
			t.Fatal(err)
		}
		if lg.Broken() || lg.Len() != 2 {
			t.Fatalf("cut %d: after truncate broken=%v len=%d, want writable with 2 records", cut, lg.Broken(), lg.Len())
		}
		if _, err := lg.Append(KindWalletRegister, WalletRegister{Address: "d4"}); err != nil {
			t.Fatalf("cut %d: writes must be allowed after truncation: %v", cut, err)
		}
		lg.Close()
	}

	clean := filepath.Join(dir, "clean.json")
	if err := os.WriteFile(clean, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := TruncateTornTailAt(clean, int64(lastStart)); err == nil {
		t.Fatal("a log with no torn tail must not be truncated")
	}
	if got, _ := os.ReadFile(clean); !bytes.Equal(got, raw) {
		t.Fatal("clean log changed by a refused truncate")
	}
}

// A complete last record with its newline missing is not torn, so it is never cut.
func TestTruncateRefusesCompleteRecordWithoutNewline(t *testing.T) {
	_, raw, _ := tornFixture(t)
	p := filepath.Join(t.TempDir(), "state_log.json")
	noNL := raw[:len(raw)-1]
	if err := os.WriteFile(p, noNL, 0600); err != nil {
		t.Fatal(err)
	}
	if err := TruncateTornTailAt(p, int64(bytes.LastIndexByte(noNL, '\n')+1)); err == nil {
		t.Fatal("complete record without newline must not be truncated")
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, noNL) {
		t.Fatal("complete record was changed")
	}
}

// Q100: an undecodable record must keep failing closed. Every record kind is given
// a payload that cannot decode into its struct; replay must fail, not skip it.
func TestUndecodableRecordPayloadFailsClosed(t *testing.T) {
	kinds := []string{
		KindGenesis, KindTokenMint, KindTokenBurn, KindTokenTransfer, KindTokenFee,
		KindWalletRegister, KindValidatorUpsert, KindValidatorRemove, KindProposalUpsert,
		KindVoteCast, KindParamsSet, KindGovernanceState, KindBondHold, KindBondRelease,
	}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state_log.json")
			lg, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			// A valid hash chain around a payload that is a JSON string, not an object.
			if _, err := lg.Append(kind, "not-an-object"); err != nil {
				t.Fatalf("append: %v", err)
			}
			lg.Close()

			reopened, err := Open(path)
			if err != nil {
				t.Fatalf("a well-formed line must load: %v", err)
			}
			defer reopened.Close()
			if reopened.Broken() {
				t.Fatal("a well-formed but undecodable payload is not a torn tail")
			}
			state, err := Replay(reopened.Records())
			if err == nil {
				t.Fatalf("kind %s: replay accepted an undecodable payload (state %v)", kind, state != nil)
			}
			if state != nil {
				t.Fatalf("kind %s: replay returned state with an error", kind)
			}
		})
	}
}

// An undecodable line in the middle of the log (not the tail) is never skipped.
func TestUndecodableMiddleLineFailsOpen(t *testing.T) {
	_, raw, lastStart := tornFixture(t)
	mid := append([]byte{}, raw[:lastStart]...)
	mid = append(mid, []byte("{\"seq\":\n")...)
	mid = append(mid, raw[lastStart:]...)
	p := filepath.Join(t.TempDir(), "state_log.json")
	if err := os.WriteFile(p, mid, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p); err == nil {
		t.Fatal("undecodable middle line must fail Open")
	}
}
