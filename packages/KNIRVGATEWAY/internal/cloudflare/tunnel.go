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

	// tokenFile is an absolute path to a file holding the tunnel token
	// (TUNNEL_TOKEN_FILE). It is read once, when the tunnel starts.
	tokenFile string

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

	// TunnelTokenFile is an absolute path to a file holding the tunnel token
	// (TUNNEL_TOKEN_FILE). Setting both TunnelToken and TunnelTokenFile is an
	// error. The file must be a regular file, not a symlink, with mode 0600 or
	// narrower; see readTunnelTokenFile.
	TunnelTokenFile string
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
		tokenFile:   cfg.TunnelTokenFile,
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

	if tr.tunnelToken != "" || tr.tokenFile != "" {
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
// created manually through the Cloudflare dashboard. The token comes either
// from TunnelToken or from TunnelTokenFile, never both. Every refusal happens
// before a child process is started.
func (tr *TunnelRunner) runWithToken(ctx context.Context) error {
	if tr.tunnelToken != "" && tr.tokenFile != "" {
		return fmt.Errorf("both a tunnel token and TUNNEL_TOKEN_FILE are set; set only one")
	}
	token := tr.tunnelToken
	if tr.tokenFile != "" {
		t, err := readTunnelTokenFile(tr.tokenFile)
		if err != nil {
			return err
		}
		token = t
	}
	return tr.spawnCloudflared(ctx, token, "")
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

// maxPendingLogBytes bounds how much unterminated output a logWriter holds
// before it decides what can be logged.
const maxPendingLogBytes = 64 << 10

// logWriter adapts a log prefix to an io.Writer for subprocess stdout/stderr.
// Output is split into lines across Write calls, so a line is logged whole and
// every run of the redact value is replaced by one "[redacted]", even when the
// value arrives split between writes or occurrences overlap each other.
// Call Flush after the child exits to log a final unterminated line.
//
// Redaction is over the union of all occurrences: a byte is hidden when some
// complete occurrence covers it. A trailing proper prefix of the redact value
// is masked whenever the output ends there (end of a line or end of stream),
// because it may be the start of the value.
type logWriter struct {
	prefix  string
	redact  string // secret value that must never be logged (e.g. the tunnel token)
	pending []byte // undecided bytes; after an overflow decision, fewer than len(redact) bytes
	// cover is the number of leading bytes of pending that belong to a run
	// whose "[redacted]" marker was already logged. They are dropped, not logged.
	cover int
}

func (w *logWriter) Write(p []byte) (int, error) {
	// Only the new bytes can hold a newline. Bytes before them were already
	// searched, so a long unterminated line is not rescanned on every write.
	from := len(w.pending)
	w.pending = append(w.pending, p...)
	for {
		i := bytes.IndexByte(w.pending[from:], '\n')
		if i < 0 {
			break
		}
		i += from
		w.logLine(w.pending[:i])
		w.pending = w.pending[i+1:]
		from = 0 // what remains lies entirely in the new bytes
	}
	if len(w.pending) > maxPendingLogBytes {
		w.flushOverflow()
	}
	return len(p), nil
}

// flushOverflow decides and logs as much of an over-long unterminated buffer
// as can be decided. Only a trailing proper prefix of the redact value (fewer
// than len(redact) bytes) is kept undecided, so memory stays bounded however
// long the stream runs, and no run is ever split without its marker.
func (w *logWriter) flushOverflow() {
	if w.redact == "" {
		w.Flush()
		return
	}
	out, rest, restCover := w.decide(w.pending, w.cover, false)
	w.emit(out)
	w.pending = append([]byte(nil), w.pending[rest:]...)
	w.cover = restCover
}

// Flush logs any buffered unterminated line. At end of stream a trailing
// partial match cannot be completed any more, so it is masked, not logged.
func (w *logWriter) Flush() {
	if w.redact == "" {
		if len(w.pending) > 0 {
			w.emit(string(w.pending))
		}
	} else {
		out, _, _ := w.decide(w.pending, w.cover, true)
		w.emit(out)
	}
	w.pending = nil
	w.cover = 0
}

func (w *logWriter) logLine(b []byte) {
	if w.redact == "" {
		w.emit(string(b))
		return
	}
	// A line is complete, so nothing after it can extend a run or complete a
	// partial match: decide it as final.
	out, _, _ := w.decide(b, w.cover, true)
	w.cover = 0
	w.emit(out)
}

// decide scans b, the undecided bytes, where the first cover bytes belong to a
// run already marked. It returns the text that can be logged now and how many
// leading bytes of b are consumed. When final is false, scanning stops at the
// first position where a redact occurrence might still be in progress, and
// that suffix (shorter than len(redact) bytes) is returned as the remainder,
// with restCover bytes of it still covered by a run. When final is true,
// everything is decided and the remainder is empty.
//
// A run is one "[redacted]" for the union of the complete occurrences that
// overlap each other. Each occurrence that starts past the end of the current
// run opens a new run.
func (w *logWriter) decide(b []byte, cover int, final bool) (out string, rest, restCover int) {
	n := len(w.redact)
	want := []byte(w.redact)
	const marker = "[redacted]"
	var sb strings.Builder
	runEnd := cover
	for i := 0; i < len(b); i++ {
		covered := i < runEnd
		if i+n <= len(b) && bytes.Equal(b[i:i+n], want) {
			if covered {
				runEnd = max(runEnd, i+n) // extends the open run
			} else {
				sb.WriteString(marker)
				runEnd = i + n
			}
			continue
		}
		if len(b)-i < n && bytes.HasPrefix(want, b[i:]) {
			// A partial occurrence starts here and may still complete.
			if final {
				if !covered {
					sb.WriteString(marker)
				}
				return sb.String(), len(b), 0
			}
			return sb.String(), i, max(runEnd-i, 0)
		}
		if !covered {
			sb.WriteByte(b[i])
		}
	}
	return sb.String(), len(b), 0
}

func (w *logWriter) emit(line string) {
	line = strings.TrimSuffix(line, "\r")
	if line != "" {
		log.Printf("[%s] %s", w.prefix, line)
	}
}
