package mining

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"KNIRVCHAIN/internal/blockchain"
	"KNIRVCHAIN/internal/errors"
	"KNIRVCHAIN/internal/graph"
	"KNIRVCHAIN/internal/monitoring"
	"KNIRVCHAIN/internal/pricing"
	pb "KNIRVCHAIN/internal/protocol/proto"
	"KNIRVCHAIN/internal/resilience"
	"KNIRVCHAIN/internal/types"
	"KNIRVCHAIN/internal/validation"
)

// SkillMiner handles the mining of skills from error nodes
type SkillMiner struct {
	graphQueries  *graph.GraphQueries
	nodeStore     *graph.NodeStore
	relManager    *graph.RelationshipManager
	blockchain    *blockchain.BlockchainStruct
	eventBus      *resilience.EventBus
	nexusClient   *resilience.APIClient
	pricingEngine *pricing.PricingEngine
	metrics       *monitoring.Metrics
}

// NewSkillMiner creates a new skill miner
func NewSkillMiner(graphQueries *graph.GraphQueries, nodeStore *graph.NodeStore, relManager *graph.RelationshipManager, bc *blockchain.BlockchainStruct) *SkillMiner {
	return &SkillMiner{
		graphQueries:  graphQueries,
		nodeStore:     nodeStore,
		relManager:    relManager,
		blockchain:    bc,
		eventBus:      resilience.NewEventBus(nil),
		pricingEngine: pricing.NewPricingEngine(),
		metrics:       monitoring.NewMetrics(),
	}
}

func NewSkillMinerWithResilience(graphQueries *graph.GraphQueries, nodeStore *graph.NodeStore, relManager *graph.RelationshipManager, bc *blockchain.BlockchainStruct, eventBus *resilience.EventBus, nexusClient *resilience.APIClient) *SkillMiner {
	return &SkillMiner{
		graphQueries:  graphQueries,
		nodeStore:     nodeStore,
		relManager:    relManager,
		blockchain:    bc,
		eventBus:      eventBus,
		nexusClient:   nexusClient,
		pricingEngine: pricing.NewPricingEngine(),
		metrics:       monitoring.NewMetrics(),
	}
}

// MiningProposal represents a proposal to mine a skill from an error
type MiningProposal struct {
	ErrorNodeID      string                    `json:"error_node_id"`
	MinerAddress     string                    `json:"miner_address"`
	LoRAAdapter      *types.LoRAAdapterPointer `json:"lora_adapter"`
	ProposedSkillID  string                    `json:"proposed_skill_id"`
	ProposedAt       int64                     `json:"proposed_at"`
	Status           MiningStatus              `json:"status"`
	EstimatedCostNRN uint64                    `json:"estimated_cost_nrn"`
}

// MiningStatus represents the status of a mining proposal
type MiningStatus string

const (
	MiningStatusProposed   MiningStatus = "proposed"
	MiningStatusValidating MiningStatus = "validating"
	MiningStatusValidated  MiningStatus = "validated"
	MiningStatusRejected   MiningStatus = "rejected"
	MiningStatusConfirmed  MiningStatus = "confirmed"
)

// SubmitMiningProposal submits a proposal to mine a skill from an error
func (sm *SkillMiner) SubmitMiningProposal(errorNodeID, minerAddress string, loraAdapter *types.LoRAAdapterPointer) (*MiningProposal, error) {
	// Validate inputs
	if errorNodeID == "" {
		return nil, errors.NewValidationError("error_node_id cannot be empty")
	}
	if minerAddress == "" {
		return nil, errors.NewValidationError("miner_address cannot be empty")
	}
	if loraAdapter == nil {
		return nil, errors.NewValidationError("lora_adapter cannot be nil")
	}

	// Calculate mining cost using pricing engine
	estimatedCost := sm.pricingEngine.CalculateSkillMintCost(
		len(loraAdapter.AdapterID),
		false,
		loraAdapter.Rank,
	)

	// Verify the error node exists
	// The strict decode still runs: a corrupt or unknown-status row fails here.
	_, err := sm.nodeStore.GetErrorNode(errorNodeID)
	if err != nil {
		return nil, fmt.Errorf("error node not found: %w", err)
	}

	// Check if error is still open for mining. Check the raw stored status:
	// GetErrorNode normalises "" to Open, which must not make an unmigrated row eligible.
	rawStatus, err := sm.nodeStore.ErrorNodeRawStatus(errorNodeID)
	if err != nil {
		return nil, fmt.Errorf("error node not found: %w", err)
	}
	if !graph.RawErrorNodeStatusEligible(rawStatus) {
		return nil, fmt.Errorf("error node is not available for mining (status: %s)", rawStatus)
	}

	// Generate proposed skill ID
	proposedSkillID := sm.generateSkillID(errorNodeID, minerAddress, loraAdapter)

	proposal := &MiningProposal{
		ErrorNodeID:      errorNodeID,
		MinerAddress:     minerAddress,
		LoRAAdapter:      loraAdapter,
		ProposedSkillID:  proposedSkillID,
		ProposedAt:       time.Now().Unix(),
		Status:           MiningStatusProposed,
		EstimatedCostNRN: estimatedCost,
	}

	// Create transaction for the mining proposal
	tx, err := sm.createMiningProposalTransaction(proposal)
	if err != nil {
		return nil, fmt.Errorf("failed to create mining proposal transaction: %w", err)
	}

	// Submit transaction to blockchain
	err = sm.blockchain.AddTransactionToTransactionPool(tx)
	if err != nil {
		return nil, fmt.Errorf("failed to submit mining proposal transaction: %w", err)
	}

	log.Printf("Mining proposal submitted: %s for error %s by miner %s", proposedSkillID, errorNodeID, minerAddress)

	if sm.eventBus != nil {
		sm.eventBus.Publish(resilience.NewEvent(resilience.EventTypeTransactionSubmitted, "skill_miner", map[string]interface{}{
			"proposal_id":   proposedSkillID,
			"error_node_id": errorNodeID,
			"miner_address": minerAddress,
		}))
	}

	if sm.metrics != nil {
		sm.metrics.SkillMintOps.Inc()
	}

	return proposal, nil
}

// generateSkillID generates a unique skill ID
func (sm *SkillMiner) generateSkillID(errorNodeID, minerAddress string, loraAdapter *types.LoRAAdapterPointer) string {
	data := fmt.Sprintf("%s:%s:%s:%d", errorNodeID, minerAddress, loraAdapter.AdapterID, time.Now().UnixNano())
	hash := sha256.Sum256([]byte(data))
	return hex.EncodeToString(hash[:])
}

// createMiningProposalTransaction creates a blockchain transaction for the mining proposal
func (sm *SkillMiner) createMiningProposalTransaction(proposal *MiningProposal) (*blockchain.Transaction, error) {
	data, err := json.Marshal(proposal)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal proposal data: %w", err)
	}

	txFee := proposal.EstimatedCostNRN
	if txFee == 0 {
		txFee = 100
	}

	tx, err := blockchain.NewMCPTransaction(
		proposal.MinerAddress,
		"", // No specific recipient
		0,  // No value transfer
		data,
		blockchain.TransactionTypeSkillMiningProposal,
		txFee, // Use pricing engine cost
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create transaction: %w", err)
	}

	return tx, nil
}

// ValidateSkillProposal validates a skill proposal using KNIRVSERVER DVE
//
// Lifecycle guard (tla/FINDINGS.md M8): only a proposal in the Proposed state
// is validated, and only while its error node is still eligible for mining
// (raw status Open or InProgress). A validated, rejected or in-flight proposal,
// or one whose error was resolved meanwhile, is refused without side effects.
func (sm *SkillMiner) ValidateSkillProposal(proposal *MiningProposal) (*types.SkillNode, error) {
	startTime := time.Now()

	if proposal == nil {
		return nil, fmt.Errorf("mining proposal is required")
	}
	if proposal.Status != MiningStatusProposed {
		return nil, fmt.Errorf("mining proposal is %q, not %q", proposal.Status, MiningStatusProposed)
	}

	// Get the error node
	errorNode, err := sm.nodeStore.GetErrorNode(proposal.ErrorNodeID)
	if err != nil {
		return nil, fmt.Errorf("error node not found: %w", err)
	}
	rawStatus, err := sm.nodeStore.ErrorNodeRawStatus(proposal.ErrorNodeID)
	if err != nil {
		return nil, fmt.Errorf("error node not found: %w", err)
	}
	if !graph.RawErrorNodeStatusEligible(rawStatus) {
		return nil, fmt.Errorf("error node is no longer available for mining (status: %s)", rawStatus)
	}

	// Update proposal status
	proposal.Status = MiningStatusValidating

	// Call KNIRVSERVER DVE for validation
	validationResult, err := sm.validateWithKNIRVNEXUS(errorNode, proposal.LoRAAdapter)
	if err != nil {
		proposal.Status = MiningStatusRejected
		if sm.metrics != nil {
			sm.metrics.ErrorCount.Inc()
		}
		return nil, fmt.Errorf("validation failed: %w", err)
	}

	// Create the skill node if validation passed
	if validationResult.IsValid {
		skillNode, err := sm.createValidatedSkillNode(errorNode, proposal, validationResult)
		if err != nil {
			proposal.Status = MiningStatusRejected
			if sm.metrics != nil {
				sm.metrics.ErrorCount.Inc()
			}
			return nil, fmt.Errorf("failed to create skill node: %w", err)
		}

		proposal.Status = MiningStatusValidated

		if sm.metrics != nil {
			sm.metrics.MiningDuration.Observe(time.Since(startTime).Seconds())
			sm.metrics.MiningRewards.Add(float64(skillNode.NRNReward))
			sm.metrics.SkillNodesTotal.Inc()
		}

		return skillNode, nil
	}

	proposal.Status = MiningStatusRejected
	if sm.metrics != nil {
		sm.metrics.ErrorCount.Inc()
	}
	return nil, fmt.Errorf("skill validation failed: %s", validationResult.Reason)
}

// ValidationResult represents the result of skill validation
type ValidationResult struct {
	IsValid         bool                   `json:"is_valid"`
	Performance     types.SkillPerformance `json:"performance"`
	ValidationProof string                 `json:"validation_proof"`
	Reason          string                 `json:"reason,omitempty"`
}

// validateWithKNIRVNEXUS validates a LoRA adapter against KNIRVSERVER DVE.
// No DVE client is wired yet, so it fails closed: it never fabricates
// performance metrics or a validation proof. The only local outcome is the
// parameter check, which rejects an adapter without a real verdict.
func (sm *SkillMiner) validateWithKNIRVNEXUS(errorNode *pb.ErrorNode, loraAdapter *types.LoRAAdapterPointer) (*ValidationResult, error) {
	if loraAdapter.Rank <= 0 || loraAdapter.Alpha <= 0 {
		return &ValidationResult{
			IsValid: false,
			Reason:  "Invalid LoRA parameters",
		}, nil
	}

	return nil, validation.ErrVerifierNotConfigured
}

// createValidatedSkillNode creates a skill node from a validated proposal
func (sm *SkillMiner) createValidatedSkillNode(errorNode *pb.ErrorNode, proposal *MiningProposal, validationResult *ValidationResult) (*types.SkillNode, error) {
	skillNode, err := types.NewSkillNode(
		proposal.ProposedSkillID,
		fmt.Sprintf("Skill for %s error", errorNode.ErrorType),
		proposal.ErrorNodeID,
		proposal.LoRAAdapter,
		validationResult.ValidationProof,
		validationResult.Performance,
		proposal.MinerAddress,
		sm.calculateNRNReward(validationResult.Performance, errorNode.FailureCount),
	)

	if err != nil {
		return nil, fmt.Errorf("failed to create skill node: %w", err)
	}

	// Store the skill node
	err = sm.nodeStore.StoreSkillNode(skillNode)
	if err != nil {
		return nil, fmt.Errorf("failed to store skill node: %w", err)
	}

	// Create relationship between error node and skill node
	_, err = sm.relManager.CreateRelationship(
		"error_node", errorNode.GetId(),
		"skill_node", skillNode.ID,
		graph.RelationshipTypeErrorToSkill,
		map[string]interface{}{
			"validation_proof": validationResult.ValidationProof,
			"miner_address":    proposal.MinerAddress,
			"created_at":       skillNode.CreatedAt,
		},
	)
	if err != nil {
		log.Printf("Warning: failed to create relationship between error and skill node: %v", err)
	}

	if sm.eventBus != nil {
		sm.eventBus.Publish(resilience.NewEvent(resilience.EventTypeSkillMined, "skill_miner", map[string]interface{}{
			"skill_node_id": skillNode.ID,
			"error_node_id": errorNode.GetId(),
			"miner_address": proposal.MinerAddress,
			"performance":   validationResult.Performance,
			"nrn_reward":    skillNode.NRNReward,
		}))
	}

	return skillNode, nil
}

// calculateNRNReward calculates the NRN reward based on performance and error severity
func (sm *SkillMiner) calculateNRNReward(performance types.SkillPerformance, failureCount uint64) uint64 {
	// Base reward
	baseReward := uint64(1000)

	// Performance multiplier (0.5 to 2.0 based on F1 score)
	performanceMultiplier := 0.5 + performance.F1Score*1.5

	// Error severity multiplier (1.0 to 3.0 based on failure count)
	severityMultiplier := 1.0 + float64(failureCount)/100.0
	if severityMultiplier > 3.0 {
		severityMultiplier = 3.0
	}

	reward := uint64(float64(baseReward) * performanceMultiplier * severityMultiplier)

	// Minimum reward
	if reward < 500 {
		reward = 500
	}

	// Maximum reward
	if reward > 10000 {
		reward = 10000
	}

	return reward
}

// ConfirmSkillNode confirms a validated skill node in the registry
func (sm *SkillMiner) ConfirmSkillNode(skillNodeID string) error {
	// Get the skill node
	skillNode, err := sm.nodeStore.GetSkillNode(skillNodeID)
	if err != nil {
		return fmt.Errorf("skill node not found: %w", err)
	}

	// Create confirmation transaction
	confirmationData := map[string]interface{}{
		"skill_node_id": skillNodeID,
		"confirmed_at":  time.Now().Unix(),
	}

	data, err := json.Marshal(confirmationData)
	if err != nil {
		return fmt.Errorf("failed to marshal confirmation data: %w", err)
	}

	tx, err := blockchain.NewMCPTransaction(
		skillNode.MinerAddress,
		"", // No specific recipient
		0,  // No value transfer
		data,
		blockchain.TransactionTypeSkillConfirmation,
		50, // Fee for confirmation
	)
	if err != nil {
		return fmt.Errorf("failed to create confirmation transaction: %w", err)
	}

	// Submit transaction
	err = sm.blockchain.AddTransactionToTransactionPool(tx)
	if err != nil {
		return fmt.Errorf("failed to submit confirmation transaction: %w", err)
	}

	// Resolve the error node on the first confirmation. The decision reads the
	// error node's own status instead of counting skills (len(skills)==1 raced
	// with concurrent confirmations, FINDINGS M8): an eligible (Open or
	// InProgress) node becomes Resolved; any other status is left alone, so a
	// repeated or concurrent confirmation is idempotent.
	errorNode, err := sm.nodeStore.GetErrorNode(skillNode.ErrorNodeID)
	if err == nil {
		rawStatus, rawErr := sm.nodeStore.ErrorNodeRawStatus(skillNode.ErrorNodeID)
		if rawErr == nil && graph.RawErrorNodeStatusEligible(rawStatus) {
			errorNode.Status = graph.ErrorNodeStatusResolved
			if err := sm.nodeStore.StoreErrorNode(errorNode); err != nil {
				log.Printf("Warning: failed to store resolved error node %s: %v", errorNode.GetId(), err)
			}
		}
	}

	log.Printf("Skill node confirmed: %s", skillNodeID)

	if sm.eventBus != nil {
		sm.eventBus.Publish(resilience.NewEvent(resilience.EventTypeTransactionConfirmed, "skill_miner", map[string]interface{}{
			"skill_node_id": skillNodeID,
			"miner_address": skillNode.MinerAddress,
		}))
	}

	return nil
}

// GetMiningProposalsForError gets all mining proposals for a specific error
func (sm *SkillMiner) GetMiningProposalsForError(errorNodeID string) ([]*MiningProposal, error) {
	// This would typically query a database of proposals
	// For now, return empty slice as proposals are handled via transactions
	return []*MiningProposal{}, nil
}

// GetSkillsByMiner gets all confirmed skills by a specific miner
func (sm *SkillMiner) GetSkillsByMiner(minerAddress string) ([]*types.SkillNode, error) {
	return sm.graphQueries.FindSkillNodesByMiner(minerAddress, 0)
}

// GetTopSkills gets the highest performing skills
func (sm *SkillMiner) GetTopSkills(limit int) ([]*graph.SkillPerformanceResult, error) {
	return sm.graphQueries.GetTopPerformingSkills(limit)
}
