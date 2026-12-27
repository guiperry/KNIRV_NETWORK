package locator

import "testing"

// T-349 test patch (t2f, scratch): fail-closed reads for the reader helpers when
// crossStem is ON. readablePartition returns true for any stem when crossStem is set,
// so an empty or invalid Stem id must still be refused by the reader helpers
// themselves (the network layer validates it first; the locator contract must not
// depend on that). Positive control included so a broken helper cannot pass by
// returning nothing.

func TestCrossStemEmptyStemFailsClosed(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	a := mustIdeaStem(t, n, "cortex-a", "stem-1", "one")
	mustIdeaStem(t, n, "cortex-a", "stem-2", "two")

	if got := n.ListIdeaNodesForReader("cortex-a", "stem-1", true); len(got) != 2 {
		t.Fatalf("positive control: crossStem list with a valid stem got %d, want 2", len(got))
	}
	if got := n.ListIdeaNodesForReader("cortex-a", "", true); len(got) != 0 {
		t.Fatalf("crossStem list with EMPTY stem leaked %d ideas, want 0", len(got))
	}
	if _, ok := n.GetIdeaNodeForReader("cortex-a", "", a.GetId(), true); ok {
		t.Fatal("crossStem get with EMPTY stem returned an idea")
	}
}

func TestCrossStemInvalidStemFailsClosed(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	a := mustIdeaStem(t, n, "cortex-a", "stem-1", "one")
	for _, bad := range []string{"..", "_unbound", "a/b", "x y"} {
		if got := n.ListIdeaNodesForReader("cortex-a", bad, true); len(got) != 0 {
			t.Fatalf("crossStem list with invalid stem %q leaked %d ideas", bad, len(got))
		}
		if _, ok := n.GetIdeaNodeForReader("cortex-a", bad, a.GetId(), true); ok {
			t.Fatalf("crossStem get with invalid stem %q returned an idea", bad)
		}
	}
}
