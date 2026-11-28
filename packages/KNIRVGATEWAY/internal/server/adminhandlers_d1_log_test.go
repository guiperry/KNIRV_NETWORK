package server

import (
	"fmt"
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestAdminD1LogRedactsCanaryIdentifiers(t *testing.T) {
	const canaryAccount = "canary-account-9f3c2a1b"
	const canaryDatabase = "canary-database-7d4e5c6a"

	core, logs := observer.New(zap.InfoLevel)
	logAdminD1Enabled(zap.New(core), canaryAccount, canaryDatabase)

	entries := logs.All()
	if len(entries) != 1 {
		t.Fatalf("log entries = %d, want 1", len(entries))
	}
	fields := entries[0].ContextMap()
	for _, canary := range []string{canaryAccount, canaryDatabase} {
		if strings.Contains(entries[0].Message, canary) {
			t.Fatalf("log message contains canary %q: %q", canary, entries[0].Message)
		}
		for key, value := range fields {
			if text, ok := value.(string); ok && strings.Contains(text, canary) {
				t.Fatalf("field %s contains canary %q: %q", key, canary, text)
			}
		}
	}
	if got, want := fmt.Sprint(fields["account_id"]), redactD1Identifier(canaryAccount); got != want {
		t.Fatalf("account_id = %q, want redacted %q", got, want)
	}
	if got, want := fmt.Sprint(fields["database_id"]), redactD1Identifier(canaryDatabase); got != want {
		t.Fatalf("database_id = %q, want redacted %q", got, want)
	}
	if !strings.HasPrefix(fmt.Sprint(fields["account_id"]), "sha256:") {
		t.Fatalf("account_id is not hashed: %q", fields["account_id"])
	}
}

func TestRedactD1IdentifierEmptyIsUnset(t *testing.T) {
	if got := redactD1Identifier("   "); got != "<unset>" {
		t.Fatalf("redactD1Identifier(empty) = %q, want <unset>", got)
	}
}
