package knirvserver

// arena_server.go serves the KNIRVARENA web client from inside the desktop
// client. The Go side lives in pkg/arena: it embeds the bundle that
// `make client-arena` builds from KNIRVARENA_DIR, and it serves the Arena on
// the fixed loopback port 47102 under /arena/ (the Arena's Vite base). The fixed
// port keeps the Arena's browser storage across restarts. Pairing and relay
// behaviour are unchanged: the page reads ?pair= and talks to the gateway itself.

import (
	"net/http"

	"knirv-installer/pkg/arena"
)

// ArenaHandler serves the embedded Arena under /arena/.
func ArenaHandler() (http.Handler, error) {
	return arena.Handler()
}

// ArenaURL builds the Arena URL for the Client. See arena.URL.
func ArenaURL(gateway, pairingID string) (string, error) {
	return arena.URL(gateway, pairingID)
}
