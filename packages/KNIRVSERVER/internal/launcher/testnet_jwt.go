package launcher

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
)

const testnetEphemeralJWTEnv = "KNIRV_TESTNET_EPHEMERAL_JWT"

// testnetJWTEnv returns JWT environment entries for a testnet backend. A configured
// secret must meet the normal launcher minimum. Operators can explicitly opt into a
// fresh in-memory secret for an ephemeral testnet; it is never logged or written.
func testnetJWTEnv(envSecret, securitySecret, authSecret, ephemeralOptIn string) ([]string, error) {
	secret, err := resolveLauncherJWTSecret(envSecret, securitySecret)
	if err != nil && strings.TrimSpace(securitySecret) == "" {
		secret, err = resolveLauncherJWTSecret(envSecret, authSecret)
	}
	if err != nil {
		if ephemeralOptIn != "1" {
			return nil, errors.New("testnet JWT secret is required: set KNIRV_JWT_SECRET (or security.jwt_secret/auth.jwt_secret) to at least 32 bytes, or set KNIRV_TESTNET_EPHEMERAL_JWT=1 for an in-memory ephemeral secret")
		}
		b := make([]byte, launcherJWTMinSecretBytes)
		if _, err := rand.Read(b); err != nil {
			return nil, errors.New("could not generate ephemeral testnet JWT secret")
		}
		secret = base64.RawStdEncoding.EncodeToString(b)
	}
	return []string{"KNIRV_SECURITY_JWT_SECRET=" + secret, "KNIRV_JWT_SECRET=" + secret}, nil
}
