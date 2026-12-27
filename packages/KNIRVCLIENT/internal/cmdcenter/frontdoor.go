package cmdcenter

import (
	"fmt"
	"net/url"

	"knirv-installer/internal/frontdoor"
	"knirv-installer/internal/services"
)

// FrontDoorApp is the per-app name the Command Center front door uses for its
// session cookie ("knirv_fd_command-center").
const FrontDoorApp = "command-center"

// FrontDoorBind is the loopback address the front door listens on (C3.5).
func FrontDoorBind() string {
	return fmt.Sprintf("127.0.0.1:%d", services.PortCommandCenter)
}

// FrontDoorConfig returns the 47101 front-door layout (T-659 C3.5):
//   - /api/      -> backend API (47104), WebSockets included, client token injected;
//   - /svc/mcp/  -> MCP engine (47106), prefix stripped;
//   - /svc/chain/-> chain API (47107), prefix stripped;
//   - /          -> Command Center GUI (47105).
//
// token is the client token the backend requires. The GUI gets no token; the
// browser reaches the API only through the /api/ route, which injects it.
func FrontDoorConfig(token string) (frontdoor.Config, error) {
	gui, err := loopbackURL(services.PortCommandBackendGUI)
	if err != nil {
		return frontdoor.Config{}, err
	}
	api, err := loopbackURL(services.PortCommandBackendAPI)
	if err != nil {
		return frontdoor.Config{}, err
	}
	// MCPEngine serves its API under /api/v1/mcp. The front door strips
	// /svc/mcp/ and joins the remainder onto the upstream base path, so
	// /svc/mcp/servers reaches /api/v1/mcp/servers (T-663, C5.2).
	mcp, err := loopbackURL(services.PortMCPEngine)
	if err != nil {
		return frontdoor.Config{}, err
	}
	mcp.Path = "/api/v1/mcp"
	chain, err := loopbackURL(services.PortChainAPI)
	if err != nil {
		return frontdoor.Config{}, err
	}
	return frontdoor.Config{
		App:      FrontDoorApp,
		Upstream: gui,
		Routes: []frontdoor.Route{
			{Prefix: "/api/", Upstream: api, UpstreamToken: token},
			{Prefix: "/svc/mcp/", Upstream: mcp, StripPrefix: true},
			{Prefix: "/svc/chain/", Upstream: chain, StripPrefix: true},
		},
	}, nil
}

func loopbackURL(port int) (*url.URL, error) {
	return url.Parse(fmt.Sprintf("http://127.0.0.1:%d", port))
}

// FrontDoorBase is the Command Center origin on the front door.
func FrontDoorBase() string {
	return fmt.Sprintf("http://127.0.0.1:%d", services.PortCommandCenter)
}
