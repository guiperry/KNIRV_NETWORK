package host

// This file ports the useful parts of the engine's agent/agentify runtime to
// the desktop client.  The browser bridge can only expose a worker and browser
// storage; this runtime owns an OS process and connects it to the Controller's
// existing signed supervisor relay.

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
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"knirv-installer/internal/hostallowlist"
)

const (
	hostSessionLabel       = "host-shell"
	hostAllowListFile      = "allowlist.json"
	hostPairingTTL         = 300
	hostBadgeRefreshPeriod = 5 * time.Minute
	hostHeartbeatPeriod    = time.Minute
	maxHostRelayPayload    = 1 << 20
)

// DVEBadge mirrors the bridge's badge contract.  A badge is a credential, not
// a locally asserted permission: the gateway remains the source of truth.
type DVEBadge struct {
	NFTTokenID       string   `json:"nftTokenID"`
	CollectionPath   string   `json:"collectionPath"`
	Capabilities     []string `json:"capabilities"`
	SupportedTags    []string `json:"supportedTags"`
	AttachedPolicies []string `json:"attachedPolicies"`
	StakeRequirement float64  `json:"stakeRequirement"`
	TrustTier        string   `json:"trustTier"`
	Active           bool     `json:"active"`
}

type hostDVEIdentity struct {
	NodeID        string
	DVEURI        string
	WalletAddress string
	MachineID     string
}

type HostPairing struct {
	Version       string   `json:"version"`
	Type          string   `json:"type"`
	PairingID     string   `json:"pairing_id"`
	SessionID     string   `json:"session_id"`
	EnvironmentID string   `json:"environment_id"`
	UserID        string   `json:"user_id"`
	DeviceID      string   `json:"device_id"`
	ExpiresAt     string   `json:"expires_at"`
	Capabilities  []string `json:"capabilities"`
}

type hostRelayWire struct {
	RequestID      string          `json:"request_id"`
	Relay          json.RawMessage `json:"relay,omitempty"`
	SignedEnvelope string          `json:"signed_envelope,omitempty"`
	Signature      string          `json:"signature,omitempty"`
	PublicKey      string          `json:"public_key,omitempty"`
	Address        string          `json:"address,omitempty"`
	PayloadB64     string          `json:"payload_b64,omitempty"`
}

type hostRelayResponse struct {
	RequestID       string `json:"request_id"`
	Envelope        string `json:"envelope,omitempty"`
	MessageEnvelope string `json:"message_envelope,omitempty"`
	Signature       string `json:"signature,omitempty"`
	PublicKey       string `json:"public_key,omitempty"`
	Purpose         string `json:"purpose"`
	PayloadB64      string `json:"payload_b64"`
	Error           string `json:"error,omitempty"`
}

// hostProcess is a deliberately small, portable adaptation of agentify's
// TerminalSession. It keeps process I/O owned by the client and never accepts
// an executable path or argv from the Controller.
type hostProcess struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	output lockedHostBuffer
	cancel context.CancelFunc
}

type lockedHostBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedHostBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(data)
}

func (b *lockedHostBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Len()
}

func (b *lockedHostBuffer) From(offset int) []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	data := b.b.Bytes()
	if offset >= len(data) {
		return nil
	}
	return append([]byte(nil), data[offset:]...)
}

func startHostProcess() (*hostProcess, error) {
	ctx, cancel := context.WithCancel(context.Background())
	command, args := hostShellCommand()
	cmd := exec.CommandContext(ctx, command, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("create host terminal input: %w", err)
	}
	p := &hostProcess{cmd: cmd, stdin: stdin, cancel: cancel}
	cmd.Stdout = &p.output
	cmd.Stderr = &p.output
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start host terminal: %w", err)
	}
	return p, nil
}

func hostShellCommand() (string, []string) {
	if runtime.GOOS == "windows" {
		return "cmd.exe", nil
	}
	return "/bin/sh", nil
}

func (p *hostProcess) write(input string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stdin == nil {
		return "", fmt.Errorf("host terminal is closed")
	}
	start := p.output.Len()
	if _, err := io.WriteString(p.stdin, input+"\n"); err != nil {
		return "", fmt.Errorf("write host terminal: %w", err)
	}
	// The interactive shell has no explicit command-completion protocol. A
	// short wait returns useful output without blocking the authenticated relay.
	time.Sleep(150 * time.Millisecond)
	data := p.output.From(start)
	if len(data) == 0 {
		return "", nil
	}
	return string(data), nil
}

func (p *hostProcess) interrupt() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cmd == nil || p.cmd.Process == nil {
		return fmt.Errorf("host terminal is closed")
	}
	return p.cmd.Process.Signal(os.Interrupt)
}

func (p *hostProcess) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		p.cancel()
	}
	if p.stdin != nil {
		_ = p.stdin.Close()
		p.stdin = nil
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
		_, _ = p.cmd.Process.Wait()
	}
}

// HostRuntime owns the registered OS DVE, its badge stack, and one explicitly
// paired shell. All inbound actions are signature-verified and replay-checked
// before reaching the process. Side effects additionally go through approval.
type HostRuntime struct {
	mu       sync.Mutex
	client   *http.Client
	identity hostDVEIdentity
	session  ControllerSession
	badges   map[string]DVEBadge
	process  *hostProcess
	pairing  HostPairing
	conn     *websocket.Conn
	lastSeq  uint64
	lease    uint64
	stop     chan struct{}
	stopped  sync.Once

	// allow is the default-deny Executor allow-list, checked before approval.
	allow *hostallowlist.Policy

	approve       func(context.Context, string, string) bool
	status        func(string)
	badgesChanged func([]DVEBadge)
}

// ActiveRuntimeHolder guards the single paired host runtime for the desktop UI.
type ActiveRuntimeHolder struct {
	sync.Mutex
	Runtime *HostRuntime
}

// ActiveRuntime is the process-wide host runtime slot.
var ActiveRuntime ActiveRuntimeHolder

func NewHostRuntime(session ControllerSession) (*HostRuntime, error) {
	identity, err := deriveHostDVEIdentity(session)
	if err != nil {
		return nil, err
	}
	// Missing, empty or malformed allow-list files all yield deny-all.
	allow := hostallowlist.Deny()
	if path, pathErr := hostStatePath(hostAllowListFile); pathErr == nil {
		allow, _ = hostallowlist.Load(path)
	}
	return &HostRuntime{
		client:        &http.Client{Timeout: 15 * time.Second},
		identity:      identity,
		session:       session,
		badges:        make(map[string]DVEBadge),
		stop:          make(chan struct{}),
		allow:         allow,
		approve:       func(context.Context, string, string) bool { return false },
		status:        func(string) {},
		badgesChanged: func([]DVEBadge) {},
	}, nil
}

func deriveHostDVEIdentity(session ControllerSession) (hostDVEIdentity, error) {
	base, err := TrustedGatewayURL(session.Gateway)
	if err != nil {
		return hostDVEIdentity{}, err
	}
	var me struct {
		WalletAddress string `json:"wallet_address"`
		Address       string `json:"address"`
		UserID        string `json:"user_id"`
		ID            string `json:"id"`
	}
	if err := AuthenticatedControllerJSON(context.Background(), http.DefaultClient, base+"/api/auth/me", session.Token, &me); err != nil {
		return hostDVEIdentity{}, fmt.Errorf("resolve Controller identity for host DVE: %w", err)
	}
	owner := firstNonEmpty(me.WalletAddress, me.Address, me.UserID, me.ID)
	if owner == "" {
		return hostDVEIdentity{}, fmt.Errorf("Controller identity has no stable owner address")
	}
	machineID, err := persistentHostMachineID()
	if err != nil {
		return hostDVEIdentity{}, err
	}
	sum := sha256.Sum256([]byte(owner + machineID))
	return hostDVEIdentity{
		NodeID:        "dve-" + hex.EncodeToString(sum[:8]),
		DVEURI:        "knirv://dve/" + url.PathEscape(owner) + "/host",
		WalletAddress: owner,
		MachineID:     machineID,
	}, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func persistentHostMachineID() (string, error) {
	path, err := hostStatePath("machine-id")
	if err != nil {
		return "", err
	}
	if data, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(data)) != "" {
		return strings.TrimSpace(string(data)), nil
	}
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generate host identity: %w", err)
	}
	value := hex.EncodeToString(bytes)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("persist host identity: %w", err)
	}
	return value, nil
}

func hostStatePath(name string) (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve client configuration directory: %w", err)
	}
	return filepath.Join(dir, "knirv-client", "host", name), nil
}

func (h *HostRuntime) Start() error {
	if err := h.RefreshBadges(context.Background()); err != nil {
		return err
	}
	if err := h.register(context.Background()); err != nil {
		return err
	}
	go h.maintainRegistration()
	h.status("Host DVE registered; badges are synchronized.")
	return nil
}

func (h *HostRuntime) maintainRegistration() {
	badgeTicker := time.NewTicker(hostBadgeRefreshPeriod)
	heartbeatTicker := time.NewTicker(hostHeartbeatPeriod)
	defer badgeTicker.Stop()
	defer heartbeatTicker.Stop()
	for {
		select {
		case <-h.stop:
			return
		case <-badgeTicker.C:
			if err := h.RefreshBadges(context.Background()); err == nil {
				_ = h.SyncRegistration(context.Background())
			}
		case <-heartbeatTicker.C:
			_ = h.heartbeat(context.Background())
		}
	}
}

func (h *HostRuntime) RefreshBadges(ctx context.Context) error {
	endpoint := strings.TrimRight(h.session.Gateway, "/") + "/api/v1/dve/badges/" + url.PathEscape(h.identity.WalletAddress)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.session.Token)
	resp, err := h.client.Do(req)
	if err != nil {
		return fmt.Errorf("fetch host DVE badges: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// A Controller without the optional badge index should behave like the
		// bridge's empty local-badge fallback, rather than preventing host
		// pairing altogether.
		h.replaceBadges(nil)
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch host DVE badges: gateway returned %s", resp.Status)
	}
	var badges []DVEBadge
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxHostRelayPayload)).Decode(&badges); err != nil {
		return fmt.Errorf("decode host DVE badges: %w", err)
	}
	h.replaceBadges(badges)
	return nil
}

func (h *HostRuntime) replaceBadges(badges []DVEBadge) {
	h.mu.Lock()
	previous := h.badges
	h.badges = make(map[string]DVEBadge, len(badges))
	for _, badge := range badges {
		if current, ok := previous[badge.NFTTokenID]; ok {
			badge.Active = current.Active
		} else {
			// Bridge badges are active by default; keeping the same behavior
			// avoids a browser-vs-host capability discrepancy.
			badge.Active = true
		}
		h.badges[badge.NFTTokenID] = badge
	}
	h.mu.Unlock()
	h.notifyBadgesChanged()
}

func (h *HostRuntime) activeBadgeState() (caps, ids []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := make(map[string]struct{})
	for id, badge := range h.badges {
		if !badge.Active {
			continue
		}
		ids = append(ids, id)
		for _, capability := range badge.Capabilities {
			set[capability] = struct{}{}
		}
	}
	for capability := range set {
		caps = append(caps, capability)
	}
	sort.Strings(caps)
	sort.Strings(ids)
	return caps, ids
}

func (h *HostRuntime) badgesSnapshot() []DVEBadge {
	h.mu.Lock()
	defer h.mu.Unlock()
	badges := make([]DVEBadge, 0, len(h.badges))
	for _, badge := range h.badges {
		badges = append(badges, badge)
	}
	sort.Slice(badges, func(i, j int) bool { return badges[i].NFTTokenID < badges[j].NFTTokenID })
	return badges
}

// setBadgeActive provides the same local capability control as the bridge's
// badge toggle. The changed capability set is promptly sent to the gateway.
func (h *HostRuntime) SetBadgeActive(tokenID string, active bool) error {
	h.mu.Lock()
	badge, ok := h.badges[tokenID]
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("host badge %q was not found", tokenID)
	}
	badge.Active = active
	h.badges[tokenID] = badge
	h.mu.Unlock()
	h.notifyBadgesChanged()
	go func() {
		if err := h.SyncRegistration(context.Background()); err != nil {
			h.status("Host badge update could not be synchronized: " + err.Error())
		}
	}()
	return nil
}

func (h *HostRuntime) notifyBadgesChanged() {
	if h.badgesChanged != nil {
		h.badgesChanged(h.badgesSnapshot())
	}
}

func (h *HostRuntime) register(ctx context.Context) error {
	caps, ids := h.activeBadgeState()
	payload := map[string]any{
		"wallet_address":  h.identity.WalletAddress,
		"tee_type":        "software",
		"extension_id":    h.identity.MachineID,
		"browser_version": runtime.GOOS + "/" + runtime.GOARCH,
		"capabilities":    caps,
		"badge_nft_ids":   ids,
		"is_remote":       false,
		"node_id":         h.identity.NodeID,
		"dve_uri":         h.identity.DVEURI,
	}
	return h.authorizedJSON(ctx, http.MethodPost, "/api/v1/dve/nodes", payload, nil, http.StatusOK, http.StatusCreated)
}

func (h *HostRuntime) SyncRegistration(ctx context.Context) error {
	caps, ids := h.activeBadgeState()
	payload := map[string]any{"node_id": h.identity.NodeID, "capabilities": caps, "badge_nft_ids": ids}
	return h.authorizedJSON(ctx, http.MethodPut, "/api/v1/dve/nodes/"+url.PathEscape(h.identity.NodeID)+"/status", payload, nil, http.StatusOK)
}

func (h *HostRuntime) heartbeat(ctx context.Context) error {
	caps, ids := h.activeBadgeState()
	payload := map[string]any{"node_id": h.identity.NodeID, "timestamp": time.Now().UnixMilli(), "capabilities": caps, "badge_nft_ids": ids}
	return h.authorizedJSON(ctx, http.MethodPut, "/api/v1/dve/nodes/"+url.PathEscape(h.identity.NodeID)+"/heartbeat", payload, nil, http.StatusOK)
}

func (h *HostRuntime) authorizedJSON(ctx context.Context, method, path string, payload, target any, allowed ...int) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(h.session.Gateway, "/")+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.session.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	for _, status := range allowed {
		if resp.StatusCode == status {
			if target != nil {
				return json.NewDecoder(io.LimitReader(resp.Body, maxHostRelayPayload)).Decode(target)
			}
			return nil
		}
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return fmt.Errorf("gateway returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
}

func (h *HostRuntime) issuePairing(ctx context.Context) (HostPairing, error) {
	var pairing HostPairing
	// The Controller already knows this target type and verifies its relay
	// envelope. Host operations are represented as an explicitly paired
	// supervisor session, with a stable host-shell label for addressing.
	payload := map[string]any{
		"session_id":   hostSessionLabel,
		"ttl_seconds":  hostPairingTTL,
		"one_time_use": true,
		"capabilities": []string{"supervisor.status", "supervisor.session.input", "supervisor.session.signal"},
	}
	if err := h.authorizedJSON(ctx, http.MethodPost, "/api/v1/cli-supervisor/pairings", payload, &pairing, http.StatusCreated); err != nil {
		return HostPairing{}, err
	}
	if pairing.Version != "1.0" || pairing.Type != "cli_supervisor_pairing" || strings.TrimSpace(pairing.PairingID) == "" || strings.TrimSpace(pairing.SessionID) == "" || strings.TrimSpace(pairing.ExpiresAt) == "" {
		return HostPairing{}, fmt.Errorf("gateway issued an incomplete host pairing payload")
	}
	return pairing, nil
}

func (h *HostRuntime) Pair(ctx context.Context) (HostPairing, error) {
	pairing, err := h.issuePairing(ctx)
	if err != nil {
		return HostPairing{}, err
	}
	process, err := startHostProcess()
	if err != nil {
		return HostPairing{}, err
	}
	u, err := url.Parse(strings.TrimRight(h.session.Gateway, "/") + "/ws/cli-supervisor/" + url.PathEscape(pairing.PairingID) + "/session")
	if err != nil {
		process.close()
		return HostPairing{}, err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else if u.Scheme == "http" {
		u.Scheme = "ws"
	}
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, u.String(), http.Header{"Authorization": {"Bearer " + h.session.Token}})
	if err != nil {
		process.close()
		return HostPairing{}, fmt.Errorf("connect paired host session: %w", err)
	}
	h.mu.Lock()
	if h.conn != nil {
		_ = h.conn.Close()
	}
	if h.process != nil {
		h.process.close()
	}
	h.conn, h.process, h.pairing, h.lastSeq, h.lease = conn, process, pairing, 0, 0
	h.mu.Unlock()
	go h.receiveRelay(conn)
	h.status("Host session paired. The Controller may address session host-shell; every input or interrupt requires desktop approval.")
	return pairing, nil
}

func (h *HostRuntime) receiveRelay(conn *websocket.Conn) {
	defer conn.Close()
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if len(raw) > maxHostRelayPayload {
			continue
		}
		var wire hostRelayWire
		if json.Unmarshal(raw, &wire) != nil {
			continue
		}
		if len(wire.Relay) > 0 {
			_ = json.Unmarshal(wire.Relay, &wire)
		}
		response := h.handleRelay(wire)
		encoded, err := json.Marshal(response)
		if err != nil {
			continue
		}
		h.mu.Lock()
		active := h.conn == conn
		h.mu.Unlock()
		if !active || conn.WriteMessage(websocket.TextMessage, encoded) != nil {
			return
		}
	}
}

func (h *HostRuntime) handleRelay(wire hostRelayWire) hostRelayResponse {
	response := hostRelayResponse{RequestID: wire.RequestID, Purpose: knirvsigning.PurposeRelayResponse}
	relay, payload, err := h.verifyRelay(wire)
	if err == nil && relay.TargetType != knirvsigning.RelayTargetCliSupervisor {
		err = fmt.Errorf("relay target is not cli_supervisor")
	}
	var result any
	if err == nil {
		result, err = h.dispatchRelay(relay, payload)
	}
	if err != nil {
		response.Error = err.Error()
		result = map[string]any{"ok": false, "error": err.Error()}
	}
	encoded, _ := json.Marshal(result)
	response.PayloadB64 = base64.StdEncoding.EncodeToString(encoded)
	if relay.RequestID != "" {
		response.Envelope, response.MessageEnvelope, response.Signature, response.PublicKey = signHostRelayResponse(relay, encoded)
	}
	return response
}

func (h *HostRuntime) verifyRelay(wire hostRelayWire) (knirvsigning.RelayEnvelope, []byte, error) {
	var zero knirvsigning.RelayEnvelope
	envelope, err := base64.StdEncoding.DecodeString(wire.SignedEnvelope)
	if err != nil {
		return zero, nil, fmt.Errorf("decode signed relay envelope: %w", err)
	}
	signature, err := base64.StdEncoding.DecodeString(wire.Signature)
	if err != nil {
		return zero, nil, fmt.Errorf("decode relay signature: %w", err)
	}
	publicKey, err := base64.StdEncoding.DecodeString(wire.PublicKey)
	if err != nil {
		return zero, nil, fmt.Errorf("decode relay public key: %w", err)
	}
	parsed, err := knirvsigning.ParseMessageEnvelope(envelope)
	if err != nil {
		return zero, nil, err
	}
	if err := knirvsigning.VerifyMessage(knirvsigning.SignedMessage{Envelope: envelope, Signature: signature, PublicKey: publicKey, Address: wire.Address}, knirvsigning.ControllerDomain, knirvsigning.PurposeRelayRequest, hostChainID(), parsed.Nonce, time.Now()); err != nil {
		return zero, nil, err
	}
	relay, err := knirvsigning.ParseRelayEnvelope(parsed.Payload)
	if err != nil {
		return zero, nil, err
	}
	payload, err := base64.StdEncoding.DecodeString(wire.PayloadB64)
	if err != nil || len(payload) > maxHostRelayPayload {
		return zero, nil, fmt.Errorf("invalid relay payload")
	}
	digest := sha256.Sum256(payload)
	if relay.PayloadDigest != "sha256:"+hex.EncodeToString(digest[:]) {
		return zero, nil, fmt.Errorf("relay payload digest mismatch")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if relay.TargetID != h.pairing.PairingID {
		return zero, nil, fmt.Errorf("relay target does not match paired host")
	}
	if h.lease != 0 && relay.LeaseEpoch != h.lease {
		return zero, nil, fmt.Errorf("relay lease epoch changed")
	}
	if relay.Sequence <= h.lastSeq {
		return zero, nil, fmt.Errorf("replayed relay sequence")
	}
	h.lease, h.lastSeq = relay.LeaseEpoch, relay.Sequence
	return relay, payload, nil
}

func (h *HostRuntime) dispatchRelay(relay knirvsigning.RelayEnvelope, payload []byte) (any, error) {
	switch relay.Capability {
	case "supervisor.status":
		return map[string]any{"ok": true, "message": "host supervisor status", "sessions": []map[string]any{{"id": hostSessionLabel, "label": hostSessionLabel, "tool": "host-shell"}}}, nil
	case "supervisor.session.input":
		var request struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
		}
		if err := json.Unmarshal(payload, &request); err != nil || request.SessionID != hostSessionLabel || strings.TrimSpace(request.Text) == "" {
			return nil, fmt.Errorf("host input requires session_id host-shell and non-empty text")
		}
		if err := h.allow.Permit(hostSessionLabel, relay.Capability); err != nil {
			return nil, fmt.Errorf("host action refused by allow-list: %w", err)
		}
		if !h.approve(context.Background(), relay.Capability, request.Text) {
			return nil, fmt.Errorf("local approval denied")
		}
		h.mu.Lock()
		process := h.process
		h.mu.Unlock()
		if process == nil {
			return nil, fmt.Errorf("host terminal is not connected")
		}
		output, err := process.write(request.Text)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "message": "input delivered", "output": TruncateHostOutput(output)}, nil
	case "supervisor.session.signal":
		var request struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(payload, &request); err != nil || request.SessionID != hostSessionLabel {
			return nil, fmt.Errorf("host signal requires session_id host-shell")
		}
		if err := h.allow.Permit(hostSessionLabel, relay.Capability); err != nil {
			return nil, fmt.Errorf("host action refused by allow-list: %w", err)
		}
		if !h.approve(context.Background(), relay.Capability, "interrupt host shell") {
			return nil, fmt.Errorf("local approval denied")
		}
		h.mu.Lock()
		process := h.process
		h.mu.Unlock()
		if process == nil {
			return nil, fmt.Errorf("host terminal is not connected")
		}
		if err := process.interrupt(); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "message": "interrupt delivered"}, nil
	default:
		return nil, fmt.Errorf("unsupported host capability %q", relay.Capability)
	}
}

func TruncateHostOutput(value string) string {
	const max = 16 * 1024
	if len(value) <= max {
		return value
	}
	return value[:max] + "\n[output truncated]"
}

func hostChainID() string {
	if value := strings.TrimSpace(os.Getenv("KNIRV_CHAIN_ID")); value != "" {
		return value
	}
	return "knirv-1"
}

func signHostRelayResponse(request knirvsigning.RelayEnvelope, result []byte) (envelope, messageEnvelope, signature, publicKey string) {
	key, err := loadHostResponseKey()
	if err != nil {
		return "", "", "", ""
	}
	digest := sha256.Sum256(result)
	responseRelay := request
	responseRelay.IssuedAtUnix = time.Now().Unix()
	responseRelay.ExpiresAtUnix = time.Now().Add(time.Minute).Unix()
	responseRelay.PayloadDigest = "sha256:" + hex.EncodeToString(digest[:])
	relayBytes, err := knirvsigning.MarshalRelayEnvelope(responseRelay)
	if err != nil {
		return "", "", "", ""
	}
	msg := knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        knirvsigning.ControllerDomain,
		Purpose:       knirvsigning.PurposeRelayResponse,
		ChainID:       hostChainID(),
		Nonce:         request.RequestID,
		IssuedAtUnix:  responseRelay.IssuedAtUnix,
		ExpiresAtUnix: responseRelay.ExpiresAtUnix,
		Payload:       relayBytes,
	}
	// Canonical KNIRVSDK signing (secp256k1, SignMessage), the same call the
	// CLI makes in proof_core.buildSignedResponse. The Controller verifies it
	// with knirvsigning.VerifyMessage / verifyCliResponse.ts.
	signed, err := knirvsigning.SignMessage(key, msg)
	if err != nil {
		return "", "", "", ""
	}
	return base64.StdEncoding.EncodeToString(relayBytes), base64.StdEncoding.EncodeToString(signed.Envelope), base64.StdEncoding.EncodeToString(signed.Signature), base64.StdEncoding.EncodeToString(signed.PublicKey)
}

// loadHostResponseKey returns the host's 32-byte secp256k1 relay-response
// scalar, creating it on first use with user-only permissions. It replaces the
// former ed25519 key (response-ed25519.key), so paired hosts must pair again.
func loadHostResponseKey() ([]byte, error) {
	path, err := hostStatePath("response-secp256k1.key")
	if err != nil {
		return nil, err
	}
	if encoded, err := os.ReadFile(path); err == nil {
		key, decodeErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encoded)))
		if decodeErr == nil && len(key) == 32 {
			return key, nil
		}
		return nil, fmt.Errorf("stored host response key is invalid")
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(key)+"\n"), 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

func (h *HostRuntime) Close() {
	h.stopped.Do(func() {
		close(h.stop)
		h.mu.Lock()
		if h.conn != nil {
			_ = h.conn.Close()
			h.conn = nil
		}
		if h.process != nil {
			h.process.close()
			h.process = nil
		}
		h.mu.Unlock()
		_ = h.authorizedJSON(context.Background(), http.MethodPut, "/api/v1/dve/nodes/"+url.PathEscape(h.identity.NodeID)+"/status", map[string]any{"node_id": h.identity.NodeID, "status": "inactive"}, nil, http.StatusOK)
	})
}
