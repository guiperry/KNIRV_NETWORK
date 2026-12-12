package oracle

import "errors"

// ErrRootEpochUnset is returned by RootEpoch when no root epoch is available.
// Callers that sign with it (the resource-ticket route) must fail closed.
var ErrRootEpochUnset = errors.New("oracle: root epoch unset (fail closed)")

// RootEpoch returns the root-signer epoch that root-signed resource tickets
// carry (M4b, Q459b: the Oracle's existing replication epoch, the one the
// replication signer stamps on every head). It is read-only and follows
// RootSigner: it fails closed with ErrRootEpochUnset on a nil Oracle, a standby
// node, a node with no replication source or no root signer, and when the epoch
// is zero. It changes no Oracle state.
func (o *Oracle) RootEpoch() (uint64, error) {
	if o.RootSigner() == nil {
		return 0, ErrRootEpochUnset
	}
	s := o.replication
	s.mu.Lock()
	epoch := s.epoch
	s.mu.Unlock()
	if epoch == 0 {
		return 0, ErrRootEpochUnset
	}
	return epoch, nil
}
