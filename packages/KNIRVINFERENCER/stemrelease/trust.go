// Package stemrelease is the Stem-side release-by-grant engine (Scope 4.2-C, T-702).
//
// A Stem asks for one named value. The engine checks the owner-signed grant, the
// Stem's trust level, and the offline rule, releases exactly that value, and appends
// the decision to the owner's log. It has no crypto of its own: the owner signature
// check is a caller-supplied Verify function (stemgrant.VerifyStoredGrant adapter),
// and the Cortex unlock is the single ValueSource seam (U1 swaps it).
//
// Trust levels (OQ-492 A): untrusted < known < trusted < owner. These replace the
// pivot §5 names. The level is never read from the Stem: the caller builds the
// Principal from the KNIRV-run registry. A Stem's self-claim never raises its level.
package stemrelease

import "fmt"

// TrustLevel orders a Stem's trust on the owner's Cortex. The zero value is invalid
// and fails closed.
type TrustLevel int

const (
	Untrusted TrustLevel = iota + 1
	Known
	Trusted
	Owner
)

// Valid reports whether l is one of the four levels.
func (l TrustLevel) Valid() bool { return l >= Untrusted && l <= Owner }

// Meets reports whether l is at least min. Either side invalid is false.
func (l TrustLevel) Meets(min TrustLevel) bool { return l.Valid() && min.Valid() && l >= min }

// String returns the level's wire name.
func (l TrustLevel) String() string {
	switch l {
	case Untrusted:
		return "untrusted"
	case Known:
		return "known"
	case Trusted:
		return "trusted"
	case Owner:
		return "owner"
	}
	return fmt.Sprintf("invalid(%d)", int(l))
}

// ParseTrustLevel accepts only the four exact lower-case names. Anything else,
// including "" and "Owner", is refused.
func ParseTrustLevel(s string) (TrustLevel, error) {
	switch s {
	case "untrusted":
		return Untrusted, nil
	case "known":
		return Known, nil
	case "trusted":
		return Trusted, nil
	case "owner":
		return Owner, nil
	}
	return 0, fmt.Errorf("%w: %q", ErrUnknownTrustLevel, s)
}
