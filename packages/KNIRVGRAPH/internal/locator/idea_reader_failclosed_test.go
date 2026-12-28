package locator

import "testing"

// T-349 test patch (t2f, scratch): fail-closed reads for the reader helpers when
// crossDVE is ON. readablePartition returns true for any dve when crossDVE is set,
// so an empty or invalid DVE id must still be refused by the reader helpers
// themselves (the network layer validates it first; the locator contract must not
// depend on that). Positive control included so a broken helper cannot pass by
// returning nothing.

func TestCrossDVEEmptyDVEFailsClosed(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	a := mustIdeaDVE(t, n, "cortex-a", "stem-1", "one")
	mustIdeaDVE(t, n, "cortex-a", "stem-2", "two")

	if got := n.ListIdeaNodesForReader("cortex-a", "stem-1", true); len(got) != 2 {
		t.Fatalf("positive control: crossDVE list with a valid dve got %d, want 2", len(got))
	}
	if got := n.ListIdeaNodesForReader("cortex-a", "", true); len(got) != 0 {
		t.Fatalf("crossDVE list with EMPTY dve leaked %d ideas, want 0", len(got))
	}
	if _, ok := n.GetIdeaNodeForReader("cortex-a", "", a.GetId(), true); ok {
		t.Fatal("crossDVE get with EMPTY dve returned an idea")
	}
}

func TestCrossDVEInvalidDVEFailsClosed(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	a := mustIdeaDVE(t, n, "cortex-a", "stem-1", "one")
	for _, bad := range []string{"..", "_unbound", "a/b", "x y"} {
		if got := n.ListIdeaNodesForReader("cortex-a", bad, true); len(got) != 0 {
			t.Fatalf("crossDVE list with invalid dve %q leaked %d ideas", bad, len(got))
		}
		if _, ok := n.GetIdeaNodeForReader("cortex-a", bad, a.GetId(), true); ok {
			t.Fatalf("crossDVE get with invalid dve %q returned an idea", bad)
		}
	}
}
