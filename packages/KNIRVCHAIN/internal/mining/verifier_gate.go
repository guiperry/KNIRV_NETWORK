package mining

import (
	"errors"
	"fmt"
)

// ErrNoProofVerifier is returned when a minting action runs without an injected
// proof verifier. The refusal happens before any transaction is built.
var ErrNoProofVerifier = errors.New("no proof verifier is configured")

// requireConfiguredVerifier fails closed when no verifier is injected. It is
// pure logic (stdlib only) so it can be tested without the chain's storage
// dependencies.
func requireConfiguredVerifier(hasVerifier bool, action string) error {
	if hasVerifier {
		return nil
	}
	return fmt.Errorf("refusing to %s: %w", action, ErrNoProofVerifier)
}
