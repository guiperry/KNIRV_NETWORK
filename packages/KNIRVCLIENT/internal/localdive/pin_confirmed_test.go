package localdive

import "testing"

// Owner-confirmed localdive artifact digest (OQ-1362 A). The pin must equal it.
const confirmedLocaldiveDigest = "f15e2e44c557faecbe57b2b386fd609e2d44cd11c80bb905328428121ed80a21"

func TestDefaultPinMatchesConfirmedDigest(t *testing.T) {
	if got := DefaultPin().Digest; got != confirmedLocaldiveDigest {
		t.Fatalf("DefaultPin digest = %q, want confirmed %q", got, confirmedLocaldiveDigest)
	}
}
