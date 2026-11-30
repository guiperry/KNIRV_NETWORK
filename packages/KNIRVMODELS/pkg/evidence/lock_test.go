//go:build linux || darwin

package evidence

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// contendedWriteBudget bounds the serialized stress run. Each writer may wait the product's
// writerLockWait (2 s) inside OpenWritable and then hold the lock for contendedHoldAllowance
// while its batch finishes. The flock serializes the writers, so the whole run needs about
// one hold per writer. The children stop retrying at this deadline; the parent waits
// contendedGrace past it (for process start and exit) before it kills anything.
const contendedHoldAllowance = 3 * time.Second

const contendedGrace = 15 * time.Second

func contendedWriteBudget(writers int) time.Duration {
	return time.Duration(writers) * (writerLockWait + contendedHoldAllowance)
}

// The helper below is run as a second process (the test binary re-executed). It holds the
// writer lock until its stdin closes or the parent kills it.
func TestHelperHoldWriterLock(t *testing.T) {
	dir := os.Getenv("EVIDENCE_HOLD_DIR")
	if dir == "" {
		t.Skip("helper process only")
	}
	ix, err := OpenWritable(dir, "")
	if err != nil {
		fmt.Println("ERR " + err.Error())
		os.Exit(3)
	}
	defer ix.Close()
	fmt.Println("READY")
	io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

// TestHelperContendedWriter is run by TestContendedProcessWrites. Each child takes the
// writer lock, writes one distinct batch, and exits. It is intentionally a separate
// process so flock contention is real rather than process-local.
func TestHelperContendedWriter(t *testing.T) {
	dir, id := os.Getenv("EVIDENCE_STRESS_DIR"), os.Getenv("EVIDENCE_STRESS_ID")
	if dir == "" || id == "" {
		t.Skip("helper process only")
	}
	deadlineNanos, perr := strconv.ParseInt(os.Getenv("EVIDENCE_STRESS_DEADLINE"), 10, 64)
	if perr != nil {
		fmt.Fprintln(os.Stderr, "deadline:", perr)
		os.Exit(5)
	}
	deadline := time.Unix(0, deadlineNanos)
	var ix *Index
	var err error
	for {
		ix, err = OpenWritable(dir, "")
		if !errors.Is(err, ErrIndexLocked) || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "open:", err)
		os.Exit(3)
	}
	defer ix.Close()
	if _, err := ix.Ingest(Batch{Tier: TierReference, Docs: []Doc{{ID: id, Title: id, Text: "contended writer " + id, License: "CC0"}}}); err != nil {
		fmt.Fprintln(os.Stderr, "ingest:", err)
		os.Exit(4)
	}
}

func ingestOne(t *testing.T, ix *Index, id, text string) {
	t.Helper()
	if _, err := ix.Ingest(Batch{Tier: TierReference, Docs: []Doc{{ID: id, Title: id, Text: text, License: "CC0"}}}); err != nil {
		t.Fatal(err)
	}
}

// While a writer holds the lock, a plain Open must not repair the torn tail of docs.jsonl,
// must not write anything, and must refuse writes. Once the writer closes, the next Open
// repairs as before.
func TestOpenWhileWriterHoldsLockRepairsNothing(t *testing.T) {
	dir := t.TempDir()
	w, err := OpenWritable(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	ingestOne(t, w, "a", "Mount Everest is 8849 metres high.")
	docs := filepath.Join(dir, "docs.jsonl")
	f, err := os.OpenFile(docs, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"key":"torn`); err != nil { // an unfinished final append
		t.Fatal(err)
	}
	f.Close()
	before, _ := os.ReadFile(docs)

	r, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if !r.ReadOnly() {
		t.Fatal("a plain Open while a writer holds the lock should be read-only")
	}
	if _, err := r.Ingest(Batch{Tier: TierReference, Docs: []Doc{{ID: "b", Text: "x", License: "CC0"}}}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only ingest: want ErrReadOnly, got %v", err)
	}
	if err := r.Compact(2); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only compact: want ErrReadOnly, got %v", err)
	}
	after, _ := os.ReadFile(docs)
	if string(before) != string(after) {
		t.Fatal("a read-only open rewrote docs.jsonl")
	}
	if r.Status().Spans == 0 {
		t.Fatal("read-only handle cannot see the writer's committed batch")
	}
	r.Close()

	w.Close()
	ix, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.ReadOnly() {
		t.Fatal("open after the writer closed should be writable")
	}
	after2, _ := os.ReadFile(docs)
	if len(after2) >= len(before) {
		t.Fatal("torn tail was not repaired by the next writer-free open")
	}
}

// A second process holding the writer lock: OpenWritable is refused, a plain Open is
// read-only, and both succeed once the child is killed. The child is killed by the PID of
// the process this test started.
func TestWriterLockHeldByAnotherProcess(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldWriterLock$")
	cmd.Env = append(os.Environ(), "EVIDENCE_HOLD_DIR="+dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	killed := false
	defer func() {
		if !killed {
			stdin.Close()
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	sc := bufio.NewScanner(stdout)
	ready := false
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "ERR ") {
			t.Fatalf("child could not take the lock: %s", line)
		}
		if line == "READY" {
			ready = true
			break
		}
	}
	if !ready {
		t.Fatalf("child pid %d did not signal ready", pid)
	}

	if _, err := OpenWritable(dir, ""); !errors.Is(err, ErrIndexLocked) {
		t.Fatalf("writer while another process holds the lock: want ErrIndexLocked, got %v", err)
	}
	r, err := Open(dir, "")
	if err != nil {
		t.Fatalf("read-only open while another process writes: %v", err)
	}
	if !r.ReadOnly() {
		t.Fatal("plain Open did not detect the other process's writer lock")
	}
	if _, err := r.Ingest(Batch{Tier: TierReference, Docs: []Doc{{ID: "z", Text: "x", License: "CC0"}}}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("ingest on read-only handle: want ErrReadOnly, got %v", err)
	}
	r.Close()

	// Kill the child we started, by its PID, and wait for it.
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill pid %d: %v", pid, err)
	}
	cmd.Wait()
	killed = true

	w, err := OpenWritable(dir, "")
	if err != nil {
		t.Fatalf("writer after the other process exited: %v", err)
	}
	w.Close()
}

// A read-only handle must not start the witness drain loop, since the loop writes the
// witness ledger. The writer's handle does start it.
func TestReadOnlyHandleDoesNotStartWitnessScheduler(t *testing.T) {
	dir := t.TempDir()
	w, err := OpenWritable(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ingestOne(t, w, "a", "Mount Everest is 8849 metres high.")
	r, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if !r.ReadOnly() {
		t.Fatal("expected a read-only handle while the writer holds the lock")
	}
	r.StartWitnessScheduler(context.Background(), &SeederWitnesser{})
	if r.witnessDone != nil {
		r.StopWitnessScheduler()
		t.Fatal("a read-only handle started the witness drain loop")
	}
	r.Close()
	w.StartWitnessScheduler(context.Background(), &SeederWitnesser{})
	if w.witnessDone == nil {
		t.Fatal("the writer handle did not start the witness drain loop")
	}
}

// A handle from a plain Open is writable while nothing else holds the lock, but a write
// takes the writer lock for itself. While another handle holds it, the write is refused
// rather than interleaved with that writer, and it succeeds once the lock is free.
func TestPlainHandleWriteTakesWriterLock(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.ReadOnly() {
		t.Fatal("a plain Open with no writer should be writable")
	}
	w, err := OpenWritable(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Ingest(Batch{Tier: TierReference, Docs: []Doc{{ID: "p", Text: "x", License: "CC0"}}}); !errors.Is(err, ErrIndexLocked) {
		t.Fatalf("write while another handle holds the writer lock: want ErrIndexLocked, got %v", err)
	}
	if err := p.Compact(2); !errors.Is(err, ErrIndexLocked) {
		t.Fatalf("compact while another handle holds the writer lock: want ErrIndexLocked, got %v", err)
	}
	w.Close()
	ingestOne(t, p, "p", "Mount Everest is 8849 metres high.")
	if p.Status().Spans == 0 {
		t.Fatal("write after the lock was released did not index")
	}
}

// A plain handle opened before another writer must refresh segHigh under its write lock,
// rather than reusing the other writer's segment name.
func TestPlainHandleSegHighRefresh(t *testing.T) {
	dir := t.TempDir()
	plain, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	writer, err := OpenWritable(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	ingestOne(t, writer, "writer", "writer's segment")
	writer.Close()
	ingestOne(t, plain, "plain", "plain handle's later segment")
	for _, name := range []string{"seg-000001", "seg-000002"} {
		if _, err := os.Stat(filepath.Join(dir, "segments", name)); err != nil {
			t.Fatalf("%s was not preserved: %v", name, err)
		}
	}
}

// Compact reaches takeWriteLock too: a handle made read-only by an active writer must be
// refused before it can change the on-disk segment set.
func TestCompactOnReadOnlyHandleRefused(t *testing.T) {
	dir := t.TempDir()
	writer, err := OpenWritable(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	reader, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if !reader.ReadOnly() {
		t.Fatal("plain Open while a writer holds the lock should be read-only")
	}
	if err := reader.Compact(2); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("compact on read-only handle: want ErrReadOnly, got %v", err)
	}
}

// The scheduler's raw drain error can carry arbitrary witness details. Its log must carry
// only the classified error, not the raw text or an index path.
func TestWitnessSchedulerDrainFailureLogCarriesNoRawError(t *testing.T) {
	dir := t.TempDir()
	ix, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	ingestOne(t, ix, "witness", "create a pending witness entry")

	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(previous)
	raw := fmt.Errorf("witness endpoint failed at %s", dir)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		ix.witnessSchedulerLoop(ctx, failingWitnesser{err: raw})
		close(done)
	}()
	time.Sleep(WitnessSchedulerInterval + time.Second)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("witness scheduler did not stop")
	}
	logged := buf.String()
	if !strings.Contains(logged, "evidence witness scheduler: drain error: error class") {
		t.Fatalf("no classified drain error in log: %q", logged)
	}
	if strings.Contains(logged, raw.Error()) || strings.Contains(logged, dir) {
		t.Fatalf("drain log carries raw error details: %q", logged)
	}
}

// Eight independently-started writers contend for the same flock. Every child is bounded
// and, on timeout, stopped only through the literal PID captured from that child.
func TestContendedProcessWrites(t *testing.T) {
	const writers = 8
	dir := t.TempDir()
	type child struct {
		cmd *exec.Cmd
		out *bytes.Buffer
		id  string
		pid int
	}
	children := make([]child, 0, writers)
	budget := contendedWriteBudget(writers)
	deadline := time.Now().Add(budget)
	stopStarted := func() {
		for _, c := range children {
			if c.cmd.Process != nil {
				_ = c.cmd.Process.Kill()
			}
		}
		for _, c := range children {
			_ = c.cmd.Wait()
		}
	}
	for i := 0; i < writers; i++ {
		id := fmt.Sprintf("stress-%02d", i)
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperContendedWriter$")
		cmd.Env = append(os.Environ(), "EVIDENCE_STRESS_DIR="+dir, "EVIDENCE_STRESS_ID="+id,
			"EVIDENCE_STRESS_DEADLINE="+strconv.FormatInt(deadline.UnixNano(), 10))
		out := &bytes.Buffer{}
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			stopStarted()
			t.Fatal(err)
		}
		children = append(children, child{cmd: cmd, out: out, id: id, pid: cmd.Process.Pid})
	}
	type result struct {
		child child
		err   error
	}
	results := make(chan result, writers)
	for _, c := range children {
		go func(c child) { results <- result{child: c, err: c.cmd.Wait()} }(c)
	}
	timer := time.NewTimer(budget + contendedGrace)
	defer timer.Stop()
	var failures []string
	for remaining := writers; remaining > 0; remaining-- {
		select {
		case result := <-results:
			if result.err != nil {
				failures = append(failures, fmt.Sprintf("child %s pid %d: %v: %s", result.child.id, result.child.pid, result.err, result.child.out.String()))
			}
		case <-timer.C:
			for _, c := range children {
				t.Logf("stopping timed-out child pid %d", c.pid)
				_ = c.cmd.Process.Kill()
			}
			for i := 0; i < remaining; i++ {
				<-results
			}
			t.Fatalf("contended writer children exceeded %s", budget+contendedGrace)
		}
	}
	if len(failures) != 0 {
		t.Fatalf("contended writer failures: %s", strings.Join(failures, "; "))
	}
	ix, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if got := ix.Status().Spans; got != writers {
		t.Fatalf("contended writes: want %d spans, got %d", writers, got)
	}
}

// A writer that finds the lock held waits about 2 s inside OpenWritable before it gives up.
// This pins that wait on a real held lock. The 2 s is a literal on purpose: the test must fail
// if the product's writerLockWait changes. In-process is enough: flock is per open file, so a
// second handle in the same process conflicts with the first.
func TestOpenWritableWaitsOnHeldLock(t *testing.T) {
	const wantWait = 2 * time.Second
	dir := t.TempDir()
	holder, err := OpenWritable(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	start := time.Now()
	_, err = OpenWritable(dir, "")
	elapsed := time.Since(start)
	if !errors.Is(err, ErrIndexLocked) {
		t.Fatalf("OpenWritable on a held lock: want ErrIndexLocked, got %v", err)
	}
	if elapsed < wantWait {
		t.Fatalf("OpenWritable gave up after %s, before the %s writer wait", elapsed, wantWait)
	}
	if elapsed > wantWait+5*time.Second { // generous upper bound for a loaded host
		t.Fatalf("OpenWritable waited %s on a held lock, want about %s", elapsed, wantWait)
	}
}

// If the lock file cannot be opened, the lock cannot be checked. Open must then fail closed:
// read-only, nothing repaired, no write. OpenWritable must refuse as well.
func TestUnreadableLockFailsClosed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod does not stop root")
	}
	dir := t.TempDir()
	w, err := OpenWritable(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	ingestOne(t, w, "a", "Mount Everest is 8849 metres high.")
	w.Close()
	lp := filepath.Join(dir, lockFileName)
	if err := os.Chmod(lp, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(lp, 0o640) })

	r, err := Open(dir, "")
	if err != nil {
		t.Fatalf("plain Open with an unreadable lock: %v", err)
	}
	defer r.Close()
	if !r.ReadOnly() {
		t.Fatal("an unreadable lock must leave the handle read-only")
	}
	if _, err := r.Ingest(Batch{Tier: TierReference, Docs: []Doc{{ID: "z", Text: "x", License: "CC0"}}}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("ingest on a fail-closed handle: want ErrReadOnly, got %v", err)
	}
	if _, err := OpenWritable(dir, ""); err == nil {
		t.Fatal("OpenWritable with an unreadable lock must fail")
	}
}
