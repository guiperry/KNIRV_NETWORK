package main

import (
	"path/filepath"
	"reflect"
	"testing"

	"data-encoder/pkg/nrvio"
	"data-encoder/pkg/schema"
)

// TestWriteNRVRecordsEachBracketWindowEnd writes grouped frames with the real
// writeNRV and checks, for every bracket, that the file gives its own window: its
// start (SubSecondUS) and its end, and that the span recovered from the frame's
// token window, cut at that end, is exactly the span its window asserted.
func TestWriteNRVRecordsEachBracketWindowEnd(t *testing.T) {
	var frames []schema.TrainingFrame
	frames = append(frames, assertionRun("a.txt", 1, 10, 12)...) // one assertion, 3 windows
	frames = append(frames, assertionRun("a.txt", 1, 20, 21)...) // another, 2 windows
	frames = append(frames, schema.TrainingFrame{SourceFile: "a.txt", ChunkID: 1, WindowStart: 3, WindowEnd: 5, TargetTokenID: 5})
	path := filepath.Join(t.TempDir(), "ends.nrv")
	if err := writeNRV(path, frames, nil); err != nil {
		t.Fatalf("writeNRV: %v", err)
	}
	r, err := nrvio.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Assertions()
	if err != nil {
		t.Fatalf("assertions: %v", err)
	}
	idx := 0
	checked := 0
	for fi, a := range got {
		if len(a.BracketEnds) != len(a.Brackets) {
			t.Fatalf("frame %d: %d ends for %d brackets", fi, len(a.BracketEnds), len(a.Brackets))
		}
		for k := range a.Brackets {
			if idx >= len(frames) {
				t.Fatalf("more brackets than windows")
			}
			f := frames[idx]
			idx++
			if got := a.Brackets[k].SubSecondUS; got != uint32(f.WindowStart) {
				t.Fatalf("frame %d bracket %d window start = %d, want %d", fi, k, got, f.WindowStart)
			}
			if want := int(f.WindowEnd) + 1; a.BracketEnds[k] != want {
				t.Fatalf("frame %d bracket %d window end = %d, want %d", fi, k, a.BracketEnds[k], want)
			}
			if len(f.AssertionSpan) == 0 {
				continue // a window with no span carries no tokens to cut
			}
			tw := a.Payload.TokenWindow
			n := a.BracketEnds[k] - int(tw.Start)
			if n < 1 || n > len(tw.Tokens) {
				t.Fatalf("frame %d bracket %d: end %d gives %d tokens of a %d-token window", fi, k, a.BracketEnds[k], n, len(tw.Tokens))
			}
			want := make([]uint32, len(f.AssertionSpan))
			for i, id := range f.AssertionSpan {
				want[i] = uint32(id)
			}
			if !reflect.DeepEqual(tw.Tokens[:n], want) {
				t.Fatalf("frame %d bracket %d recovered span %v, want %v", fi, k, tw.Tokens[:n], want)
			}
			checked++
		}
	}
	if idx != len(frames) {
		t.Fatalf("checked %d brackets, want %d", idx, len(frames))
	}
	if checked != 5 { // 3 + 2 spanned windows; the no-span window is skipped above
		t.Fatalf("checked %d spanned brackets, want 5", checked)
	}
}
