package ledger

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// noNewlineFixture writes two complete records and returns the path and the file
// bytes with the final '\n' removed: a complete record whose newline was lost.
// Synthetic fixture only.
func noNewlineFixture(t *testing.T) (string, []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state_log.json")
	lg, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	for _, to := range []string{"a1", "b2"} {
		if _, err := lg.Append(KindWalletRegister, WalletRegister{Address: to}); err != nil {
			t.Fatalf("append %s: %v", to, err)
		}
	}
	if err := lg.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	noNL := raw[:len(raw)-1]
	if err := os.WriteFile(path, noNL, 0600); err != nil {
		t.Fatal(err)
	}
	return path, noNL
}

// A complete record whose final newline was lost must stay on a line of its own
// when the ledger is appended to. Without the leading newline the two records share
// one line, the next restart marks that line torn at record 2, and the operator cut
// would remove record 2 and the acknowledged record 3. Both commit paths are checked.
func TestNoNewlineThenAppendRestartKeepsEveryRecord(t *testing.T) {
	for _, tc := range []struct {
		name   string
		commit func(*Log) error
	}{
		{"append", func(lg *Log) error {
			_, err := lg.Append(KindWalletRegister, WalletRegister{Address: "c3"})
			return err
		}},
		{"append batch", func(lg *Log) error {
			_, err := lg.AppendBatch([]BatchEntry{{KindWalletRegister, WalletRegister{Address: "c3"}}})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := noNewlineFixture(t)
			lg, err := Open(path)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			if lg.Broken() || lg.Len() != 2 {
				t.Fatalf("reopen before append: broken=%v len=%d, want clean with 2 records", lg.Broken(), lg.Len())
			}
			if err := tc.commit(lg); err != nil {
				t.Fatalf("append after newline loss: %v", err)
			}
			if err := lg.Close(); err != nil {
				t.Fatal(err)
			}

			restarted, err := Open(path)
			if err != nil {
				t.Fatalf("restart: %v", err)
			}
			defer restarted.Close()
			if restarted.Broken() {
				t.Fatalf("restart marked the ledger broken: %v", restarted.broken)
			}
			if restarted.Len() != 3 {
				t.Fatalf("restart loaded %d records, want 3", restarted.Len())
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if n := bytes.Count(raw, []byte("\n")); n != 3 || raw[len(raw)-1] != '\n' {
				t.Fatalf("file has %d newlines, want 3 lines ending in a newline", n)
			}
			if _, torn, err := TornTailOffset(path); err != nil || torn {
				t.Fatalf("restarted log: TornTailOffset torn=%v err=%v, want not torn", torn, err)
			}
		})
	}
}

// If the process dies while writing the newline and the record after it, the torn
// line is the new record only. The complete record before it stays, and the operator
// cut removes just the torn line, leaving the log with its newline restored.
func TestCrashMidCommitAfterNewlineLossCutsOnlyTheNewRecord(t *testing.T) {
	path, noNL := noNewlineFixture(t)
	partial := append(append([]byte{}, noNL...), '\n')
	lastStart := int64(len(partial))
	partial = append(partial, []byte(`{"seq":3,"kind":"wallet_register"`)...)
	if err := os.WriteFile(path, partial, 0600); err != nil {
		t.Fatal(err)
	}

	lg, err := Open(path)
	if err != nil {
		t.Fatalf("open after crash: %v", err)
	}
	if !lg.Broken() || !errors.Is(lg.broken, ErrTornTail) {
		t.Fatalf("torn new record: broken=%v cause=%v, want ErrTornTail", lg.Broken(), lg.broken)
	}
	if lg.Len() != 2 {
		t.Fatalf("loaded %d records, want the 2 complete ones", lg.Len())
	}
	lg.Close()

	off, torn, err := TornTailOffset(path)
	if err != nil || !torn || off != lastStart {
		t.Fatalf("TornTailOffset = (%d,%v,%v), want (%d,true,nil)", off, torn, err, lastStart)
	}
	if err := TruncateTornTailAt(path, off); err != nil {
		t.Fatalf("truncate torn line: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, partial[:lastStart]) {
		t.Fatalf("after cut file is %d bytes, want the %d-byte complete prefix", len(got), lastStart)
	}
	clean, err := Open(path)
	if err != nil {
		t.Fatalf("reopen after cut: %v", err)
	}
	defer clean.Close()
	if clean.Broken() || clean.Len() != 2 {
		t.Fatalf("after cut broken=%v len=%d, want writable with 2 records", clean.Broken(), clean.Len())
	}
}

// Commit helpers for the newline tests. Each commit adds one record or one batch line.
func appendWallet(addr string) func(*Log) error {
	return func(lg *Log) error {
		_, err := lg.Append(KindWalletRegister, WalletRegister{Address: addr})
		return err
	}
}

func batchWallet(addr string) func(*Log) error {
	return func(lg *Log) error {
		_, err := lg.AppendBatch([]BatchEntry{{KindWalletRegister, WalletRegister{Address: addr}}})
		return err
	}
}

// The first commit after a newline loss writes the missing newline. A second commit
// must not write another one: that would leave a blank line in the log. Every commit
// is one line, so the file ends with exactly one newline per record, and the restart
// loads every record.
func TestNoNewlineReopenThenTwoCommitsWritesNoBlankLine(t *testing.T) {
	for _, tc := range []struct {
		name    string
		commits []func(*Log) error
	}{
		{"append twice", []func(*Log) error{appendWallet("c3"), appendWallet("d4")}},
		{"batch twice", []func(*Log) error{batchWallet("c3"), batchWallet("d4")}},
		{"append then batch", []func(*Log) error{appendWallet("c3"), batchWallet("d4")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := noNewlineFixture(t)
			lg, err := Open(path)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			for i, commit := range tc.commits {
				if err := commit(lg); err != nil {
					t.Fatalf("commit %d after newline loss: %v", i+1, err)
				}
			}
			if err := lg.Close(); err != nil {
				t.Fatal(err)
			}

			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			want := 2 + len(tc.commits)
			if bytes.Contains(raw, []byte("\n\n")) {
				t.Fatalf("log has a blank line: %q", raw)
			}
			if n := bytes.Count(raw, []byte("\n")); n != want || raw[len(raw)-1] != '\n' {
				t.Fatalf("file has %d newlines, want %d lines ending in a newline", n, want)
			}

			restarted, err := Open(path)
			if err != nil {
				t.Fatalf("restart: %v", err)
			}
			defer restarted.Close()
			if restarted.Broken() || restarted.Len() != want {
				t.Fatalf("restart broken=%v len=%d, want clean with %d records", restarted.Broken(), restarted.Len(), want)
			}
			if _, torn, err := TornTailOffset(path); err != nil || torn {
				t.Fatalf("restarted log: TornTailOffset torn=%v err=%v, want not torn", torn, err)
			}
		})
	}
}
