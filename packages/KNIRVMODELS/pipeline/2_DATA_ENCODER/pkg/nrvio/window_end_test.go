package nrvio

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	knirvnrv "github.com/knirvcorp/knirvbase/pkg/nrv"
)

// windowEndFixture writes one frame of three I-brackets whose token window starts
// at token 10 and holds tokens 10..12. Bracket k has window start 8+k (its
// SubSecondUS) and window end 11+k (exclusive), so its span is tokens[:1+k].
func windowEndFixture(t *testing.T, path string) (brackets []Bracket, ends []int) {
	t.Helper()
	brackets = make([]Bracket, 3)
	ends = []int{11, 12, 13}
	for k := range brackets {
		brackets[k] = Bracket{SubSecondUS: uint32(8 + k), GoldenSeed: uint32(10 + k), LSHSalt: uint32(7 + k)}
	}
	p, err := AssertionPayload([]int32{110, 111, 112}, 10, 3)
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.AppendAssertionWithEnds("a", brackets, ends, p); err != nil {
		t.Fatalf("AppendAssertionWithEnds: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return brackets, ends
}

// TestWindowEndRoundTripsPerBracket checks that each bracket's window end is read
// back as written, and that its window start (SubSecondUS) is unchanged.
func TestWindowEndRoundTripsPerBracket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ends.nrv")
	want, wantEnds := windowEndFixture(t, path)
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Assertions()
	if err != nil {
		t.Fatalf("Assertions: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d frames, want 1", len(got))
	}
	if !reflect.DeepEqual(got[0].BracketEnds, wantEnds) {
		t.Fatalf("BracketEnds = %v, want %v", got[0].BracketEnds, wantEnds)
	}
	for k, b := range got[0].Brackets {
		if b.SubSecondUS != want[k].SubSecondUS || b.GoldenSeed != want[k].GoldenSeed {
			t.Fatalf("bracket %d window start/target = %d/%d, want %d/%d", k, b.SubSecondUS, b.GoldenSeed, want[k].SubSecondUS, want[k].GoldenSeed)
		}
	}
}

// TestWindowEndIsRecoverableFromCanonicalReader checks that the canonical KNIRVBASE
// reader still opens the file and sees the same frame and bracket layout.
func TestWindowEndIsRecoverableFromCanonicalReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "canon.nrv")
	windowEndFixture(t, path)
	canon, err := knirvnrv.OpenNRV3(path)
	if err != nil {
		t.Fatalf("OpenNRV3: %v", err)
	}
	if len(canon.Registry.Frames) != 1 || canon.Registry.Frames[0].Count != 3 {
		t.Fatalf("canonical frames = %+v, want one frame of 3 brackets", canon.Registry.Frames)
	}
	if len(canon.Brackets) != 3*BracketSize {
		t.Fatalf("canonical bracket bytes = %d, want %d", len(canon.Brackets), 3*BracketSize)
	}
}

// TestWindowEndRefusedOutsideTokenWindow checks the writer refuses an end that is
// not inside the frame's token window, and records nothing for the refused frame.
func TestWindowEndRefusedOutsideTokenWindow(t *testing.T) {
	cases := map[string][]int{
		"end at window start":    {10, 12, 13}, // start=10, so end must be > 10
		"end past window stop":   {11, 12, 14}, // tokens end at 13 (exclusive), so 14 is out
		"end before first token": {9, 12, 13},
	}
	for name, ends := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bad.nrv")
			brackets := make([]Bracket, 3)
			p, err := AssertionPayload([]int32{110, 111, 112}, 10, 3)
			if err != nil {
				t.Fatal(err)
			}
			w, err := NewWriter(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Remove(path) }()
			if err := w.AppendAssertionWithEnds("a", brackets, ends, p); err == nil {
				t.Fatalf("ends %v accepted, want refusal", ends)
			}
			if len(w.frames) != 0 || len(w.brackets) != 0 {
				t.Fatalf("refused frame was recorded: frames=%d brackets=%d", len(w.frames), len(w.brackets))
			}
			_ = w.Close()
		})
	}
}

// TestWindowEndLengthMustMatchBrackets checks that an ends slice of the wrong length
// is refused, rather than silently truncated or padded.
func TestWindowEndLengthMustMatchBrackets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "len.nrv")
	w, err := NewWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	p, _ := AssertionPayload([]int32{110, 111, 112}, 10, 3)
	if err := w.AppendAssertionWithEnds("a", make([]Bracket, 3), []int{11, 12}, p); err == nil {
		t.Fatal("two ends for three brackets accepted")
	}
}

// TestOldFrameWithoutWindowEndStillDecodes writes a registry by hand with no
// window_end key, as an older encoder would, and checks it decodes with nil ends.
func TestOldFrameWithoutWindowEndStillDecodes(t *testing.T) {
	p, err := AssertionPayload([]int32{110, 111}, 10, 2)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := knirvnrv.EncodeFramePayload(p)
	if err != nil {
		t.Fatal(err)
	}
	reg := Registry{Version: "3.0", Frames: []FrameEntry{{
		ID:           "old-0",
		Count:        2,
		Offset:       0,
		BracketIndex: []BracketIndexEntry{{Index: 0, Type: "I"}, {Index: 1, Type: "I"}},
		Payload:      json.RawMessage(raw),
	}}}
	meta, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(meta), "window_end") {
		t.Fatalf("registry for an old frame must not contain window_end: %s", meta)
	}
	var file []byte
	file = append(file, 'N', 'R', 'V', '3')
	file = binary.LittleEndian.AppendUint32(file, uint32(len(meta)))
	file = append(file, meta...)
	for i := 0; i < 2; i++ {
		b := EncodeBracket(Bracket{SubSecondUS: uint32(8 + i)})
		file = append(file, b[:]...)
	}
	path := filepath.Join(t.TempDir(), "old.nrv")
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Assertions()
	if err != nil {
		t.Fatalf("Assertions on an old frame: %v", err)
	}
	if len(got) != 1 || got[0].BracketEnds != nil || got[0].Payload == nil || len(got[0].Brackets) != 2 {
		t.Fatalf("old frame decoded as %+v, want 2 brackets, nil ends, a payload", got)
	}
}

// TestReadRefusesPartialWindowEnds checks that a frame recording ends for only some
// of its brackets is refused on read, not decoded with guessed ends.
func TestReadRefusesPartialWindowEnds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial.nrv")
	w, err := NewWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := AssertionPayload([]int32{110, 111, 112}, 10, 3)
	if err := w.AppendAssertionWithEnds("a", make([]Bracket, 3), []int{11, 12, 13}, p); err != nil {
		t.Fatal(err)
	}
	w.frames[0].BracketIndex[1].WindowEnd = nil
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Assertions(); err == nil {
		t.Fatal("partial window ends were decoded")
	}
}

// TestReadRefusesPartialWindowEndsWithoutTokenWindow covers a partial frame that has
// no token window, so no token-window bound can catch the missing ends. The reader
// must refuse it on its own.
func TestReadRefusesPartialWindowEndsWithoutTokenWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial-nopayload.nrv")
	w, err := NewWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.AppendAssertion("a", make([]Bracket, 2), knirvnrv.FramePayload{}); err != nil {
		t.Fatal(err)
	}
	end := 5
	w.frames[0].BracketIndex[0].WindowEnd = &end
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Assertions(); err == nil {
		t.Fatal("partial window ends without a token window were decoded")
	}
}

// TestReadRefusesWindowEndOutsideTokenWindow checks the read-side bound: an end
// written past the frame's token window is refused, even though the writer checks it.
func TestReadRefusesWindowEndOutsideTokenWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outside.nrv")
	w, err := NewWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := AssertionPayload([]int32{110, 111, 112}, 10, 3)
	if err := w.AppendAssertionWithEnds("a", make([]Bracket, 3), []int{11, 12, 13}, p); err != nil {
		t.Fatal(err)
	}
	far := 99
	w.frames[0].BracketIndex[2].WindowEnd = &far
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Assertions(); err == nil {
		t.Fatal("window end 99 outside the token window was decoded")
	}
}
