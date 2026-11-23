package blockchain

import (
	"errors"
	"testing"

	"KNIRVCHAIN/internal/utils"
)

// F1 (forged block authority). Today any PoW-valid block that carries one
// protocol_mining_reward and no proposer signature is accepted by AddBlock,
// whatever address the reward names. This test DOCUMENTS that behaviour. It
// runs on a synthetic in-process chain: no node, no network.
//
// Assertion flip required in Stage B (S3, gate in verifyBlockContext):
//   - Today: err := bc.AddBlock(forged) must be nil and len(bc.Blocks) == 2.
//   - After S3, with the test-only activation override set to height 1 (the
//     gate is off at every real height today, see proposerAuthEnforcedAt):
//     err must be non-nil, errors.Is(err, ErrProposerPubKeyInvalid) must hold, and
//     len(bc.Blocks) must stay 1.
//
// The test keeps its name until that flip lands.
func TestF1_UnsignedForgedBlockIsAcceptedUntilStageB(t *testing.T) {
	const attacker = "knirv1attacker"

	bc := createTestBlockchain(t)
	if len(bc.Blocks) != 1 {
		t.Fatalf("test setup: want genesis only, got %d blocks", len(bc.Blocks))
	}
	tipBefore := bc.Blocks[0]

	// A forged block at tip+1: reward-only, paid to the attacker, PoW-valid
	// (MineBlock at difficulty 1), and carrying no proposer key or signature.
	forged := NewBlock(tipBefore.Hash(), 0, 1)
	forged.ProposerAddress = attacker
	reward := NewTransaction(utils.BLOCKCHAIN_ADDRESS, attacker, utils.MINING_REWARD, nil)
	reward.Type = "protocol_mining_reward"
	forged.Transactions = []*Transaction{reward}
	forged.MineBlock()

	if !forged.VerifyBlock() {
		t.Fatal("test setup: forged block is not PoW-valid, so F1 is not what is being tested")
	}
	if forged.ProposerPubKey != nil || forged.ProposerSig != nil {
		t.Fatal("test setup: forged block must carry no proposer signature")
	}
	// The StageB1 helper already rejects this block (no proposer key, so the
	// pubkey check fails first). Consensus does not call it yet, which is the
	// F1 gap.
	if err := verifyProposerSignature(forged); !errors.Is(err, ErrProposerPubKeyInvalid) {
		t.Fatalf("verifyProposerSignature(forged): got %v, want ErrProposerPubKeyInvalid", err)
	}

	// CURRENT behaviour (F1): accepted.
	if err := bc.AddBlock(forged); err != nil {
		t.Fatalf("F1 documentation: unsigned PoW-valid reward-only block at tip+1 was rejected (%v); "+
			"either F1 is already closed or the chain path changed. Update this test and the StageB notes.", err)
	}
	if len(bc.Blocks) != 2 {
		t.Fatalf("F1 documentation: forged block accepted but chain length is %d, want 2", len(bc.Blocks))
	}
	if bc.Blocks[1].ProposerAddress != attacker {
		t.Fatalf("F1 documentation: accepted block proposer is %q, want %q", bc.Blocks[1].ProposerAddress, attacker)
	}
}
