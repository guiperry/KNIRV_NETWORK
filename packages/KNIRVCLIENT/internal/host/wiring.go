package host

import "context"

// SetCallbacks wires the desktop UI into the runtime: status text, the
// local-approval prompt for side effects, and badge-change notifications.
// It must be called before Start.
func (h *HostRuntime) SetCallbacks(status func(string), approve func(context.Context, string, string) bool, badgesChanged func([]DVEBadge)) {
	h.status = status
	h.approve = approve
	h.badgesChanged = badgesChanged
}
