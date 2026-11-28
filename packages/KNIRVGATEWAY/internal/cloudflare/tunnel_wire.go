package cloudflare

// TunnelTokenSource is the token wiring for one gateway tunnel, in the form
// TunnelRunnerConfig takes it. At most one of the two fields is set.
type TunnelTokenSource struct {
	TunnelToken     string
	TunnelTokenFile string
}

// ResolveTunnelTokenSource chooses where a gateway tunnel's token comes from.
//
// envToken is the pre-provisioned token the gateway reads from its environment
// (CLOUDFLARE_*_TUNNEL_TOKEN). tokenFile is the value of TUNNEL_TOKEN_FILE.
//   - tokenFile set: the file is the only source. TunnelToken is left empty even
//     when envToken is set, and warning says the environment token was ignored.
//     warning never contains a token value.
//   - tokenFile unset: envToken is returned unchanged and warning is empty.
//
// It reads no file and sets no environment variable. TunnelRunner.Run reads the
// file later, with the checks in readTunnelTokenFile.
func ResolveTunnelTokenSource(envToken, tokenFile string) (TunnelTokenSource, string) {
	if tokenFile == "" {
		return TunnelTokenSource{TunnelToken: envToken}, ""
	}
	src := TunnelTokenSource{TunnelTokenFile: tokenFile}
	if envToken != "" {
		return src, "TUNNEL_TOKEN_FILE is set: the tunnel token from the environment is ignored; the file is the only tunnel token source"
	}
	return src, ""
}
