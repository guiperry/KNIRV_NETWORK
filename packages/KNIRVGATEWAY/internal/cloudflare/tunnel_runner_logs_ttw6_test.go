package cloudflare

// TTW6 tests: the real TunnelRunner's stdlib log output. The seam tests in
// cmd/gateway use a fake runner, so these drive tunnel.go itself. Each test
// swaps the stdlib logger and the cloudflared command seam, so none may call
// t.Parallel.

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
)

// ttw6Seq makes every API-path test use fresh token values. The validation and
// tunnel-list caches are keyed by token, so a repeated value (go test -count=N)
// would skip the lines this test checks.
var ttw6Seq atomic.Int64

// ttw6MinLeak is the shortest run of a canary that counts as a leak.
const ttw6MinLeak = 8

// ttw6Forms returns the encodings of a canary a log line could carry: raw,
// hex, and base64 (padded and raw, standard and URL).
func ttw6Forms(c string) []string {
	b := []byte(c)
	return []string{
		c,
		hex.EncodeToString(b),
		strings.ToUpper(hex.EncodeToString(b)),
		base64.StdEncoding.EncodeToString(b),
		base64.URLEncoding.EncodeToString(b),
		base64.RawStdEncoding.EncodeToString(b),
		base64.RawURLEncoding.EncodeToString(b),
	}
}

// ttw6Leak returns the first ttw6MinLeak-byte run of any canary form that s
// contains. A partial token is caught too, since any longer substring holds such
// a run.
func ttw6Leak(s string, canaries ...string) (string, bool) {
	for _, c := range canaries {
		for _, f := range ttw6Forms(c) {
			for i := 0; i+ttw6MinLeak <= len(f); i++ {
				if strings.Contains(s, f[i:i+ttw6MinLeak]) {
					return f[i : i+ttw6MinLeak], true
				}
			}
		}
	}
	return "", false
}

// ttw6SpawnPrintsToken replaces the cloudflared command with a shell child that
// writes the token it was handed to stdout and stderr, so the logWriter path is
// exercised with a real child.
func ttw6SpawnPrintsToken(t *testing.T) {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	old := cloudflaredCommand
	t.Cleanup(func() { cloudflaredCommand = old })
	cloudflaredCommand = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, sh, "-c",
			`printf 'out=%s\n' "$TUNNEL_TOKEN"; printf 'err=%s' "$TUNNEL_TOKEN" >&2`)
	}
}

// TestTTW6RunTokenPathLogsNeverCarryToken drives the real TunnelRunner.Run on
// the pre-provisioned token path (no API calls), then Wait and Stop. It checks
// that the stdlib log, which tunnel.go writes to, never carries the token or a
// partial run of it, and that the expected lines were really logged.
func TestTTW6RunTokenPathLogsNeverCarryToken(t *testing.T) {
	const token = "CANARY-tunnel-token-9f3a7c2e8b1d"
	fakeCloudflaredPath(t)
	ttw6SpawnPrintsToken(t)
	buf := captureLog(t)

	tr := NewTunnelRunner(TunnelRunnerConfig{TunnelToken: token, ServicePort: 8081, Protocol: "http2"})
	if err := tr.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	tr.Wait()
	tr.Stop()

	out := buf.String()
	assertTTW6NoLeakIn(t, out, token)
	for _, want := range []string{
		"[cloudflare] starting cloudflared (token-based, protocol=http2)",
		"[cloudflare] cloudflared running (pid ",
		"[cloudflared] out=[redacted]",
		"[cloudflared-err] err=[redacted]",
		"[cloudflare] cloudflared stopped",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected log line %q, got:\n%s", want, out)
		}
	}
}

// ttw6Fake is a loopback stand-in for the Cloudflare v4 API. It serves the calls
// the provisioning path makes and answers with a success envelope. It rejects a
// request whose bearer token is not apiToken.
func ttw6Fake(t *testing.T, apiToken, tunnelToken string) http.Handler {
	t.Helper()
	const acct, zone, tid = "acct-ttw6", "zone-ttw6", "ttw6-tid-1f2e3d"
	write := func(w http.ResponseWriter, result any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true, "errors": []any{}, "messages": []any{}, "result": result,
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"success":false,"errors":[{"code":10000,"message":"bad token"}],"messages":[],"result":null}`)
			return
		}
		p := r.URL.Path
		switch {
		case r.Method == "GET" && p == "/user/tokens/verify":
			write(w, map[string]any{"status": "active"})
		case r.Method == "GET" && p == "/accounts/"+acct+"/cfd_tunnel":
			write(w, []any{})
		case r.Method == "POST" && p == "/accounts/"+acct+"/cfd_tunnel":
			write(w, map[string]any{"id": tid, "name": "ttw6-tunnel"})
		case r.Method == "PUT" && p == "/accounts/"+acct+"/cfd_tunnel/"+tid+"/configurations":
			write(w, map[string]any{})
		case r.Method == "POST" && p == "/zones/"+zone+"/dns_records":
			write(w, map[string]any{})
		case r.Method == "GET" && p == "/accounts/"+acct+"/cfd_tunnel/"+tid+"/token":
			write(w, tunnelToken)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"success":false,"errors":[{"code":7003,"message":"no route"}],"messages":[],"result":null}`)
		}
	})
}

// ttw6RunProvisioning runs the full provisioning path (validate, provision, get
// the tunnel token, spawn cloudflared) against a loopback fake API and returns
// everything logged, plus the two canaries used.
func ttw6RunProvisioning(t *testing.T) (logged string, canaries []string) {
	t.Helper()
	seq := ttw6Seq.Add(1)
	apiToken := fmt.Sprintf("CANARY-api-token-%d-4d8e1b6f0a2c", seq)
	tunnelToken := fmt.Sprintf("CANARY-tunnel-token-%d-7b2c9e5d1a3f", seq)
	fakeCloudflaredPath(t)
	ttw6SpawnPrintsToken(t)

	srv := httptest.NewServer(ttw6Fake(t, apiToken, tunnelToken))
	t.Cleanup(srv.Close)
	buf := captureLog(t)
	log.SetFlags(0) // no timestamp prefix, so each line starts with "[" or "cloudflare "

	tr := &TunnelRunner{
		api: &API{
			token:      apiToken,
			zoneID:     "zone-ttw6",
			accountID:  "acct-ttw6",
			httpClient: srv.Client(),
			baseURL:    srv.URL,
		},
		tunnelName:  "ttw6-tunnel",
		hostname:    "gw-ttw6.example.test",
		servicePort: 8081,
		protocol:    "http2",
		done:        make(chan struct{}),
	}
	if err := tr.Run(context.Background()); err != nil {
		t.Fatalf("Run (provisioning path): %v", err)
	}
	tr.Wait()
	tr.Stop()
	return buf.String(), []string{tunnelToken, apiToken}
}

// ttw6TunnelLines keeps the lines tunnel.go and logWriter write: those start
// with "[". api.go's own log lines start with "cloudflare " and are checked by
// TestTTW6APIClientLogsDoNotCarryTunnelToken instead.
func ttw6TunnelLines(out string) string {
	var keep []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "[") {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n")
}

// TestTTW6ProvisioningPathRunnerLogsNeverCarryToken checks the lines tunnel.go
// writes on the provisioning path (validate, create, configure, DNS, spawn,
// stop) carry no canary run. It also checks those lines were logged.
func TestTTW6ProvisioningPathRunnerLogsNeverCarryToken(t *testing.T) {
	out, canaries := ttw6RunProvisioning(t)
	lines := ttw6TunnelLines(out)
	if leak, ok := ttw6Leak(lines, canaries...); ok {
		t.Fatalf("runner log lines carry canary run %q:\n%s", leak, lines)
	}
	for _, want := range []string{
		"[cloudflare] API token validated",
		"[cloudflare] creating tunnel: ttw6-tunnel",
		"[cloudflare] configured ingress: gw-ttw6.example.test → http://localhost:8081",
		"[cloudflare] DNS record created: gw-ttw6.example.test → ttw6-tid-1f2e3d.cfargotunnel.com",
		"[cloudflare] starting cloudflared (token-based, protocol=http2)",
		"[cloudflare] cloudflared stopped",
	} {
		if !strings.Contains(lines, want) {
			t.Fatalf("expected runner log line %q, got:\n%s", want, lines)
		}
	}
}

// ttw6KnownAPIClientLeak was true while api.go's do() logged every response
// body in full (the body of GET .../token is the tunnel token). The fix is in
// do(): successful bodies are never logged. It is false, so the check below
// enforces it.
const ttw6KnownAPIClientLeak = false

// TestTTW6APIClientLogsDoNotCarryTunnelToken checks every log line of the
// provisioning path, including api.go's, for a canary run. It was the known
// api.go:379 leak; it now runs and must pass.
func TestTTW6APIClientLogsDoNotCarryTunnelToken(t *testing.T) {
	if ttw6KnownAPIClientLeak {
		t.Skip("KNOWN LEAK: api.go logs the GET .../token response body, which holds the tunnel token")
	}
	out, canaries := ttw6RunProvisioning(t)
	if leak, ok := ttw6Leak(out, canaries...); ok {
		t.Fatalf("log carries canary run %q:\n%s", leak, out)
	}
}

// assertTTW6NoLeakIn fails if out carries a canary run.
func assertTTW6NoLeakIn(t *testing.T, out string, canaries ...string) {
	t.Helper()
	if leak, ok := ttw6Leak(out, canaries...); ok {
		t.Fatalf("canary run %q reached the stdlib log:\n%s", leak, out)
	}
}

// TestTTW6DetectorCatchesLeaks is the control for this file's detector.
func TestTTW6DetectorCatchesLeaks(t *testing.T) {
	const c = "CANARY-tunnel-token-9f3a7c2e8b1d"
	if _, ok := ttw6Leak("x "+c[:8]+" y", c); !ok {
		t.Fatal("detector missed an 8-byte raw prefix")
	}
	if _, ok := ttw6Leak("x "+hex.EncodeToString([]byte(c[3:20])), c); !ok {
		t.Fatal("detector missed a hex-encoded run")
	}
	if _, ok := ttw6Leak("x "+base64.StdEncoding.EncodeToString([]byte(c))[4:20], c); !ok {
		t.Fatal("detector missed a base64-encoded run")
	}
	if leak, ok := ttw6Leak("[cloudflare] creating tunnel: ttw6-tunnel", c); ok {
		t.Fatalf("detector flagged clean text on %q", leak)
	}
}
