package main

// loginView is what the Controller login flow (controller_login.go) needs from the
// desktop UI. guiState implements it in gui.go. The flow must not call the gui.go
// methods directly (T-748b, cycle C).
type loginView interface {
	SetControllerLoginStatus(status string)
	ShowControllerQR(png []byte, status string)
	ShowHostQR(png []byte, status string)
	ShowHostBadges(badges []DVEBadge)
	RefreshControllerEntitlement()
}

var _ loginView = (*guiState)(nil)
