package turnserver

import (
	"net"
	"testing"
	"time"

	"github.com/pion/turn/v2"
	"go.uber.org/zap"
)

// Synthetic fixtures only: no listeners are opened, the server is built as a struct.
const ephemeralTestSecret = "synthetic-turn-secret-for-tests"

func newAuthTestServer() *Server {
	return &Server{
		config: &TurnServerConfig{AuthSecret: ephemeralTestSecret, Realm: "test.realm"},
		logger: zap.NewNop(),
	}
}

func TestEphemeralCredentialAccepted(t *testing.T) {
	s := newAuthTestServer()
	username := EphemeralUsername(time.Now().Add(10*time.Minute), "abc123")
	password := EphemeralPassword(ephemeralTestSecret, username)

	key, ok := s.authHandler(username, "test.realm", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1})
	if !ok {
		t.Fatal("fresh ephemeral credential refused")
	}
	want := turn.GenerateAuthKey(username, "test.realm", password)
	if string(key) != string(want) {
		t.Fatal("server key does not match the minted credential")
	}
}

func TestEphemeralCredentialWrongPasswordHasWrongKey(t *testing.T) {
	s := newAuthTestServer()
	username := EphemeralUsername(time.Now().Add(10*time.Minute), "abc123")
	key, ok := s.authHandler(username, "test.realm", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1})
	if !ok {
		t.Fatal("expected ok for unexpired ephemeral username")
	}
	forged := turn.GenerateAuthKey(username, "test.realm", "not-the-derived-password")
	if string(key) == string(forged) {
		t.Fatal("forged password must not produce the server key")
	}
}

func TestExpiredEphemeralCredentialRefused(t *testing.T) {
	s := newAuthTestServer()
	username := EphemeralUsername(time.Now().Add(-time.Second), "old")
	if _, ok := s.authHandler(username, "test.realm", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}); ok {
		t.Fatal("expired ephemeral credential must be refused")
	}
}

func TestEphemeralPasswordDependsOnSecretAndUsername(t *testing.T) {
	u := EphemeralUsername(time.Unix(4102444800, 0), "x")
	a := EphemeralPassword(ephemeralTestSecret, u)
	if a == EphemeralPassword("other-secret", u) {
		t.Error("password must depend on the secret")
	}
	if a == EphemeralPassword(ephemeralTestSecret, EphemeralUsername(time.Unix(4102444800, 0), "y")) {
		t.Error("password must depend on the username")
	}
}

func TestEphemeralExpiryParsing(t *testing.T) {
	cases := map[string]bool{
		"1798761600:abc": true,
		"0:abc":          false,
		"-5:abc":         false,
		"nope:abc":       false,
		":abc":           false,
		"plainuser":      false,
	}
	for in, want := range cases {
		if _, ok := ephemeralExpiry(in); ok != want {
			t.Errorf("ephemeralExpiry(%q) ok=%v, want %v", in, ok, want)
		}
	}
}
