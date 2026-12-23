package mcpserver

import "testing"

// E16: an offset at or past the end has no page and must not slice out of range.
func TestPageBoundsOffsetPastEnd(t *testing.T) {
	for _, off := range []int{10, 11, 500} {
		if _, _, ok := pageBounds(10, off, 5); ok {
			t.Fatalf("offset %d past total 10 reported a page", off)
		}
	}
}

func TestPageBoundsClipsLastPage(t *testing.T) {
	s, e, ok := pageBounds(10, 8, 5)
	if !ok || s != 8 || e != 10 {
		t.Fatalf("got [%d,%d) ok=%v, want [8,10) true", s, e, ok)
	}
}

func TestPageBoundsNegativeOffsetStartsAtZero(t *testing.T) {
	s, e, ok := pageBounds(10, -3, 4)
	if !ok || s != 0 || e != 4 {
		t.Fatalf("got [%d,%d) ok=%v, want [0,4) true", s, e, ok)
	}
}
