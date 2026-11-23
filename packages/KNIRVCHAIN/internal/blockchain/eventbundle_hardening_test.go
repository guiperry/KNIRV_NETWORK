package blockchain

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"

	"KNIRVCHAIN/internal/database"
	"KNIRVCHAIN/internal/utils"
)

// Test helpers for the event-bundle hardening. Burn and refund are replaced by
// seams, so no test reaches a Transaction Chain. Stores are t.TempDir LevelDBs
// (newBadgeCredentialServer) and nothing reads a real .env, key or secret.

func hardeningBundle(eventID string) EventBundleNFT {
	return EventBundleNFT{
		SchemaVersion: eventBundleMintSchema,
		EventID:       eventID,
		SessionID:     "sess-1",
		ProjectID:     "proj-1",
		EventKind:     "decision",
		Skills:        []eventBundleResourceRef{{ID: "skill-1"}},
		MinterAddress: "knirv1minter",
		CreatedAt:     time.Unix(1700000000, 0).UTC(),
	}
}

func hardeningMintBody(eventID, minter string) map[string]any {
	return map[string]any{
		"schema_version": eventBundleMintSchema, "event_id": eventID, "session_id": "sess-1",
		"project_id": "proj-1", "event_kind": "decision", "minter_address": minter,
		"skills": []map[string]string{{"id": "skill-1"}},
	}
}

// hardeningEnvelopeTx builds the transaction the handler would submit for a
// bundle, optionally typed as an event bundle mint, from the given sender.
func hardeningEnvelopeTx(t *testing.T, from string, value uint64, bundle EventBundleNFT, typed bool) *Transaction {
	t.Helper()
	hash, err := bundleHash(bundle)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(struct {
		SchemaVersion string         `json:"schema_version"`
		Bundle        EventBundleNFT `json:"bundle"`
	}{SchemaVersion: eventBundleMintSchema, Bundle: bundle})
	if err != nil {
		t.Fatal(err)
	}
	tx := NewTransaction(from, hash, value, data)
	if typed {
		tx.Type = TransactionTypeEventBundleMint
	}
	return tx
}

func hardeningMintTx(t *testing.T, bundle EventBundleNFT) *Transaction {
	t.Helper()
	return hardeningEnvelopeTx(t, utils.BLOCKCHAIN_ADDRESS, 0, bundle, true)
}

func hardeningBlock(txs ...*Transaction) *Block {
	block := &Block{}
	for _, tx := range txs {
		block.Transactions = append(block.Transactions, tx)
	}
	return block
}

// hardeningSeams swaps the burn and refund seams for the test and restores
// the production functions afterwards. A nil function keeps the production one.
func hardeningSeams(t *testing.T, burn, refund func(string, uint64) error) {
	t.Helper()
	origBurn, origRefund := burnForBundleMint, refundBundleMintBurn
	if burn != nil {
		burnForBundleMint = burn
	}
	if refund != nil {
		refundBundleMintBurn = refund
	}
	t.Cleanup(func() {
		burnForBundleMint = origBurn
		refundBundleMintBurn = origRefund
	})
}

// ---- Block validator (validateEventBundleMintsInBlock) ----

func TestEventBundleBlockValidatorAcceptsNormalMint(t *testing.T) {
	bc := &BlockchainStruct{}
	block := hardeningBlock(hardeningMintTx(t, hardeningBundle("evt-ok")))
	if err := bc.validateEventBundleMintsInBlock(block); err != nil {
		t.Fatalf("normal typed mint must pass: %v", err)
	}
}

func TestEventBundleBlockValidatorRejectsMalformedTypedMint(t *testing.T) {
	bc := &BlockchainStruct{}
	tx := hardeningMintTx(t, hardeningBundle("evt-bad"))
	tx.Data = []byte(`{"schema_version":"knirv.event-bundle.v1","bundle":`)
	if err := bc.validateEventBundleMintsInBlock(hardeningBlock(tx)); err == nil {
		t.Fatal("a typed mint whose data does not decode must reject the block")
	}
}

func TestEventBundleBlockValidatorRejectsUntypedEnvelope(t *testing.T) {
	bc := &BlockchainStruct{}
	tx := hardeningEnvelopeTx(t, utils.BLOCKCHAIN_ADDRESS, 0, hardeningBundle("evt-untyped"), false)
	if err := bc.validateEventBundleMintsInBlock(hardeningBlock(tx)); err == nil {
		t.Fatal("a mint envelope on a non-mint transaction must reject the block")
	}
}

func TestEventBundleBlockValidatorRejectsWrongShape(t *testing.T) {
	bc := &BlockchainStruct{}
	bundle := hardeningBundle("evt-shape")
	wrongFrom := hardeningEnvelopeTx(t, "knirv1minter", 0, bundle, true)
	if err := bc.validateEventBundleMintsInBlock(hardeningBlock(wrongFrom)); err == nil {
		t.Fatal("a mint not sent from BLOCKCHAIN_ADDRESS must reject the block")
	}
	nonZero := hardeningEnvelopeTx(t, utils.BLOCKCHAIN_ADDRESS, 5, bundle, true)
	if err := bc.validateEventBundleMintsInBlock(hardeningBlock(nonZero)); err == nil {
		t.Fatal("a mint with a non-zero value must reject the block")
	}
}

func TestEventBundleBlockValidatorRejectsInvalidFields(t *testing.T) {
	bc := &BlockchainStruct{}
	bundle := hardeningBundle("evt-fields")
	bundle.Skills = nil // no resource and no context: the request-path rule, now applied to blocks
	if err := bc.validateEventBundleMintsInBlock(hardeningBlock(hardeningMintTx(t, bundle))); err == nil {
		t.Fatal("a block bundle failing request-path field validation must reject the block")
	}
}

func TestEventBundleBlockValidatorRejectsReplayInEarlierBlock(t *testing.T) {
	bundle := hardeningBundle("evt-replay")
	bc := &BlockchainStruct{}
	bc.Blocks = append(bc.Blocks, hardeningBlock(hardeningMintTx(t, bundle)))
	// Identical hash: the old check only rejected a different hash.
	if err := bc.validateEventBundleMintsInBlock(hardeningBlock(hardeningMintTx(t, bundle))); err == nil {
		t.Fatal("an identical re-mint of an event minted in an earlier block must be rejected")
	}
}

func TestEventBundleBlockValidatorRejectsDifferentHashDuplicateInEarlierBlock(t *testing.T) {
	bc := &BlockchainStruct{}
	bc.Blocks = append(bc.Blocks, hardeningBlock(hardeningMintTx(t, hardeningBundle("evt-dup"))))
	other := hardeningBundle("evt-dup")
	other.SessionID = "sess-2"
	if err := bc.validateEventBundleMintsInBlock(hardeningBlock(hardeningMintTx(t, other))); err == nil {
		t.Fatal("a different bundle for an event already minted in an earlier block must be rejected")
	}
}

func TestEventBundleBlockValidatorRejectsSameBlockDuplicate(t *testing.T) {
	bc := &BlockchainStruct{}
	block := hardeningBlock(
		hardeningMintTx(t, hardeningBundle("evt-same")),
		hardeningMintTx(t, hardeningBundle("evt-same")),
	)
	if err := bc.validateEventBundleMintsInBlock(block); err == nil {
		t.Fatal("two mints of one event_id in one block must be rejected")
	}
}

// ---- Handler: claim, burn, refund ----

func TestEventBundleMintBurnFailureReleasesClaimAndRetrySucceeds(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	bcs := newBadgeCredentialServer(t)
	burns := 0
	hardeningSeams(t, func(string, uint64) error {
		burns++
		if burns == 1 {
			return errors.New("insufficient funds at tx chain 10.0.0.5")
		}
		return nil
	}, nil)
	h := http.HandlerFunc(bcs.handleEventBundleMint)

	rec := post(t, h, "/api/v1/event-bundles/mint", "secret", hardeningMintBody("evt-retry", "knirv1minter"))
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("burn failure: status %d, want 402", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "tx chain") || strings.Contains(rec.Body.String(), "insufficient") {
		t.Fatalf("internal burn error text leaked to the client: %q", rec.Body.String())
	}
	if _, exists, _ := bcs.eventBundleRecordByEventID("evt-retry"); exists {
		t.Fatal("a failed burn must release the claim")
	}

	rec = post(t, h, "/api/v1/event-bundles/mint", "secret", hardeningMintBody("evt-retry", "knirv1minter"))
	if rec.Code/100 != 2 {
		t.Fatalf("retry after released claim: status %d %s", rec.Code, rec.Body.String())
	}
	if burns != 2 {
		t.Fatalf("expected two burn attempts (failed, then retried), got %d", burns)
	}
}

func TestEventBundleMintStoreFailureBeforeBurnBurnsNothing(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	bcs := newBadgeCredentialServer(t)
	burns := 0
	hardeningSeams(t, func(string, uint64) error { burns++; return nil }, nil)
	// A closed store fails the lookup and the claim write alike. Either way the
	// request must fail before any burn. The claim-write branch shares this
	// failure mode and is not isolated by a separate seam.
	if err := bcs.db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	rec := post(t, http.HandlerFunc(bcs.handleEventBundleMint), "/api/v1/event-bundles/mint", "secret", hardeningMintBody("evt-nostore", "knirv1minter"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("store failure: status %d, want 500", rec.Code)
	}
	if burns != 0 {
		t.Fatalf("store failure before burn must burn nothing, burns=%d", burns)
	}
}

func TestEventBundleMintFailureAfterBurnRefundsExactlyOnce(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	bcs := newBadgeCredentialServer(t)
	refunds := 0
	hardeningSeams(t, func(string, uint64) error {
		// The burn succeeds, then the store fails before the minted record
		// can be written: a failure after a successful burn.
		return bcs.db.Close()
	}, func(string, uint64) error {
		refunds++
		return nil
	})
	rec := post(t, http.HandlerFunc(bcs.handleEventBundleMint), "/api/v1/event-bundles/mint", "secret", hardeningMintBody("evt-after", "knirv1minter"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("failure after burn: status %d, want 500", rec.Code)
	}
	if refunds != 1 {
		t.Fatalf("failure after burn must call refund exactly once, got %d", refunds)
	}
	if strings.Contains(rec.Body.String(), "closed") {
		t.Fatalf("internal error text leaked: %q", rec.Body.String())
	}
}

func TestEventBundleRefundUnavailableRecordsRefundDueAndBlocksReburn(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	bcs := newBadgeCredentialServer(t)
	burns := 0
	hardeningSeams(t, func(string, uint64) error { burns++; return nil }, nil) // production refund seam

	claim := &eventBundleRecord{
		EventID: "evt-due", ProjectID: "proj-1", SessionID: "sess-1",
		BundleHash: "sha256:" + strings.Repeat("ab", 32), Status: eventBundleStatusPending,
		Bundle: hardeningBundle("evt-due"),
	}
	if err := bcs.persistEventBundleRecord(claim); err != nil {
		t.Fatal(err)
	}
	bcs.refundFailedBundleMint("evt-due", "knirv1minter", 10, claim)

	stored, exists, err := bcs.eventBundleRecordByEventID("evt-due")
	if err != nil || !exists || stored.Status != eventBundleStatusRefundDue {
		t.Fatalf("refund not possible must persist refund_due, got exists=%v status=%+v err=%v", exists, stored, err)
	}
	rec := post(t, http.HandlerFunc(bcs.handleEventBundleMint), "/api/v1/event-bundles/mint", "secret", hardeningMintBody("evt-due", "knirv1minter"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("refund_due event must not be re-minted: status %d, want 409", rec.Code)
	}
	if burns != 0 {
		t.Fatalf("refund_due event must not be burned again, burns=%d", burns)
	}
}

func TestEventBundleStalePendingClaimReclaimedBySameMinterOnly(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	bcs := newBadgeCredentialServer(t)
	burns := 0
	hardeningSeams(t, func(string, uint64) error { burns++; return nil }, nil)
	stale := &eventBundleRecord{
		EventID: "evt-stale", ProjectID: "proj-1", SessionID: "sess-1",
		BundleHash: "sha256:" + strings.Repeat("cd", 32), Status: eventBundleStatusPending,
		Bundle: hardeningBundle("evt-stale"),
	}
	if err := bcs.persistEventBundleRecord(stale); err != nil {
		t.Fatal(err)
	}
	h := http.HandlerFunc(bcs.handleEventBundleMint)

	rec := post(t, h, "/api/v1/event-bundles/mint", "secret", hardeningMintBody("evt-stale", "knirv1other"))
	if rec.Code != http.StatusConflict || burns != 0 {
		t.Fatalf("another minter must not take a pending claim: status %d burns %d", rec.Code, burns)
	}
	rec = post(t, h, "/api/v1/event-bundles/mint", "secret", hardeningMintBody("evt-stale", "knirv1minter"))
	if rec.Code/100 != 2 || burns != 1 {
		t.Fatalf("same minter must re-claim a stale pending claim: status %d burns %d", rec.Code, burns)
	}
}

// ---- Receipts and the batch write ----

func TestEventBundlePendingReceiptIsNotFinal(t *testing.T) {
	bcs := newBadgeCredentialServer(t)
	record := &eventBundleRecord{
		EventID: "evt-pending", BundleHash: "sha256:" + strings.Repeat("ef", 32),
		TransactionID: "tx-pending", Status: eventBundleStatusPending, Bundle: hardeningBundle("evt-pending"),
	}
	// Put the pending transaction into a block: a status-blind block scan would
	// now find it and report Final, so this test kills a pending-Final mutant.
	bcs.BlockchainPtr.Blocks = append(bcs.BlockchainPtr.Blocks, &Block{
		Timestamp:    1700000000,
		BlockHash:    []byte{0x01},
		Transactions: []*Transaction{{TransactionHash: "tx-pending"}},
	})
	rec := httptest.NewRecorder()
	bcs.writeEventBundleReceipt(rec, record)
	var receipt eventBundleReceipt
	if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Final || rec.Code != http.StatusAccepted {
		t.Fatalf("pending receipt must not claim Final: status %d receipt %+v", rec.Code, receipt)
	}
}

func TestEventBundleBatchWriteIsAllOrNothing(t *testing.T) {
	bcs := newBadgeCredentialServer(t)
	record := &eventBundleRecord{
		EventID: "evt-batch", BundleHash: "sha256:" + strings.Repeat("01", 32),
		Status: eventBundleStatusPending, Bundle: hardeningBundle("evt-batch"),
	}
	if err := bcs.persistEventBundleRecord(record); err != nil {
		t.Fatal(err)
	}
	eventKey := eventBundleEventKeyPrefix + "evt-batch"
	hashKey := eventBundleKeyPrefix + strings.Repeat("01", 32)
	if _, err := bcs.db.GetBytes(eventKey); err != nil {
		t.Fatalf("event key missing after batch write: %v", err)
	}
	if _, err := bcs.db.GetBytes(hashKey); err != nil {
		t.Fatalf("hash key missing after batch write: %v", err)
	}
	if err := bcs.releaseEventBundleClaim(record); err != nil {
		t.Fatal(err)
	}
	if _, err := bcs.db.GetBytes(eventKey); err == nil {
		t.Fatal("release must delete the event key")
	}
	if _, err := bcs.db.GetBytes(hashKey); err == nil {
		t.Fatal("release must delete the hash key")
	}

	// A failed batch leaves neither key: reopen the store and look.
	path := bcs.db.Path()
	if err := bcs.db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := bcs.persistEventBundleRecord(record); err == nil {
		t.Fatal("write on a closed store must fail")
	}
	reopened, err := database.NewLevelDB(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	if _, err := reopened.GetBytes(eventKey); err == nil {
		t.Fatal("failed batch left the event key behind")
	}
	if _, err := reopened.GetBytes(hashKey); err == nil {
		t.Fatal("failed batch left the hash key behind")
	}
}

// Source-shape guard (mutant m6): the two-PutBytes persist must not come back.
func TestEventBundlePersistUsesNoSeparatePutBytes(t *testing.T) {
	src, err := os.ReadFile("eventbundle.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "bcs.db.PutBytes(") {
		t.Fatal("event bundle records must be written with WriteBytesBatch, not separate PutBytes calls")
	}
}

// A claim-write failure with a successful lookup. The store is a real LevelDB
// reopened read-only: reads succeed, every write returns "read-only mode". The
// claim is the first write, so the request must fail with 500 and the burn
// seam must not run. Nothing is left behind.
func TestEventBundleMintClaimWriteFailureBurnsNothing(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	path := filepath.Join(t.TempDir(), "chain.db")
	created, err := database.NewLevelDB(path)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	if err := created.Close(); err != nil {
		t.Fatalf("close created store: %v", err)
	}
	ro, err := leveldb.OpenFile(path, &opt.Options{ReadOnly: true})
	if err != nil {
		t.Fatalf("open read-only store: %v", err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	bcs := &BlockchainServer{db: &database.LevelDB{Client: ro}, testMode: true, BlockchainPtr: &BlockchainStruct{}}
	burns := 0
	hardeningSeams(t, func(string, uint64) error { burns++; return nil }, nil)

	rec := post(t, http.HandlerFunc(bcs.handleEventBundleMint), "/api/v1/event-bundles/mint", "secret", hardeningMintBody("evt-claim", "knirv1minter"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("claim write failure: status %d, want 500", rec.Code)
	}
	// Both 500 paths leave no record and burn nothing, so the status alone
	// cannot tell them apart. The lookup-failure path answers "event bundle
	// lookup failed"; this test must reach the claim write, which answers
	// "event bundle mint is unavailable". Asserting that body proves the lookup
	// succeeded first.
	if got := strings.TrimSpace(rec.Body.String()); got != "event bundle mint is unavailable" {
		t.Fatalf("claim write failure must answer the claim-path body, got %q (lookup path would be %q)", got, "event bundle lookup failed")
	}
	if burns != 0 {
		t.Fatalf("claim write failure must burn nothing, burns=%d", burns)
	}
	if _, exists, _ := bcs.eventBundleRecordByEventID("evt-claim"); exists {
		t.Fatal("a failed claim write must leave no record")
	}
}
