package host

// PairingID returns the id of the pairing this runtime serves, or "" when none
// is paired. The desktop passes it to computer control on revoke (T-1014).
func (h *HostRuntime) PairingID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pairing.PairingID
}
