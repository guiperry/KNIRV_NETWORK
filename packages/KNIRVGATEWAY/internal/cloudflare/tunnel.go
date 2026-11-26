package cloudflare

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// TunnelRunner manages a cloudflared process that connects a named
// Cloudflare Tunnel to a local upstream service.  It follows the same
// lifecycle conventions demonstrated in proxy-penguin: provision the tunnel
// via the Cloudflare API, then spawn cloudflared to maintain the connection.
// If a TunnelToken is provided, the API-based provisioning steps are skipped
// and cloudflared is spawned directly with the given token.
type TunnelRunner struct {
	api         *API
	tunnelName  string
	tunnelID    string
	hostname    string
	servicePort int
	tunnelToken string
	protocol    string

	cmd    *exec.Cmd
	cancel context.CancelFunc
	mu     sync.Mutex
	done   chan struct{}
}

// TunnelRunnerConfig holds the parameters for a TunnelRunner.
type TunnelRunnerConfig struct {
	APIToken    string // Cloudflare API token
	ZoneID      string // Cloudflare zone ID for DNS
	AccountID   string // Cloudflare account ID (empty = auto-discover from token)
	TunnelName  string // tunnel name (e.g. "knirv-gateway")
	Hostname    string // public subdomain (e.g. "gateway.knirv.com")
	ServicePort int    // local port the gateway listens on
	TunnelToken string // pre-provisioned tunnel token (skips API provisioning)
	Protocol    string // cloudflared transport protocol; defaults to http2
}

// NewTunnelRunner creates a TunnelRunner.  Call Run() to provision
// and start the tunnel. If cfg.TunnelToken is set, API-based provisioning
// is skipped and cloudflared is spawned directly with the given token.
func NewTunnelRunner(cfg TunnelRunnerConfig) *TunnelRunner {
	protocol := normalizeCloudflaredProtocol(cfg.Protocol)
	return &TunnelRunner{
		api:         NewAPI(cfg.APIToken, cfg.ZoneID, cfg.AccountID),
		tunnelName:  cfg.TunnelName,
		tunnelID:    "", // populated by provision()
		hostname:    cfg.Hostname,
		servicePort: cfg.ServicePort,
		tunnelToken: cfg.TunnelToken,
		protocol:    protocol,
		done:        make(chan struct{}),
	}
}

func normalizeCloudflaredProtocol(protocol string) string {
	if protocol == "" {
		protocol = os.Getenv("CLOUDFLARED_PROTOCOL")
	}
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "quic", "http2":
		return strings.ToLower(strings.TrimSpace(protocol))
	default:
		return "http2"
	}
}

// Run starts the connection to the Cloudflare Tunnel.  When a tunnel token
// was provided via TunnelRunnerConfig, it spawns cloudflared directly
// (skipping API-based provisioning).  Otherwise it provisions the tunnel
// via the Cloudflare API, then spawns cloudflared.  Blocks until the
// context is cancelled.
func (tr *TunnelRunner) Run(ctx context.Context) error {
	tr.mu.Lock()
	defer tr.mu.Unlock()

	if tr.tunnelToken != "" {
		return tr.runWithToken(ctx)
	}

	// Full provisioning path: validate → provision → spawn
	if err := tr.api.ValidateToken(); err != nil {
		return fmt.Errorf("cloudflare token validation failed: %w", err)
	}
	log.Println("[cloudflare] API token validated")

	if err := tr.provision(); err != nil {
		return fmt.Errorf("tunnel provisioning failed: %w", err)
	}

	token, err := tr.api.GetTunnelToken(tr.tunnelID)
	if err != nil {
		return fmt.Errorf("failed to get tunnel token: %w", err)
	}

	return tr.spawnCloudflared(ctx, token, tr.tunnelID)
}

// runWithToken spawns cloudflared with a pre-provisioned tunnel token,
// bypassing all API calls. Used for development or when the tunnel was
// created manually through the Cloudflare dashboard.
func (tr *TunnelRunner) runWithToken(ctx context.Context) error {
	return tr.spawnCloudflared(ctx, tr.tunnelToken, "")
}

// tunnelTokenEnv is the environment variable cloudflared reads the tunnel
// token from for `tunnel run` (cloudflared 2026.x documents it as
// $TUNNEL_TOKEN). The token is passed through the child's environment, never
// argv, because argv is readable by every local user via ps and /proc.
const tunnelTokenEnv = "TUNNEL_TOKEN"

// cloudflaredCommand builds the cloudflared child process. It is a package
// variable so tests can record the argv and environment without running
// cloudflared.
var cloudflaredCommand = exec.CommandContext

// cloudflaredEnvNames is the allowlist of parent variables forwarded to the
// cloudflared child. Anything else in the gateway environment (other tunnel
// tokens, ORACLE_KEY_PASSWORD, KNIRV_INTERNAL_AUTH_TOKEN, ...) is withheld.
// TUNNEL_TOKEN is not listed: it is only ever set from the token argument.
var cloudflaredEnvNames = map[string]bool{
	"PATH":          true,
	"HOME":          true,
	"USER":          true,
	"LANG":          true,
	"TZ":            true,
	"SSL_CERT_FILE": true,
	"SSL_CERT_DIR":  true,
	"HTTP_PROXY":    true,
	"HTTPS_PROXY":   true,
	"NO_PROXY":      true,
	"http_proxy":    true,
	"https_proxy":   true,
	"no_proxy":      true,
}

// cloudflaredEnvAllowed reports whether a parent variable may reach cloudflared.
func cloudflaredEnvAllowed(name string) bool {
	return cloudflaredEnvNames[name] || strings.HasPrefix(name, "LC_")
}

// cloudflaredEnv returns the environment for one cloudflared child: only the
// allowlisted variables from parent, plus TUNNEL_TOKEN=token when token is
// non-empty. It returns a new slice, so the parent process environment is never
// modified and other children never receive the token.
func cloudflaredEnv(parent []string, token string) []string {
	env := make([]string, 0, len(cloudflaredEnvNames)+1)
	for _, kv := range parent {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || !cloudflaredEnvAllowed(name) {
			continue
		}
		env = append(env, kv)
	}
	if token != "" {
		env = append(env, tunnelTokenEnv+"="+token)
	}
	return env
}

// spawnCloudflared starts the cloudflared subprocess with the given token.
// The token is trimmed (including CR/LF) and an empty result is refused before
// any process is started. The token reaches cloudflared only through the
// TUNNEL_TOKEN environment variable of that child. tunnelID is optional.
func (tr *TunnelRunner) spawnCloudflared(ctx context.Context, token, tunnelID string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return fmt.Errorf("cloudflared tunnel token is empty; set the tunnel token before starting the gateway tunnel")
	}

	cfPath, err := EnsureCloudflared()
	if err != nil {
		return fmt.Errorf("cloudflared unavailable: %w", err)
	}

	ctx, cancel := context.WithCancel(ctx)
	tr.cancel = cancel

	args := []string{"tunnel", "--protocol", tr.protocol, "run"}
	if tunnelID != "" {
		args = append(args, tunnelID)
	}

	cmd := cloudflaredCommand(ctx, cfPath, args...)
	cmd.Env = cloudflaredEnv(os.Environ(), token)
	stdout := &logWriter{prefix: "cloudflared", redact: token}
	stderr := &logWriter{prefix: "cloudflared-err", redact: token}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	log.Printf("[cloudflare] starting cloudflared (token-based, protocol=%s)", tr.protocol)
	if err := cmd.Start(); err != nil {
		cancel()
		return fmt.Errorf("failed to start cloudflared: %w", err)
	}
	tr.cmd = cmd
	log.Printf("[cloudflare] cloudflared running (pid %d)", cmd.Process.Pid)

	go func() {
		defer close(tr.done)
		err := cmd.Wait()
		// Wait returns only after the stdout/stderr copies have finished, so
		// flushing here cannot race with Write.
		stdout.Flush()
		stderr.Flush()
		if err != nil {
			log.Printf("[cloudflare] cloudflared exited: %v", err)
		} else {
			log.Println("[cloudflare] cloudflared stopped")
		}
	}()

	return nil
}

// Wait blocks until the cloudflared process exits.
func (tr *TunnelRunner) Wait() {
	<-tr.done
}

// Stop gracefully stops the cloudflared process.
func (tr *TunnelRunner) Stop() {
	tr.mu.Lock()
	defer tr.mu.Unlock()

	if tr.cancel != nil {
		tr.cancel()
	}
	if tr.cmd != nil && tr.cmd.Process != nil {
		log.Printf("[cloudflare] stopping cloudflared (pid %d)", tr.cmd.Process.Pid)
		tr.cmd.Process.Signal(os.Interrupt)
		// Let Wait() collect the exit.
	}
}

// TunnelID returns the provisioned tunnel ID (empty until Run succeeds).
func (tr *TunnelRunner) TunnelID() string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.tunnelID
}

// provision creates (or reuses) the Cloudflare Tunnel and its DNS record.
func (tr *TunnelRunner) provision() error {
	// Look for an existing tunnel with our name.
	existing, err := tr.api.FindTunnelByName(tr.tunnelName)
	if err != nil {
		return fmt.Errorf("list tunnels: %w", err)
	}

	var tunnel *Tunnel
	if existing != nil {
		log.Printf("[cloudflare] reusing existing tunnel %s (%s)", tr.tunnelName, existing.ID)
		tunnel = existing
	} else {
		log.Printf("[cloudflare] creating tunnel: %s", tr.tunnelName)
		t, err := tr.api.CreateTunnel(tr.tunnelName)
		if err != nil {
			return fmt.Errorf("create tunnel: %w", err)
		}
		tunnel = t
		log.Printf("[cloudflare] created tunnel %s (%s)", tr.tunnelName, tunnel.ID)
	}

	tr.tunnelID = tunnel.ID

	// Configure ingress: hostname → local service
	serviceURL := fmt.Sprintf("http://localhost:%d", tr.servicePort)
	ingress := []IngressRule{
		{Hostname: tr.hostname, Service: serviceURL},
	}
	if err := tr.api.ConfigureTunnel(tr.tunnelID, ingress); err != nil {
		return fmt.Errorf("configure tunnel: %w", err)
	}
	log.Printf("[cloudflare] configured ingress: %s → %s", tr.hostname, serviceURL)

	// Create DNS CNAME record (idempotent — Cloudflare returns an error
	// if the record already exists, which we treat as a success).
	if err := tr.api.CreateDNSRecord(tr.hostname, tr.tunnelID); err != nil {
		// Cloudflare returns error 81053 for duplicate records — that's OK.
		log.Printf("[cloudflare] DNS record note: %v", err)
	} else {
		log.Printf("[cloudflare] DNS record created: %s → %s.cfargotunnel.com",
			tr.hostname, tr.tunnelID)
	}

	return nil
}

// findCloudflared locates the cloudflared binary on the system.
func findCloudflared() (string, error) {
	// Respect explicit path from environment.
	if env := os.Getenv("CLOUDFLARED_PATH"); env != "" {
		if _, err := os.Stat(env); err == nil {
			return env, nil
		}
	}

	// Common install locations.
	candidates := []string{
		"/usr/local/bin/cloudflared",
		"/usr/bin/cloudflared",
		"/opt/cloudflared/cloudflared",
	}

	// Also check PATH.
	if p, err := exec.LookPath("cloudflared"); err == nil {
		candidates = append([]string{p}, candidates...)
	}

	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("cloudflared not found — install from https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/")
}

// maxPendingLogBytes bounds how much unterminated output a logWriter holds.
const maxPendingLogBytes = 64 << 10

// logWriter adapts a log prefix to an io.Writer for subprocess stdout/stderr.
// Output is split into lines across Write calls, so a line is logged whole
// and the redact value is replaced by "[redacted]" even when it arrives split
// between two writes. Call Flush after the child exits to log a final
// unterminated line.
type logWriter struct {
	prefix  string
	redact  string // secret value that must never be logged (e.g. the tunnel token)
	pending []byte
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.pending = append(w.pending, p...)
	for {
		i := bytes.IndexByte(w.pending, '\n')
		if i < 0 {
			break
		}
		w.logLine(w.pending[:i])
		w.pending = w.pending[i+1:]
	}
	if len(w.pending) > maxPendingLogBytes {
		w.flushOverflow()
	}
	return len(p), nil
}

// flushOverflow logs the part of an over-long unterminated buffer that can no
// longer be the start of a redact match, and keeps the rest pending. The kept
// tail is at least as long as the longest proper prefix of the redact value
// that ends the buffer, so a value split at the flush point is still redacted
// when its remaining bytes arrive. A complete match is never cut in two.
func (w *logWriter) flushOverflow() {
	if w.redact == "" {
		w.Flush()
		return
	}
	b := w.pending
	c := len(b) - w.holdBackLen(b)
	for {
		s := w.straddleStart(b, c)
		if s < 0 {
			break
		}
		c = s
	}
	if c == 0 {
		return
	}
	w.logLine(b[:c])
	w.pending = append([]byte(nil), b[c:]...)
}

// holdBackLen returns the length of the longest suffix of b that is a proper
// prefix of the redact value (at most len(redact)-1 bytes).
func (w *logWriter) holdBackLen(b []byte) int {
	for k := min(len(w.redact)-1, len(b)); k > 0; k-- {
		if bytes.Equal(b[len(b)-k:], []byte(w.redact[:k])) {
			return k
		}
	}
	return 0
}

// straddleStart returns the start of the first complete redact match in b
// that begins before cut and ends after it, or -1 if there is none.
func (w *logWriter) straddleStart(b []byte, cut int) int {
	n := len(w.redact)
	for s := max(0, cut-n+1); s < cut; s++ {
		if s+n <= len(b) && bytes.Equal(b[s:s+n], []byte(w.redact)) {
			return s
		}
	}
	return -1
}

// Flush logs any buffered unterminated line. At end of stream a trailing
// partial match cannot be completed any more, so it is masked, not logged.
func (w *logWriter) Flush() {
	if len(w.pending) > 0 {
		if w.redact == "" {
			w.emit(string(w.pending))
		} else {
			w.emit(w.redactFinal(w.pending))
		}
	}
	w.pending = nil
}

// redactFinal replaces every complete redact match in b with "[redacted]" and
// masks a trailing proper prefix of the redact value.
func (w *logWriter) redactFinal(b []byte) string {
	var out strings.Builder
	want := []byte(w.redact)
	for i := 0; i < len(b); {
		if bytes.HasPrefix(b[i:], want) {
			out.WriteString("[redacted]")
			i += len(want)
			continue
		}
		if len(b)-i < len(want) && bytes.HasPrefix(want, b[i:]) {
			out.WriteString("[redacted]")
			break
		}
		out.WriteByte(b[i])
		i++
	}
	return out.String()
}

func (w *logWriter) logLine(b []byte) {
	line := string(b)
	if w.redact != "" {
		line = strings.ReplaceAll(line, w.redact, "[redacted]")
	}
	w.emit(line)
}

func (w *logWriter) emit(line string) {
	line = strings.TrimSuffix(line, "\r")
	if line != "" {
		log.Printf("[%s] %s", w.prefix, line)
	}
}
