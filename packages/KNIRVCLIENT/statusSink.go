package main

import "context"

// statusSink is the status surface the desktop actions write to. guiState
// implements it (gui.go). desktop_actions.go receives it as a parameter and
// never reads gui widget fields.
type statusSink interface {
	SetDesktopStatus(text string)
	SetModelBridgeStatus(text string)
	SetHostStatus(text string)
	RefreshHostBadges()
}

// hostSink is the host-pairing surface: QR image, DVE badge list and the local
// approval dialog. It is kept separate from statusSink (owner ruling OQ-1117,
// option C) so statusSink stays the four briefed methods. guiState implements it.
type hostSink interface {
	ShowHostQR(png []byte, status string)
	ShowHostBadges(badges []DVEBadge)
	ApproveHostAction(ctx context.Context, capability, detail string) bool
}

var (
	_ statusSink = (*guiState)(nil)
	_ hostSink   = (*guiState)(nil)
)
