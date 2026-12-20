package models

import (
	"strings"
	"testing"
)

// The bin/ tree is embedded with `all:bin`, so the placeholder and any built
// daemon must both be visible through embeddedFS after the leaf move. A move
// that drops the embed or renames bin/ would break the client build silently.
func TestEmbeddedFSExposesBinDirectory(t *testing.T) {
	entries, err := embeddedFS.ReadDir("bin")
	if err != nil {
		t.Fatalf("embeddedFS has no bin directory: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("embeddedFS bin directory is empty; the .keep placeholder or built daemon is missing")
	}
}

// Failure path: when the daemon is not embedded, loadEmbeddedBinary must return
// an error that tells the operator how to build it. A move that changes the
// embed path would turn this into an empty-bytes success.
func TestLoadEmbeddedBinaryFailureNamesBuildTarget(t *testing.T) {
	data, err := loadEmbeddedBinary()
	if err != nil {
		if !strings.Contains(err.Error(), "make client-models") {
			t.Fatalf("missing-daemon error does not name the build target: %v", err)
		}
		return
	}
	if len(data) == 0 {
		t.Fatal("loadEmbeddedBinary returned success with zero bytes")
	}
}
