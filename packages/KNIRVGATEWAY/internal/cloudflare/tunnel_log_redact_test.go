package cloudflare

import (
	"bytes"
	"log"
	"strings"
	"testing"
)

// borderedToken has a border: its 6-byte prefix "K7Q2X9" is also its suffix.
// Its occurrences can therefore overlap, and the stream "K7Q2X9MZ4T" repeated
// holds an occurrence every 10 bytes. Uppercase letters and digits only, so
// any byte of it in the log is detectable (the log has no timestamp here).
const borderedToken = "K7Q2X9MZ4TK7Q2X9"

// borderedPeriod is one period of the bordered token's self-overlapping stream.
const borderedPeriod = "K7Q2X9MZ4T"

// tokenAlphabet is what boundaryToken and borderedToken are drawn from. The
// "[redacted]" marker has no byte from it, so any byte here in the output is
// a leak.
const tokenAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// TestLogWriterOverlappingOccurrencesDoNotLeak covers the overlap leak: a run
// of overlapping occurrences must become one marker, with no byte of the token
// left behind.
func TestLogWriterOverlappingOccurrencesDoNotLeak(t *testing.T) {
	buf := captureLog(t)
	log.SetFlags(0)
	cases := map[string]string{
		"single":            borderedToken,
		"periodic-3":        strings.Repeat(borderedPeriod, 3),
		"periodic-then-tok": strings.Repeat(borderedPeriod, 2) + borderedToken + "tail",
	}
	for name, data := range cases {
		buf.Reset()
		w := &logWriter{prefix: "cloudflared", redact: borderedToken}
		w.Write([]byte(data + "\n"))
		w.Flush()
		out := buf.String()
		if strings.ContainsAny(out, tokenAlphabet) {
			t.Fatalf("%s: token bytes reached the log: %q", name, out)
		}
		if strings.Count(out, "[redacted]") < 1 {
			t.Fatalf("%s: no marker logged: %q", name, out)
		}
	}
	// One unbroken run is exactly one marker.
	buf.Reset()
	w := &logWriter{prefix: "cloudflared", redact: borderedToken}
	w.Write([]byte(strings.Repeat(borderedPeriod, 3) + "\n"))
	if got, want := buf.String(), "[cloudflared] [redacted]\n"; got != want {
		t.Fatalf("periodic run: got %q, want %q", got, want)
	}
}

// TestLogWriterAdjacentOccurrencesGetSeparateMarkers checks that occurrences that
// touch without overlapping each get their own marker, as before.
func TestLogWriterAdjacentOccurrencesGetSeparateMarkers(t *testing.T) {
	buf := captureLog(t)
	log.SetFlags(0)
	w := &logWriter{prefix: "cloudflared", redact: testTunnelToken}
	w.Write([]byte(testTunnelToken + testTunnelToken + " " + testTunnelToken + "\n"))
	if got, want := buf.String(), "[cloudflared] [redacted][redacted] [redacted]\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestLogWriterOverlapAcrossFlushBoundary sweeps a bordered token and its
// self-overlapping stream across the 64 KiB overflow point, for several write
// sizes. Nothing of the token may reach the log, and the whole run must be one
// marker with the filler before it logged unchanged.
func TestLogWriterOverlapAcrossFlushBoundary(t *testing.T) {
	buf := captureLog(t)
	log.SetFlags(0)
	streams := map[string]string{
		"bordered": borderedToken,
		"periodic": strings.Repeat(borderedPeriod, 8000), // 80 KB run, spans many flushes
	}
	for _, size := range []int{1, 7, 65536, 65537} {
		for name, stream := range streams {
			for f := maxPendingLogBytes - len(borderedToken) - 2; f <= maxPendingLogBytes+2; f++ {
				buf.Reset()
				w := &logWriter{prefix: "cloudflared", redact: borderedToken}
				data := append(bytes.Repeat([]byte("#"), f), []byte(stream+"\n")...)
				writeChunked(w, data, size)
				w.Flush()
				out := buf.String()
				if strings.ContainsAny(out, tokenAlphabet) {
					t.Fatalf("%s size=%d filler=%d: token bytes reached the log", name, size, f)
				}
				if got := strings.Count(out, "[redacted]"); got != 1 {
					t.Fatalf("%s size=%d filler=%d: want 1 marker, got %d", name, size, f, got)
				}
				if got := strings.Count(out, "#"); got != f {
					t.Fatalf("%s size=%d filler=%d: filler logged %d bytes, want %d", name, size, f, got, f)
				}
			}
		}
	}
}

// TestLogWriterPendingBoundedOnEndlessOverlapRun checks the memory bound on a
// stream that never stops overlapping: the held bytes stay below the flush
// point and never exceed len(redact)-1 after a flush decision.
func TestLogWriterPendingBoundedOnEndlessOverlapRun(t *testing.T) {
	captureLog(t)
	w := &logWriter{prefix: "cloudflared", redact: borderedToken}
	chunk := []byte(strings.Repeat(borderedPeriod, 200)) // 2000 bytes per write
	for i := 0; i < 400; i++ {                           // 800 KB in total
		w.Write(chunk)
		if len(w.pending) > maxPendingLogBytes {
			t.Fatalf("write %d: pending = %d bytes, bound is %d", i, len(w.pending), maxPendingLogBytes)
		}
		if w.cover > len(borderedToken)-1 {
			t.Fatalf("write %d: cover = %d, want at most %d", i, w.cover, len(borderedToken)-1)
		}
	}
	w.flushOverflow()
	if len(w.pending) > len(borderedToken)-1 {
		t.Fatalf("after flush decision pending = %d, want at most %d", len(w.pending), len(borderedToken)-1)
	}
}

// TestLogWriterPartialPrefixMaskedAtLineEnd checks that a line ending in a
// partial token is masked, at every line end (not only at end of stream).
// A partial prefix that is followed by other text is not the token and is
// logged as it is.
func TestLogWriterPartialPrefixMaskedAtLineEnd(t *testing.T) {
	buf := captureLog(t)
	log.SetFlags(0)
	w := &logWriter{prefix: "cloudflared", redact: testTunnelToken}
	w.Write([]byte("xy" + testTunnelToken[:5] + "\n"))
	w.Write([]byte("abc" + testTunnelToken[:5] + "xyz\n"))
	want := "[cloudflared] xy[redacted]\n[cloudflared] abc" + testTunnelToken[:5] + "xyz\n"
	if got := buf.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestLogWriterCRLFAndBareCR checks that CRLF line endings are trimmed after
// redaction, that a bare CR mid-line is kept, and that a redacted token just
// before CRLF leaves the line whole.
func TestLogWriterCRLFAndBareCR(t *testing.T) {
	buf := captureLog(t)
	log.SetFlags(0)
	w := &logWriter{prefix: "cloudflared", redact: testTunnelToken}
	w.Write([]byte("one\r\ntwo\rmid\r\nthree " + testTunnelToken + "\r\n"))
	w.Write([]byte("four\r"))
	w.Flush()
	want := "[cloudflared] one\n[cloudflared] two\rmid\n[cloudflared] three [redacted]\n[cloudflared] four\n"
	if got := buf.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestDecideRemainderIsShortOnPartial checks the decision itself: an overflow
// decision keeps at most len(redact)-1 bytes, and the covered count matches.
func TestDecideRemainderIsShortOnPartial(t *testing.T) {
	w := &logWriter{redact: borderedToken}
	b := []byte(strings.Repeat("#", 100) + borderedPeriod + borderedPeriod[:4])
	out, rest, restCover := w.decide(b, 0, false)
	// The last 14 bytes are a live partial occurrence, so they are held back,
	// not logged and not masked yet.
	if out != strings.Repeat("#", 100) {
		t.Fatalf("out = %q", out)
	}
	if rest != 100 {
		t.Fatalf("rest = %d, want 100", rest)
	}
	if len(b)-rest > len(borderedToken)-1 {
		t.Fatalf("kept %d bytes, want at most %d", len(b)-rest, len(borderedToken)-1)
	}
	if restCover != 0 {
		t.Fatalf("restCover = %d, want 0 (no run open at the remainder)", restCover)
	}
}
