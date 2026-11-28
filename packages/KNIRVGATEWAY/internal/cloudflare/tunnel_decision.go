package cloudflare

import "strings"

// defaultTunnelServicePort is the local port the tunnel forwards to when the
// gateway's configured port is 0.
const defaultTunnelServicePort = 8081

// TunnelNoteLevel is the log level of a TunnelNote.
type TunnelNoteLevel int

const (
	// TunnelNoteInfo is an informational note.
	TunnelNoteInfo TunnelNoteLevel = iota
	// TunnelNoteWarn is a warning note.
	TunnelNoteWarn
)

// TunnelNoteField is one key/value pair attached to a TunnelNote. Values are
// never tokens.
type TunnelNoteField struct {
	Key   string
	Value string
}

// TunnelNote is a message the gateway logs about the tunnel decision. The
// caller logs the notes in order, before it acts on Start.
type TunnelNote struct {
	Level   TunnelNoteLevel
	Message string
	Fields  []TunnelNoteField
}

// TunnelDecisionInput holds the values the gateway reads from its environment
// and config for the tunnel decision. Nothing here is read from the process
// by DecideTunnelStart; the caller reads the environment.
type TunnelDecisionInput struct {
	NetworkMode  string // cfg.NetworkMode; selects the mainnet or testnet token
	NodeRole     string // cfg.ChainNodeRole; only used in the ownership note
	OwnerAllowed bool   // canOwnCloudflareTunnel(cfg), decided by the caller
	MainnetToken string // CLOUDFLARE_MAINNET_TUNNEL_TOKEN
	TestnetToken string // CLOUDFLARE_TESTNET_TUNNEL_TOKEN
	OracleToken  string // CLOUDFLARE_ORACLE_TUNNEL_TOKEN (migration fallback)
	APIToken     string // CLOUDFLARE_API_TOKEN
	ZoneID       string // CLOUDFLARE_ZONE_ID
	AccountID    string // CLOUDFLARE_ACCOUNT_ID
	TokenFile    string // TUNNEL_TOKEN_FILE
	ServicePort  int    // cfg.Port; 0 means defaultTunnelServicePort
	TunnelName   string // public endpoint tunnel name, e.g. "knirv-gateway"
	Hostname     string // public endpoint hostname
}

// TunnelDecision is the outcome of DecideTunnelStart.
type TunnelDecision struct {
	// Start is true when the gateway should run the tunnel with Config.
	Start bool
	// Config is the runner config. It is set only when Start is true.
	Config TunnelRunnerConfig
	// Notes are logged in order, whether or not Start is true.
	Notes []TunnelNote
}

// CanStartTunnel reports whether a tunnel can start with the given credentials:
// a pre-provisioned tunnel token, or an API token together with a zone ID.
func CanStartTunnel(apiToken, zoneID, tunnelToken string) bool {
	return tunnelToken != "" || (apiToken != "" && zoneID != "")
}

// DecideTunnelStart decides whether the gateway's public tunnel starts, and with
// which token source. It is the single place where the gateway's tunnel gates
// live. Its behaviour, for every combination of inputs, is:
//   - the network mode picks the mainnet token (production, prod, mainnet) or the
//     testnet token; an empty selected token falls back to the oracle token;
//   - TUNNEL_TOKEN_FILE, when set, is the only token source (see
//     ResolveTunnelTokenSource). A token from the environment is then ignored and
//     a warning names only the variable, never its value;
//   - the tunnel is refused, with a note, when the node may not own a tunnel;
//   - with no token and no file, a zone ID is required, and with an API token
//     alone the tunnel needs both API token and zone;
//   - with a file, the zone check and the credential check do not apply.
//
// A refused token file is non-fatal. TunnelRunner.Run returns the refusal
// (readTunnelTokenFile) before any cloudflared child starts; main.go logs
// "Cloudflare Tunnel failed" and the gateway keeps running without a tunnel.
// That is earlier and louder than a bad environment token, which only fails
// inside cloudflared, later and without a Go error.
func DecideTunnelStart(in TunnelDecisionInput) TunnelDecision {
	var d TunnelDecision

	mode := strings.ToLower(strings.TrimSpace(in.NetworkMode))
	envToken := in.TestnetToken
	if mode == "production" || mode == "prod" || mode == "mainnet" {
		envToken = in.MainnetToken
	}
	if envToken == "" && in.OracleToken != "" {
		// Migration compatibility for root keys created before the unified
		// public gateway: use the former oracle token when no gateway token is
		// present.
		envToken = in.OracleToken
	}
	src, warning := ResolveTunnelTokenSource(envToken, in.TokenFile)
	if warning != "" {
		d.Notes = append(d.Notes, TunnelNote{Level: TunnelNoteWarn, Message: warning})
	}
	tokenFileSet := src.TunnelTokenFile != ""

	if !(in.APIToken != "" || src.TunnelToken != "" || in.OracleToken != "" || tokenFileSet) {
		return d
	}
	if !in.OwnerAllowed {
		d.Notes = append(d.Notes, TunnelNote{
			Level:   TunnelNoteInfo,
			Message: "Cloudflare Tunnel ownership denied for node role and network",
			Fields: []TunnelNoteField{
				{Key: "role", Value: in.NodeRole},
				{Key: "network", Value: in.NetworkMode},
			},
		})
		return d
	}
	if in.ZoneID == "" && src.TunnelToken == "" && in.OracleToken == "" && !tokenFileSet {
		d.Notes = append(d.Notes, TunnelNote{
			Level:   TunnelNoteWarn,
			Message: "CLOUDFLARE_API_TOKEN set but CLOUDFLARE_ZONE_ID missing — skipping Cloudflare Tunnels",
		})
		return d
	}
	if !CanStartTunnel(in.APIToken, in.ZoneID, src.TunnelToken) && !tokenFileSet {
		d.Notes = append(d.Notes, TunnelNote{
			Level:   TunnelNoteWarn,
			Message: "Cloudflare Tunnel skipped — tunnel token or API credentials required",
			Fields: []TunnelNoteField{
				{Key: "hostname", Value: in.Hostname},
				{Key: "tunnel", Value: in.TunnelName},
			},
		})
		return d
	}

	port := in.ServicePort
	if port == 0 {
		port = defaultTunnelServicePort
	}
	d.Start = true
	d.Config = TunnelRunnerConfig{
		APIToken:        in.APIToken,
		ZoneID:          in.ZoneID,
		AccountID:       in.AccountID,
		TunnelToken:     src.TunnelToken,
		TunnelTokenFile: src.TunnelTokenFile,
		TunnelName:      in.TunnelName,
		Hostname:        in.Hostname,
		ServicePort:     port,
	}
	return d
}
