package turnserver

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"strconv"
	"strings"
	"time"
)

// Time-limited TURN credentials (owner Q373). A credential is derived from the
// gateway's TURN shared secret and is only usable until its expiry:
//
//	username   = "<unix expiry seconds>:<id>"
//	password   = base64(HMAC-SHA1(secret, username))
//
// The TURN long-term key is then turn.GenerateAuthKey(username, realm, password),
// the same derivation the server already uses. The shared secret never leaves
// the gateway: only the derived password reaches a client, and it dies at expiry.

// EphemeralUsername builds the TURN username for a credential that expires at
// expiry. id is an opaque caller-chosen identifier and must not contain ':'.
func EphemeralUsername(expiry time.Time, id string) string {
	return strconv.FormatInt(expiry.Unix(), 10) + ":" + id
}

// EphemeralPassword derives the password for username from the shared secret.
func EphemeralPassword(secret, username string) string {
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write([]byte(username))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// ephemeralExpiry parses the expiry out of a username built by EphemeralUsername.
// It reports false when the username does not have that shape.
func ephemeralExpiry(username string) (time.Time, bool) {
	head, _, found := strings.Cut(username, ":")
	if !found || head == "" {
		return time.Time{}, false
	}
	sec, err := strconv.ParseInt(head, 10, 64)
	if err != nil || sec <= 0 {
		return time.Time{}, false
	}
	return time.Unix(sec, 0), true
}
