package launcher

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// e2eHelperMarker selects the child-process helper below.
const e2eHelperMarker = "KNIRV_TEST_OPERATOR_ENV_E2E_HELPER"

// e2eNonceName carries a per-run random nonce into the child. The helper echoes it in its
// completion marker, so a marker printed by anything other than this run's helper cannot match.
const e2eNonceName = "KNIRV_TEST_OPERATOR_ENV_E2E_NONCE"

// e2eCompletionPrefix starts the line the helper prints as its LAST statement. The line is
// "<prefix> <nonce> <count> <digest>": the nonce of this run, the number of checks that passed, and
// a sha256 over their names in the order they passed. The parent requires the exact line for the
// ordered list e2eCheckNames, so a helper that exits early, skips a check, runs them out of order,
// or prints the marker without running its checks cannot produce it.
const e2eCompletionPrefix = "KNIRV_TEST_OPERATOR_ENV_E2E_COMPLETED"

// e2eCheckNames is the ordered list of checks the helper must pass, in the order it runs them.
var e2eCheckNames = []string{
	"names_stripped",
	"token_file_applied",
	"token_file_content",
	"gateway_env_path",
	"gateway_env_clean",
	"xion_env_clean",
	"ipfs_env_clean",
	"text_embedder_env_clean",
}

// e2eCheckRecorder accumulates the checks that passed. The helper calls record only after a check's
// assertions have returned, so a failed assertion (t.Fatalf) exits before it is recorded.
type e2eCheckRecorder struct {
	h     hash.Hash
	count int
}

func newE2ECheckRecorder() *e2eCheckRecorder {
	return &e2eCheckRecorder{h: sha256.New()}
}

// record adds one passed check, by name, to the running digest.
func (r *e2eCheckRecorder) record(name string) {
	r.count++
	fmt.Fprintf(r.h, "%s|ok\n", name)
}

// line returns the completion line for the checks recorded so far.
func (r *e2eCheckRecorder) line(nonce string) string {
	return fmt.Sprintf("%s %s %d %s", e2eCompletionPrefix, nonce, r.count, hex.EncodeToString(r.h.Sum(nil)))
}

// e2eExpectedLine is the completion line of a run in which exactly names passed, in that order.
func e2eExpectedLine(nonce string, names []string) string {
	r := newE2ECheckRecorder()
	for _, n := range names {
		r.record(n)
	}
	return r.line(nonce)
}

// hasLine reports whether out contains line as a whole line (a trailing CR is ignored).
func hasLine(out, line string) bool {
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSuffix(l, "\r") == line {
			return true
		}
	}
	return false
}

// operatorEnvCanary is what an operator exports in the shell. It must never become a token.
const operatorEnvCanary = "OPERATOR-EXPORTED-TUNNEL-TOKEN-CANARY-51c2"

// rootKeyCanary stands in for the value the launcher reads from root.key, the only tunnel source.
const rootKeyCanary = "ROOT-KEY-TUNNEL-TOKEN-CANARY-8e0d"

// e2eVerdict decides the parent's verdict from the child's combined output and exit error.
// It returns "" when the run is acceptable, otherwise the reason it is not. It is a pure function
// so the meta-test can exercise every branch without spawning a process.
func e2eVerdict(out string, childErr error, nonce string) string {
	if childErr != nil {
		return fmt.Sprintf("operator-env e2e helper failed: %v", childErr)
	}
	if strings.Contains(out, "--- FAIL") || strings.Contains(out, "panic:") {
		return "operator-env e2e helper reported a failure"
	}
	if strings.Contains(out, "--- SKIP: "+"TestOperatorExportedTunnelTokenHelper") {
		return "operator-env e2e helper was skipped, so no check ran"
	}
	if !hasLine(out, e2eExpectedLine(nonce, e2eCheckNames)) {
		return "operator-env e2e helper did not print the completion line for every check, in order"
	}
	for _, v := range []string{operatorEnvCanary, rootKeyCanary} {
		if strings.Contains(out, v) {
			return "a tunnel token value reached the helper output"
		}
	}
	return ""
}

// newE2ENonce returns a fresh random nonce for one parent run.
func newE2ENonce(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("nonce: %v", err)
	}
	return hex.EncodeToString(b)
}

// TestOperatorExportedTunnelTokenE2E runs a fresh process whose environment carries the three
// operator-facing tunnel names (as an operator's shell export would). The helper then goes through
// the launcher's real sequence: init scrub, candidate selection, token file, child environments.
// Parent and child are separate processes, so the init() scrub is exercised as it runs in production.
//
// The parent passes only when the child prints the completion line with this run's nonce as its
// last output, after all of its checks. A child that exits 0 early, is skipped, or never runs its
// checks therefore fails. -test.v=true makes a skip visible to the parent as "--- SKIP".
func TestOperatorExportedTunnelTokenE2E(t *testing.T) {
	nonce := newE2ENonce(t)
	env := []string{e2eHelperMarker + "=1", e2eNonceName + "=" + nonce, "PATH=/usr/bin"}
	for _, name := range tunnelTokenEnvNames {
		env = append(env, name+"="+operatorEnvCanary)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestOperatorExportedTunnelTokenHelper$", "-test.count=1", "-test.v=true")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if reason := e2eVerdict(string(out), err, nonce); reason != "" {
		t.Fatalf("%s\n%s", reason, out)
	}
}

// TestOperatorExportedTunnelTokenVerdict is the meta-test for the parent's verdict. Each case is a
// child outcome the parent must reject; the accepted case is the real completion line. Without it
// the verdict could silently accept an early exit.
func TestOperatorExportedTunnelTokenVerdict(t *testing.T) {
	const nonce = "n0nce"
	names := e2eCheckNames
	without := func(i int) []string {
		out := append([]string(nil), names...)
		return append(out[:i], out[i+1:]...)
	}
	swapped := append([]string(nil), names...)
	swapped[1], swapped[2] = swapped[2], swapped[1]
	extra := append(append([]string(nil), names...), "unexpected_check")
	complete := "--- PASS: TestOperatorExportedTunnelTokenHelper\nPASS\n" + e2eExpectedLine(nonce, names) + "\n"
	cases := []struct {
		name    string
		out     string
		err     error
		wantErr bool
	}{
		{"completed", complete, nil, false},
		{"exit 0 before checks (no marker)", "PASS\n", nil, true},
		{"marker printed first, then return (no checks ran)", "PASS\n" + e2eExpectedLine(nonce, nil) + "\n", nil, true},
		{"one check skipped in the middle", "PASS\n" + e2eExpectedLine(nonce, without(3)) + "\n", nil, true},
		{"checks reordered", "PASS\n" + e2eExpectedLine(nonce, swapped) + "\n", nil, true},
		{"extra check name", "PASS\n" + e2eExpectedLine(nonce, extra) + "\n", nil, true},
		{"fixed digest with the right count", "PASS\n" + fmt.Sprintf("%s %s %d %s", e2eCompletionPrefix, nonce, len(names), strings.Repeat("0", 64)) + "\n", nil, true},
		{"marker with wrong nonce", "PASS\n" + e2eExpectedLine("other", names) + "\n", nil, true},
		{"marker line with trailing text", "PASS\n" + e2eExpectedLine(nonce, names) + " extra\n", nil, true},
		{"helper skipped", "--- SKIP: TestOperatorExportedTunnelTokenHelper\n" + e2eExpectedLine(nonce, names), nil, true},
		{"helper failed", "--- FAIL: TestOperatorExportedTunnelTokenHelper\n" + e2eExpectedLine(nonce, names), nil, true},
		{"child exit error", complete, fmt.Errorf("exit status 1"), true},
		{"canary printed", complete + operatorEnvCanary + "\n", nil, true},
	}
	for _, c := range cases {
		reason := e2eVerdict(c.out, c.err, nonce)
		if (reason != "") != c.wantErr {
			t.Errorf("%s: verdict %q, want error=%v", c.name, reason, c.wantErr)
		}
	}
}

// TestOperatorExportedTunnelTokenHelper runs only inside the child started by the test above.
// Its last statement prints the completion line; any early return or os.Exit skips that line.
func TestOperatorExportedTunnelTokenHelper(t *testing.T) {
	if os.Getenv(e2eHelperMarker) != "1" {
		t.Skip("helper for TestOperatorExportedTunnelTokenE2E")
	}
	nonce := os.Getenv(e2eNonceName)
	if nonce == "" {
		t.Fatal("helper started without its nonce")
	}
	rec := newE2ECheckRecorder()

	// The init() scrub must have removed the operator names before any launcher code runs.
	for _, name := range tunnelTokenEnvNames {
		if _, ok := os.LookupEnv(name); ok {
			t.Fatalf("%s still set after init", name)
		}
	}
	rec.record("names_stripped")

	// The launcher's only tunnel source is the root.key candidate set (startBackend).
	cands := tunnelTokenCandidates{Mainnet: rootKeyCanary}
	runDir := testRunDir(t)
	env := buildBackendEnv(os.Environ(), "KNIRV_API_PORT=8082")
	env, path, err := applyGatewayTunnelTokenEnv(env, "production", cands, runDir)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	rec.record("token_file_applied")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	if string(data) != rootKeyCanary {
		t.Fatal("token file does not hold the root.key candidate (the operator-exported value was taken or the file is missing)")
	}
	rec.record("token_file_content")

	gatewayEnv := childEnv(env)
	if got, ok := envValue(gatewayEnv, envTunnelTokenFile); !ok || got != path {
		t.Fatalf("gateway-bound env: %s = %q (present=%v), want the token file path", envTunnelTokenFile, got, ok)
	}
	rec.record("gateway_env_path")

	// Each child environment is checked in a fixed order, so the digest is deterministic.
	children := []struct {
		check string
		env   []string
	}{
		{"gateway_env_clean", gatewayEnv},
		{"xion_env_clean", xionChildEnv()},
		{"ipfs_env_clean", ipfsChildEnv(runDir)},
		{"text_embedder_env_clean", textEmbedderChildEnv()},
	}
	for _, c := range children {
		for _, name := range tunnelTokenEnvNames {
			if _, ok := envValue(c.env, name); ok {
				t.Fatalf("%s: %s present in child env", c.check, name)
			}
		}
		for _, entry := range c.env {
			if strings.Contains(entry, operatorEnvCanary) || strings.Contains(entry, rootKeyCanary) {
				t.Fatalf("%s: a tunnel token value is in the child env", c.check)
			}
		}
		rec.record(c.check)
	}

	// Last statement: every check above has passed, and each was recorded after its assertions. The
	// line carries the count and digest of the recorded checks, so a skipped, reordered, or unrun
	// check changes it and the parent fails.
	fmt.Println(rec.line(nonce))
}
