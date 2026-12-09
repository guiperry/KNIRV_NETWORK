package launcher

// Root tx-chain registry record publisher (root tx-chain design rev 2, section
// 2.1/2.2).
//
// When this launcher resolves the node as ROOT it derives the immutable root
// registry id (a fixed genesis constant, never operator-supplied and never taken
// from the registry or a caller), builds the RegistryRecord, signs it with the
// canonical KNIRVSDK secp256k1 path using the in-process root-owner signer, and
// POSTs the signed envelope to the deployed REGISTRY.KNIRV.NETWORK worker's
// signed registration endpoint. The Worker verifies the envelope against its
// configured trusted root identity and immutable root registry id; the launcher
// only ever reaches the Worker over HTTPS outbound.
//
// Signing (owner decision N12.4, 2026-11-12; InitOps3): root registry records
// are signed through the OpenBao RemoteSigner for the `root-owner` plugin key,
// verified to hold the same public key as the root.key owner identity. There is NO
// legacy-local fallback: if OpenBao is absent, degraded, unauthenticated,
// unreachable, or holds a different key, publishing fails closed with a clear
// degraded reason. The key is never written to env vars, args, files, or logs.
// Only configuration-permanent conditions are persisted as terminal DEGRADED state
// (HTTP 500 / code 1101, OpenBao disabled or unconfigured, no launcher token,
// root-owner key mismatch), so a restart does not hammer the Worker with the same
// invalid signer. Transient failures (OpenBao not Ready, socket or transport
// errors, timeouts, registry 5xx) are retried in-process with a bounded backoff and
// are retried again at the next boot; they are never persisted as terminal.
//
// If the node is not ROOT it publishes nothing for the root id.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/guiperry/knirv-sdk-go/secrets"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"

	"knirv-server/internal/knirvbao"
)

// publisherNoncePathFunc returns the file used to persist the root-registry
// publisher nonce across restarts. Overridable in tests. The path itself is
// never logged.
var publisherNoncePathFunc = defaultPublisherNoncePath

// publisherNonceMu serializes nonce reads/writes so two launcher goroutines
// cannot race on the same nonce file.
var publisherNonceMu sync.Mutex

// registryHTTPClient is a bounded client for outbound registry calls: a finite
// timeout prevents a stalled Worker from hanging the launcher, and bodies are
// read through io.LimitReader at the call sites.
var registryHTTPClient = &http.Client{Timeout: 15 * time.Second}

// maxRegistryRespBytes bounds how much of a Worker response we read, so a
// malformed or hostile response cannot exhaust memory.
const maxRegistryRespBytes = 4 * 1024

// publisherNoncePathIn returns the nonce path inside the app data dir, or "" when
// the dir cannot be resolved; nextPublisherNonce then fails closed. There is no
// os.TempDir fallback: a predictable shared path would let another local user
// pre-create the nonce file.
func publisherNoncePathIn(dir string, err error) string {
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "root_registry_nonce")
}

func defaultPublisherNoncePath() string {
	dir, err := getAppDataDir()
	return publisherNoncePathIn(dir, err)
}

// deriveRootRegistryID returns the immutable root registry id: a fixed genesis
// constant derived deterministically from the root owner public key. It is not
// configurable, operator-supplied, or caller-influenced.
func deriveRootRegistryID(ownerPubKey []byte) string {
	sum := sha256.Sum256(ownerPubKey)
	return "knirvroot1" + hex.EncodeToString(sum[:8])
}

// rootPublicKeyFromHex returns the compressed public key for a hex-encoded root
// private key. It is used to derive this root node's immutable network-registry
// id. An error is returned for an invalid key.
func rootPublicKeyFromHex(hexKey string) ([]byte, error) {
	priv, err := decodeRootPrivateKey(hexKey)
	if err != nil {
		return nil, err
	}
	signer, err := knirvsigning.NewLocalSigner(priv)
	if err != nil {
		return nil, err
	}
	return signer.PublicKey(), nil
}

// decodeRootPrivateKey accepts the conventional 0x prefix emitted by several
// key-management tools. The root.key value remains hex-only after normalization;
// accepting the prefix keeps registry setup and publication on the same key path.
func decodeRootPrivateKey(hexKey string) ([]byte, error) {
	key := strings.TrimSpace(hexKey)
	if len(key) >= 2 && (key[:2] == "0x" || key[:2] == "0X") {
		key = key[2:]
	}
	return hex.DecodeString(key)
}

// configureNodeRegistrationID sets KNIRV_NODE_REGISTRATION_ID in the launcher
// process for the node-registry heartbeat. A ROOT node derives it from the root
// owner public key (an immutable genesis constant) and overrides any inherited
// value, so an operator/attacker cannot make the node register under a foreign
// id. Non-root nodes clear it: a root-derived or inherited id must never be used
// by a non-root heartbeat. nodeRegistryRegistration reads this env at heartbeat
// time, so it must be set before startNodeRegistry runs.
func (app *ServerApp) configureNodeRegistrationID(isRoot bool, rootPrivKeyHex string) {
	if isRoot {
		pub, err := rootPublicKeyFromHex(rootPrivKeyHex)
		if err != nil {
			log.Printf("[KEY] could not derive root network-registry id: %v", err)
			return
		}
		os.Setenv(nodeRegistrationIDEnv, deriveRootRegistryID(pub))
		return
	}
	os.Unsetenv(nodeRegistrationIDEnv)
}

// nextPublisherNonce loads the last published nonce (0 if none), advances it by
// one (rejecting uint64 overflow), persists the new value atomically (O_EXCL
// random temp, fsync, rename), and validates the final file (regular, 0600, no
// symlink). It returns the new nonce. The in-memory lock and the atomic temp
// guard against concurrent writers and symlink/tmp races.
func nextPublisherNonce() (uint64, error) {
	path := publisherNoncePathFunc()
	if path == "" {
		return 0, fmt.Errorf("no publisher nonce path configured")
	}
	publisherNonceMu.Lock()
	defer publisherNonceMu.Unlock()

	// OS-backed lock so two processes (e.g. a restarted launcher racing a still
	// live one) cannot interleave read-increment-write on the nonce file. The
	// sidecar lock file is created 0600 and held for the whole operation.
	unlock, err := lockNonce(path)
	if err != nil {
		return 0, err
	}
	defer unlock()

	// Validate the final path BEFORE reading it: Lstat does not follow symlinks, so
	// a symlinked/non-regular/relaxed-mode file is rejected without ever being
	// opened or read. The old code read first, which silently followed the symlink.
	var current uint64
	if fi, serr := os.Lstat(path); serr == nil {
		if err := verifyNonceFileInfo(fi); err != nil {
			return 0, fmt.Errorf("publisher nonce: %w", err)
		}
		data, rerr := readNonceFile(path)
		if rerr != nil {
			return 0, fmt.Errorf("read publisher nonce: %w", rerr)
		}
		n, perr := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
		if perr != nil {
			return 0, fmt.Errorf("corrupt publisher nonce %q: %w", string(data), perr)
		}
		current = n
	} else if !os.IsNotExist(serr) {
		return 0, fmt.Errorf("stat publisher nonce: %w", serr)
	}

	if current == math.MaxUint64 {
		return 0, fmt.Errorf("publisher nonce overflow")
	}
	next := current + 1
	if err := writeNonceAtomic(path, next); err != nil {
		return 0, err
	}
	if err := verifyNonceFile(path); err != nil {
		return 0, err
	}
	return next, nil
}

// lockNonce takes an OS-backed exclusive lock on a sidecar lock file so the
// read-increment-write of the publisher nonce is serialized across processes, not
// just goroutines. It returns an unlock function that releases the lock.
func lockNonce(path string) (func(), error) {
	lockPath := path + ".lock"
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("nonce lock open: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("nonce lock: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// readNonceFile reads the nonce with O_NOFOLLOW so a symlink at the path cannot be
// followed even in the narrow window after the Lstat validation.
func readNonceFile(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open nonce: %w", err)
	}
	defer syscall.Close(fd)
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	return io.ReadAll(f)
}

// writeNonceAtomic writes value to path via an exclusive random temp file with
// fsync then rename, so a reader never sees a partial nonce and a stale symlink
// at the target cannot redirect the write.
func writeNonceAtomic(path string, value uint64) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("nonce dir: %w", err)
	}
	randBytes := make([]byte, 8)
	if _, err := rand.Read(randBytes); err != nil {
		return fmt.Errorf("nonce rand: %w", err)
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".knirv-root-registry-nonce-%x.tmp", randBytes))
	f, err := os.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("nonce temp: %w", err)
	}
	if _, err := f.WriteString(strconv.FormatUint(value, 10)); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("nonce write: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("nonce fsync: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("nonce close: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("nonce persist: %w", err)
	}
	return nil
}

// verifyNonceFile rejects a final nonce file that is not a regular 0600 file with
// no symlink, so a replaced/located symlink or relaxed mode cannot be used to
// exfiltrate or tamper the nonce.
func verifyNonceFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("nonce stat: %w", err)
	}
	return verifyNonceFileInfo(info)
}

// verifyNonceFileInfo is the symlink/mode check used both for the pre-read
// validation (the caller already has the Lstat result) and the post-write check.
func verifyNonceFileInfo(info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("publisher nonce is a symlink")
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("publisher nonce is not a regular file")
	}
	if info.Mode().Perm() != 0o600 {
		return fmt.Errorf("publisher nonce has unsafe mode %v", info.Mode().Perm())
	}
	return nil
}

// signRootRegistryRecord signs a root-tx-chain registry record with the given
// signer. This is the single seam through which all root-registry signing flows;
// swapping to the Bao RemoteSigner later changes only how `signer` is
// constructed at the call site. The envelope matches the Rust-core
// `sign_registry_record` shape the Worker verifies (domain knirv.registry,
// purpose root-tx-chain-record, nonce "root-tx-chain:<n>", canonical JSON
// payload).
func signRootRegistryRecord(ctx context.Context, signer knirvsigning.RemoteSigner, record knirvsigning.RegistryRecord, chainID string, issuedAt uint64) (knirvsigning.SignedMessage, error) {
	payload, err := json.Marshal(record)
	if err != nil {
		return knirvsigning.SignedMessage{}, fmt.Errorf("marshal registry record: %w", err)
	}
	envelope := knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        knirvsigning.RegistryDomain,
		Purpose:       knirvsigning.PurposeRootTxChainRecord,
		ChainID:       chainID,
		Nonce:         fmt.Sprintf("root-tx-chain:%d", record.Nonce),
		IssuedAtUnix:  int64(issuedAt),
		ExpiresAtUnix: int64(record.ExpiresAtUnix),
		Payload:       payload,
	}
	return signer.SignMessage(ctx, envelope)
}

// rootOwnerBaoSignerName is the logical name of the OpenBao root-owner identity.
const rootOwnerBaoSignerName = "root-owner"

// openRootOwnerBaoSigner resolves the OpenBao RemoteSigner for root-owner over the
// given socket. It is a package seam so unit tests can substitute a fake Bao without
// a live vault; production always uses the SDK BaoProvider.
var openRootOwnerBaoSigner = func(ctx context.Context, socket, token string) (knirvsigning.RemoteSigner, error) {
	return secrets.NewBaoProvider(socket, token).Signer(ctx, rootOwnerBaoSignerName)
}

// rootRegistrySigner selects the signer for root registry records. owner is the
// SDK LocalSigner built from the decrypted root.key; it is used only to verify the
// OpenBao remote identity, never to sign a registry record. The function returns
// an error instead of any local fallback: the OpenBao RemoteSigner for root-owner
// is mandatory and must hold the same public key as owner. The source is
// "openbao" on success and empty on failure.
//
// The OpenBao path authenticates with the launcher's in-process token
// (KNIRV_BAO_TOKEN), the same credential the launcher already uses to mint child
// role secret-ids. A narrower root-owner-only token is a follow-up (needs the live
// vault and AppRole provisioning).
func (app *ServerApp) rootRegistrySigner(ctx context.Context, owner knirvsigning.RemoteSigner) (knirvsigning.RemoteSigner, string, error) {
	// fail reports a signer error. permanent is true only for configuration-permanent
	// conditions; every other failure is transient and is not persisted.
	fail := func(reason string, permanent bool) (knirvsigning.RemoteSigner, string, error) {
		log.Printf("[REGISTRY] DEGRADED root registry signing: fail closed (%s)", reason)
		return nil, "", &registrySignerError{Reason: reason, Permanent: permanent}
	}
	if app == nil || app.bao == nil {
		// The OpenBao manager is built only when the OpenBao secrets backend is
		// enabled, so a missing manager is a configuration condition.
		return fail("OpenBao manager not configured", true)
	}
	st := app.bao.Health()
	if st.State != knirvbao.Ready {
		// Absent or Degraded at boot is transient: OpenBao may still be starting,
		// restarting or stopping.
		reason := strings.TrimSpace(st.Reason)
		if reason == "" {
			reason = string(st.State)
		}
		return fail(fmt.Sprintf("OpenBao state %s: %s", st.State, reason), false)
	}
	token := strings.TrimSpace(baoAdminToken())
	if token == "" {
		// The launcher token is read once from the environment and .env before any
		// publish starts and is not set later in the process, so a missing token is
		// a configuration condition, not a momentary boot state.
		return fail("no OpenBao token in launcher", true)
	}
	bctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	remote, err := openRootOwnerBaoSigner(bctx, app.bao.Socket(), token)
	if err != nil {
		// Socket, transport and timeout errors are transient.
		return fail(fmt.Sprintf("OpenBao root-owner unavailable: %v", err), false)
	}
	if remote == nil {
		return fail("OpenBao root-owner signer is nil", false)
	}
	if !bytes.Equal(remote.PublicKey(), owner.PublicKey()) {
		return fail("OpenBao root-owner public key does not match root.key; not used", true)
	}
	return remote, "openbao", nil
}

// publishRootRegistryRecord derives the root registry id, builds and signs the
// RegistryRecord through the mandatory OpenBao RemoteSigner (see
// rootRegistrySigner), and POSTs it to the Worker's signed registration endpoint.
// It returns nil on success. The Worker URL must be HTTPS except for an explicit
// loopback test endpoint.
func (app *ServerApp) publishRootRegistryRecord(ctx context.Context, rootPrivKeyHex string) error {
	priv, err := decodeRootPrivateKey(rootPrivKeyHex)
	if err != nil {
		return fmt.Errorf("decode root key: %w", err)
	}
	// SDK owner signer: used to derive the root id and verify the Bao key, never
	// to sign the registry record. The key is never written to env/args/files/logs.
	owner, err := knirvsigning.NewLocalSigner(priv)
	if err != nil {
		return fmt.Errorf("root signer: %w", err)
	}
	ownerPub := owner.PublicKey()
	signer, source, err := app.rootRegistrySigner(ctx, owner)
	if err != nil {
		return err
	}
	log.Printf("[REGISTRY] root registry record signing source: %s", source)
	rootRegistryID := deriveRootRegistryID(ownerPub)

	txAddr := TxChainAddress()
	if txAddr == "" {
		return fmt.Errorf("root tx-chain address unavailable; cannot publish root registry record")
	}

	nonce, err := nextPublisherNonce()
	if err != nil {
		return fmt.Errorf("publisher nonce: %w", err)
	}

	now := time.Now().Unix()
	// Bounded lifetime (<= REGISTRY_RECORD_MAX_TTL_SECONDS = 1 year) per the
	// Worker's verification.
	expiresAt := now + int64((365*24*60*60)-60)
	record := knirvsigning.RegistryRecord{
		ChainID:        rootRegistryID,
		TxChainAddress: txAddr,
		OwnerPubKey:    base64.StdEncoding.EncodeToString(ownerPub),
		Nonce:          nonce,
		ExpiresAtUnix:  uint64(expiresAt),
	}
	signed, err := signRootRegistryRecord(ctx, signer, record, rootRegistryID, uint64(now))
	if err != nil {
		return fmt.Errorf("sign root registry record: %w", err)
	}

	body := struct {
		Signed knirvsigning.SignedMessage `json:"signed"`
	}{Signed: signed}
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode registry record: %w", err)
	}

	endpoint, err := registryRegisterURL()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("build registry request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := registryHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("registry request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxRegistryRespBytes))
		// Keep only the numeric classification code: response bodies are
		// untrusted and are never echoed into logs.
		return &registryRejectionError{StatusCode: resp.StatusCode, Code: parseRegistryErrorCode(b)}
	}
	// Drain and discard any remaining body within the read bound.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxRegistryRespBytes))
	return nil
}

// registryRegisterURL returns the Worker's signed registration endpoint,
// requiring HTTPS. Plain HTTP is only permitted for an explicit loopback test
// endpoint (127.0.0.1 / localhost / ::1) so the launcher test suite can use an
// httptest server.
func registryRegisterURL() (string, error) {
	base := nodeRegistryBaseURL()
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("registry URL: %w", err)
	}
	if u.Scheme != "https" {
		host := u.Hostname()
		if host != "127.0.0.1" && host != "localhost" && host != "::1" {
			return "", fmt.Errorf("registry URL must be https, got %q", base)
		}
	}
	return strings.TrimRight(base, "/") + "/registry/register", nil
}

// publishRootRegistryWithRetry publishes the root registry record asynchronously
// with bounded retries and exponential backoff, so a stalled or temporarily
// unreachable Worker cannot block node startup. A configuration-permanent failure
// (HTTP 500 / code 1101, OpenBao unconfigured, no token, key mismatch) stops after
// the first attempt and is persisted as terminal DEGRADED state. A transient
// failure that exhausts the in-process attempts is logged and NOT persisted, so
// the next boot retries. It stops on context cancel.
func (app *ServerApp) publishRootRegistryWithRetry(ctx context.Context, rootPrivKeyHex string) {
	st, err := rootRegistryRegistrationStatus()
	if err != nil {
		log.Printf("[REGISTRY] DEGRADED registration failed: %v (not retried; operator must clear state file %q)", err, rootRegistryStatePathF())
		return
	}
	if st != nil && st.State == rootRegistryStateDegraded {
		// A previous version/configuration could start a root node without
		// constructing OpenBao, which persisted this otherwise-repairable
		// configuration error. Once OpenBao is genuinely ready, consume only
		// that stale marker and retry. All other terminal states (bad remote
		// signer, key mismatch, registry rejection) stay fail-closed until an
		// operator clears them explicitly.
		if app.canRetryAfterOpenBaoConfigurationRepair(st) {
			if err := clearRootRegistryDegradedState(st.Reason); err != nil {
				log.Printf("[REGISTRY] DEGRADED registration remains failed: could not clear repaired OpenBao state: %v", err)
				return
			}
			log.Printf("[REGISTRY] OpenBao is now ready; retrying registration after repaired signer configuration")
		} else {
			log.Printf("[REGISTRY] DEGRADED registration remains failed: %s (attempts %d; state file %q; not retried)", st.Reason, st.Attempts, rootRegistryStatePathF())
			return
		}
	}
	backoff := rootRegistryRetryBackoff
	for attempt := 1; attempt <= rootRegistryMaxAttempts; attempt++ {
		err := app.publishRootRegistryRecord(ctx, rootPrivKeyHex)
		if err == nil {
			log.Printf("[REGISTRY] Published root tx-chain registry record")
			return
		}
		class := classifyRegistryError(err)
		reason := registryFailureReason(err, class)
		log.Printf("Warning: root tx-chain registry record not published (attempt %d/%d): %v", attempt, rootRegistryMaxAttempts, err)
		if class == registryFailurePermanent {
			if werr := recordRootRegistryDegraded(reason, attempt); werr != nil {
				log.Printf("[REGISTRY] could not persist degraded registration state: %v", werr)
			}
			log.Printf("[REGISTRY] DEGRADED registration failed: %s (terminal, configuration; state file %q; attempts %d/%d; not retried on restart)", reason, rootRegistryStatePathF(), attempt, rootRegistryMaxAttempts)
			return
		}
		if attempt == rootRegistryMaxAttempts {
			log.Printf("[REGISTRY] DEGRADED registration not published: %s (transient; attempts %d/%d; not persisted, retried at next boot)", reason, attempt, rootRegistryMaxAttempts)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
	}
}

func (app *ServerApp) canRetryAfterOpenBaoConfigurationRepair(st *rootRegistryRegistrationState) bool {
	if st == nil || !strings.Contains(st.Reason, "OpenBao manager not configured") || app == nil || app.bao == nil {
		return false
	}
	return app.bao.Health().State == knirvbao.Ready
}

// maybePublishRootRegistry gates the root-record publish on node role and the
// presence of a root key. Non-root nodes (and nodes without a decrypted root
// key) publish nothing for the root id.
func (app *ServerApp) maybePublishRootRegistry(ctx context.Context, rootPrivKeyHex string) {
	resolved := app.roleResolution.Load()
	if resolved == nil || !resolved.IsRoot() {
		return
	}
	if strings.TrimSpace(rootPrivKeyHex) == "" {
		return
	}
	app.publishRootRegistryWithRetry(ctx, rootPrivKeyHex)
}
