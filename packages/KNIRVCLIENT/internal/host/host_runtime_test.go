package host

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"knirv-installer/internal/hostallowlist"
)

func TestHostBadgeStateUsesEnabledBadgesOnly(t *testing.T) {
	host := &HostRuntime{badges: map[string]DVEBadge{
		"disabled": {NFTTokenID: "disabled", Active: false, Capabilities: []string{"hidden"}},
		"first":    {NFTTokenID: "first", Active: true, Capabilities: []string{"shell.read", "shell.write"}},
		"second":   {NFTTokenID: "second", Active: true, Capabilities: []string{"shell.write", "host.status"}},
	}}
	caps, ids := host.activeBadgeState()
	if got, want := strings.Join(caps, ","), "host.status,shell.read,shell.write"; got != want {
		t.Fatalf("capabilities = %q, want %q", got, want)
	}
	if got, want := strings.Join(ids, ","), "first,second"; got != want {
		t.Fatalf("badge IDs = %q, want %q", got, want)
	}
}

func TestRefreshHostBadgesTreatsMissingOptionalIndexAsEmpty(t *testing.T) {
	host := &HostRuntime{
		client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header)}, nil
		})},
		identity:      hostDVEIdentity{WalletAddress: "wallet"},
		session:       ControllerSession{Gateway: "https://controller.example", Token: "token"},
		badges:        map[string]DVEBadge{"old": {NFTTokenID: "old", Active: true}},
		badgesChanged: func([]DVEBadge) {},
	}
	if err := host.RefreshBadges(context.Background()); err != nil {
		t.Fatalf("refreshBadges() error = %v", err)
	}
	if badges := host.badgesSnapshot(); len(badges) != 0 {
		t.Fatalf("badges after optional-index 404 = %#v, want empty", badges)
	}
}

func TestHostInputRequiresLocalApproval(t *testing.T) {
	host := &HostRuntime{allow: testAllowAll(t), approve: func(context.Context, string, string) bool { return false }}
	result, err := host.dispatchRelay(
		knirvsigning.RelayEnvelope{Capability: "supervisor.session.input"},
		[]byte(`{"session_id":"host-shell","text":"echo no"}`),
	)
	if err == nil || !strings.Contains(err.Error(), "approval denied") {
		t.Fatalf("dispatchRelay() error = %v, want local approval denial", err)
	}
	if result != nil {
		t.Fatalf("dispatchRelay() result = %#v, want nil", result)
	}
}

func TestHostPairingPreservesTheControllerScannerPayload(t *testing.T) {
	pairing := HostPairing{
		Version:       "1.0",
		Type:          "cli_supervisor_pairing",
		PairingID:     "pairing-1",
		SessionID:     hostSessionLabel,
		EnvironmentID: "default",
		UserID:        "user-1",
		DeviceID:      "cli",
		ExpiresAt:     time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
		Capabilities:  []string{"supervisor.status"},
	}
	payload, err := json.Marshal(pairing)
	if err != nil {
		t.Fatal(err)
	}
	var scanned map[string]any
	if err := json.Unmarshal(payload, &scanned); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"version", "type", "pairing_id", "session_id", "expires_at"} {
		if scanned[key] == "" || scanned[key] == nil {
			t.Fatalf("Controller scanner payload omitted %q: %s", key, payload)
		}
	}
}

func TestHostRelayResponsesAreSignedAndBoundToRequest(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	payload := []byte(`{"ok":true}`)
	digest := sha256.Sum256(payload)
	now := time.Now().Unix()
	request := knirvsigning.RelayEnvelope{
		SchemaVersion: knirvsigning.RelayEnvelopeSchemaVersion,
		RequestID:     "request-1",
		UserSubject:   "user-1",
		DeviceID:      "device-1",
		TargetType:    knirvsigning.RelayTargetCliSupervisor,
		TargetID:      "pairing-1",
		Capability:    "supervisor.status",
		Sequence:      1,
		LeaseEpoch:    1,
		IssuedAtUnix:  now,
		ExpiresAtUnix: now + 30,
		PayloadDigest: "sha256:" + hex.EncodeToString(digest[:]),
	}
	_, messageEnvelope, signature, publicKey := signHostRelayResponse(request, payload)
	if messageEnvelope == "" || signature == "" || publicKey == "" {
		t.Fatal("signHostRelayResponse() returned an incomplete signature")
	}
	message, err := base64.StdEncoding.DecodeString(messageEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := knirvsigning.ParseMessageEnvelope(message)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Domain != knirvsigning.ControllerDomain || parsed.Purpose != knirvsigning.PurposeRelayResponse || parsed.Nonce != request.RequestID {
		t.Fatalf("unexpected response envelope: %+v", parsed)
	}
	pub, err := base64.StdEncoding.DecodeString(publicKey)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		t.Fatal(err)
	}
	if err := knirvsigning.VerifyMessage(knirvsigning.SignedMessage{Envelope: message, Signature: sig, PublicKey: pub}, knirvsigning.ControllerDomain, knirvsigning.PurposeRelayResponse, hostChainID(), request.RequestID, time.Now()); err != nil {
		t.Fatalf("host response signature did not verify: %v", err)
	}
	responseRelay, err := knirvsigning.ParseRelayEnvelope(parsed.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if responseRelay.RequestID != request.RequestID || responseRelay.PayloadDigest != "sha256:"+hex.EncodeToString(digest[:]) {
		t.Fatalf("response relay was not bound to its request/result: %+v", responseRelay)
	}
}

func testAllowAll(t *testing.T) *hostallowlist.Policy {
	t.Helper()
	p, err := hostallowlist.Parse([]byte(`{"version":1,"rules":[{"app":"host-shell","actions":["supervisor.session.input","supervisor.session.signal"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHostAllowListFailClosed(t *testing.T) {
	// Unlisted (nil, deny-all, and partially listed) policies refuse BEFORE approval.
	partial, err := hostallowlist.Parse([]byte(`{"version":1,"rules":[{"app":"host-shell","actions":["supervisor.session.signal"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, policy := range map[string]*hostallowlist.Policy{"nil": nil, "deny": hostallowlist.Deny(), "partial": partial} {
		approved := false
		host := &HostRuntime{allow: policy, approve: func(context.Context, string, string) bool { approved = true; return true }}
		result, err := host.dispatchRelay(
			knirvsigning.RelayEnvelope{Capability: "supervisor.session.input"},
			[]byte(`{"session_id":"host-shell","text":"echo no"}`),
		)
		if err == nil || !strings.Contains(err.Error(), "allow-list") || strings.Contains(err.Error(), "local approval denied") {
			t.Fatalf("%s: error = %v, want an allow-list refusal", name, err)
		}
		if result != nil || approved {
			t.Fatalf("%s: result=%#v approved=%v, want nil and approve never called", name, result, approved)
		}
	}
}

func TestHostAllowListPermitsListedThenApproves(t *testing.T) {
	var gotCap, gotText string
	host := &HostRuntime{allow: testAllowAll(t), approve: func(_ context.Context, c, text string) bool { gotCap, gotText = c, text; return false }}
	_, err := host.dispatchRelay(
		knirvsigning.RelayEnvelope{Capability: "supervisor.session.input"},
		[]byte(`{"session_id":"host-shell","text":"echo yes"}`),
	)
	if err == nil || !strings.Contains(err.Error(), "local approval denied") {
		t.Fatalf("listed action must reach approval and be refused by it, got %v", err)
	}
	if gotCap != "supervisor.session.input" || gotText != "echo yes" {
		t.Fatalf("approve saw %q %q", gotCap, gotText)
	}
	// A listed signal reaches approval too; approval false still refuses.
	_, err = host.dispatchRelay(
		knirvsigning.RelayEnvelope{Capability: "supervisor.session.signal"},
		[]byte(`{"session_id":"host-shell"}`),
	)
	if err == nil || !strings.Contains(err.Error(), "local approval denied") {
		t.Fatalf("listed signal must reach approval, got %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}
