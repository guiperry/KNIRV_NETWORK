package host

import (
	"net/http"
)

// NewTestHostRuntime builds a HostRuntime with only the fields the desktop
// tests need: an HTTP client, a session, and a status sink. It starts no
// process and no network activity. Production code uses NewHostRuntime.
func NewTestHostRuntime(session ControllerSession, client *http.Client, status func(string)) *HostRuntime {
	return &HostRuntime{
		client:  client,
		session: session,
		stop:    make(chan struct{}),
		status:  status,
	}
}

// StopChanForTest exposes the stop channel to root-package tests.
func (r *HostRuntime) StopChanForTest() <-chan struct{} {
	return r.stop
}
