package locator

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

// errorSignatureDomain versions the signature input. Changing it re-keys every
// ErrorNode ID, so it changes only together with a migration.
const errorSignatureDomain = "knirv.error-signature.v1"

// errorNodeIDDomain versions the ID derivation from the signature.
const errorNodeIDDomain = "knirv.error-node-id.v1"

// Normalisation for the error signature (DVE plan D5a.2). Each pattern strips
// one volatile part of an error message so that the same failure reported from
// two machines, times or checkouts gives the same signature. The rules are
// deliberately narrow: they never merge messages that differ in wording.
var (
	sigTimestampRe = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:?\d{2})?`)
	sigUUIDRe      = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	sigLongHexRe   = regexp.MustCompile(`(?i)\b[0-9a-f]{12,}\b`)
	// An absolute path starts a token: at the start of the text, after
	// whitespace, a quote, an opening bracket, '=', ':' or ','. A relative
	// path such as src/main.go is kept, because it is part of the message.
	sigPathRe  = regexp.MustCompile(`(^|[\s'"(\[=:,])(/|[A-Za-z]:[\\/])[^\s'"()\[\]]*`)
	sigSpaceRe = regexp.MustCompile(`\s+`)
)

// normalizeErrorText strips timestamps, UUIDs, long hex ids and absolute paths
// from an error description and collapses whitespace.
func normalizeErrorText(s string) string {
	s = sigTimestampRe.ReplaceAllString(s, "<time>")
	s = sigUUIDRe.ReplaceAllString(s, "<id>")
	s = sigLongHexRe.ReplaceAllString(s, "<id>")
	s = sigPathRe.ReplaceAllString(s, "${1}<path>")
	return sigSpaceRe.ReplaceAllString(strings.TrimSpace(s), " ")
}

// ErrorSignature returns the failure fingerprint of an error: sha256 over a
// domain tag, the trimmed error type and the normalised description, written
// as "sha256:<hex>". It reads no clock and no environment, so it is the same
// on every run and every machine for the same failure.
func ErrorSignature(errorType, description string) string {
	h := sha256.New()
	h.Write([]byte(errorSignatureDomain))
	h.Write([]byte{0})
	h.Write([]byte(strings.TrimSpace(errorType)))
	h.Write([]byte{0})
	h.Write([]byte(normalizeErrorText(description)))
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// errorNodeIDForSignature derives the ErrorNode ID from its signature. The ID
// is stable across runs: it depends on the signature alone.
func errorNodeIDForSignature(signature string) string {
	sum := sha256.Sum256([]byte(errorNodeIDDomain + "\x00" + signature))
	return hex.EncodeToString(sum[:])
}
