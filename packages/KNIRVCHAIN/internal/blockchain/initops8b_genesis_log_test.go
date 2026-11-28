package blockchain

import (
	"bytes"
	"encoding/hex"
	"log"
	"testing"

	"KNIRVCHAIN/internal/database"
)

func TestInitOps8bGenesisHashConstant(t *testing.T) {
	if trueGenesisBlock == nil {
		t.Fatal("trueGenesisBlock is nil")
	}
	if trueGenesisBlock.Timestamp != 1678886400 {
		t.Fatalf("genesis timestamp changed: got %d", trueGenesisBlock.Timestamp)
	}
	want := "66f8e4b2b7d880d4dd40c5ace1554e6ddadbe000d45511db9623011f6a4d13e1"
	got := hex.EncodeToString(trueGenesisBlock.BlockHash)
	if got != want {
		t.Fatalf("genesis BlockHash changed: got %s want %s", got, want)
	}
}

func TestInitOps8bGenesisLogOnlyOnCreation(t *testing.T) {
	dbPath := t.TempDir() + "/chaindb"
	db, err := database.NewLevelDB(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	if _, err := CreateNewBlockchain(trueGenesisBlock, "initops8b-genesis-log", "miner", db); err != nil {
		t.Fatalf("create chain: %v", err)
	}
	created := buf.String()
	if n := bytes.Count([]byte(created), []byte("Initialized deterministic Genesis Block")); n != 1 {
		t.Fatalf("creation log count = %d, want 1; output: %s", n, created)
	}

	buf.Reset()
	if err := db.Client.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	db, err = database.NewLevelDB(dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer db.Client.Close()

	if _, err := CreateNewBlockchain(trueGenesisBlock, "initops8b-genesis-log", "miner", db); err != nil {
		t.Fatalf("load chain: %v", err)
	}
	loaded := buf.String()
	if n := bytes.Count([]byte(loaded), []byte("Initialized deterministic Genesis Block")); n != 0 {
		t.Fatalf("genesis log printed on load %d times, want 0; output: %s", n, loaded)
	}
	if !bytes.Contains([]byte(loaded), []byte("Successfully loaded existing blockchain")) {
		t.Fatalf("existing chain was not loaded; output: %s", loaded)
	}
}
