package governance

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"time"

	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
	"go.uber.org/zap"
)

var (
	ErrProposalNotPassed       = fmt.Errorf("proposal has not passed")
	ErrProposalAlreadyExecuted = fmt.Errorf("proposal already executed")
	ErrExecutionFailed         = fmt.Errorf("proposal execution failed")
)

// ExecutionCallback is called when a proposal is executed
type ExecutionCallback func(proposal *Proposal) error

// ExecutionHandler manages proposal execution callbacks
type ExecutionHandler struct {
	callbacks map[ProposalType]ExecutionCallback
}

// NewExecutionHandler creates a new execution handler
func NewExecutionHandler() *ExecutionHandler {
	return &ExecutionHandler{
		callbacks: make(map[ProposalType]ExecutionCallback),
	}
}

// RegisterCallback registers an execution callback for a proposal type
func (eh *ExecutionHandler) RegisterCallback(proposalType ProposalType, callback ExecutionCallback) {
	eh.callbacks[proposalType] = callback
}

// ExecuteProposal executes a passed proposal
func (gs *GovernanceSystem) ExecuteProposal(proposalID string, handler *ExecutionHandler) error {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	defer gs.snapshotLocked()

	proposal, exists := gs.proposals[proposalID]
	if !exists {
		return ErrProposalNotFound
	}

	// Check proposal status
	if proposal.Status != ProposalStatusPassed {
		return ErrProposalNotPassed
	}

	// Check if already executed
	if proposal.Status == ProposalStatusExecuted {
		return ErrProposalAlreadyExecuted
	}

	// Execute based on proposal type
	var err error
	switch proposal.Type {
	case ProposalTypeNetworkParameter:
		err = gs.executeNetworkParameterProposal(proposal)
	case ProposalTypeValidatorSet:
		err = gs.executeValidatorSetProposal(proposal)
	case ProposalTypeTokenEconomics:
		err = gs.executeTokenEconomicsProposal(proposal)
	case ProposalTypeCrossChainConfig:
		err = gs.executeCrossChainConfigProposal(proposal)
	case ProposalTypeEmergencyAction:
		err = gs.executeEmergencyActionProposal(proposal)
	case ProposalTypeTextProposal:
		// Text proposals don't execute any action
		err = nil
	default:
		// Use custom callback if registered
		if callback, ok := handler.callbacks[proposal.Type]; ok {
			err = callback(proposal)
		} else {
			err = fmt.Errorf("unknown proposal type: %v", proposal.Type)
		}
	}

	now := time.Now()
	if err != nil {
		proposal.Status = ProposalStatusFailed
		proposal.ExecutionTime = &now
		gs.logger.Error("Proposal execution failed",
			zap.String("proposal_id", proposalID),
			zap.Error(err),
		)
		return fmt.Errorf("%w: %v", ErrExecutionFailed, err)
	}

	proposal.Status = ProposalStatusExecuted
	proposal.ExecutionTime = &now

	gs.logger.Info("Proposal executed",
		zap.String("proposal_id", proposalID),
		zap.String("type", proposal.Type.String()),
	)

	return nil
}

// executeNetworkParameterProposal executes a network parameter update
func (gs *GovernanceSystem) executeNetworkParameterProposal(proposal *Proposal) error {
	// Extract parameters from content
	paramsData, ok := proposal.Content["parameters"]
	if !ok {
		return fmt.Errorf("parameters not found in proposal content")
	}

	// Marshal to JSON and unmarshal to NetworkParameters. Content numbers are
	// json.Number when they came through the API or Hydrate (exact digits); a
	// float64 (an in-process caller) that is a whole number >= 2^53 is rewritten
	// to its exact integer text first, because encoding/json would print 1e21 and
	// up as "1e+21", which *big.Int cannot read. A non-integer or garbled value
	// for an integer field is refused by the decode below.
	paramsJSON, err := json.Marshal(exactNumbers(paramsData))
	if err != nil {
		return fmt.Errorf("failed to marshal parameters: %w", err)
	}

	var newParams NetworkParameters
	if err := json.Unmarshal(paramsJSON, &newParams); err != nil {
		return fmt.Errorf("failed to unmarshal parameters: %w", err)
	}

	// Validate and apply
	if err := gs.validateNetworkParameters(&newParams); err != nil {
		return fmt.Errorf("invalid parameters: %w", err)
	}

	gs.params = &newParams

	gs.logger.Info("Network parameters updated via governance",
		zap.String("proposal_id", proposal.ID),
	)

	return nil
}

// executeValidatorSetProposal executes a validator set change
func (gs *GovernanceSystem) executeValidatorSetProposal(proposal *Proposal) error {
	action, ok := proposal.Content["action"].(string)
	if !ok {
		return fmt.Errorf("action not found in proposal content")
	}

	validatorData, ok := proposal.Content["validator"]
	if !ok {
		return fmt.Errorf("validator not found in proposal content")
	}

	switch action {
	case "add":
		// Add new validator
		validatorJSON, err := json.Marshal(exactNumbers(validatorData))
		if err != nil {
			return fmt.Errorf("failed to marshal validator: %w", err)
		}

		var reg ValidatorRegistration
		if err := json.Unmarshal(validatorJSON, &reg); err != nil {
			return fmt.Errorf("failed to unmarshal validator: %w", err)
		}

		_, err = gs.RegisterValidator(&reg)
		return err

	case "remove":
		// Remove validator
		addressStr, ok := validatorData.(string)
		if !ok {
			return fmt.Errorf("invalid validator address")
		}

		address, err := types.AddressFromString(addressStr)
		if err != nil {
			return fmt.Errorf("invalid address format: %w", err)
		}

		return gs.RemoveValidator(address)

	case "jail":
		// Jail validator
		addressStr, ok := validatorData.(string)
		if !ok {
			return fmt.Errorf("invalid validator address")
		}

		address, err := types.AddressFromString(addressStr)
		if err != nil {
			return fmt.Errorf("invalid address format: %w", err)
		}

		reason, _ := proposal.Content["reason"].(string)
		return gs.JailValidator(address, reason)

	case "unjail":
		// Unjail validator
		addressStr, ok := validatorData.(string)
		if !ok {
			return fmt.Errorf("invalid validator address")
		}

		address, err := types.AddressFromString(addressStr)
		if err != nil {
			return fmt.Errorf("invalid address format: %w", err)
		}

		return gs.UnjailValidator(address)

	default:
		return fmt.Errorf("unknown validator set action: %s", action)
	}
}

// executeTokenEconomicsProposal executes a token economics change
func (gs *GovernanceSystem) executeTokenEconomicsProposal(proposal *Proposal) error {
	// Extract economic parameters
	action, ok := proposal.Content["action"].(string)
	if !ok {
		return fmt.Errorf("action not found in proposal content")
	}

	switch action {
	case "update_fee_rate":
		feeRate, err := contentRate(proposal.Content, "fee_rate")
		if err != nil {
			return err
		}
		gs.params.BaseFeeRate = feeRate

	case "update_burn_rate":
		burnRate, err := contentRate(proposal.Content, "burn_rate")
		if err != nil {
			return err
		}
		gs.params.BurnRate = burnRate

	case "update_reward_rate":
		rewardRate, err := contentRate(proposal.Content, "reward_rate")
		if err != nil {
			return err
		}
		gs.params.RewardRate = rewardRate

	default:
		return fmt.Errorf("unknown token economics action: %s", action)
	}

	gs.logger.Info("Token economics updated via governance",
		zap.String("proposal_id", proposal.ID),
		zap.String("action", action),
	)

	return nil
}

// executeCrossChainConfigProposal executes a cross-chain configuration change
func (gs *GovernanceSystem) executeCrossChainConfigProposal(proposal *Proposal) error {
	action, ok := proposal.Content["action"].(string)
	if !ok {
		return fmt.Errorf("action not found in proposal content")
	}

	switch action {
	case "update_timeout":
		timeoutBlocks, err := contentPositiveUint(proposal.Content, "timeout_blocks")
		if err != nil {
			return err
		}
		gs.params.IBCTimeoutBlocks = timeoutBlocks

	case "update_transfer_limits":
		minTransferStr, ok := proposal.Content["min_transfer"].(string)
		if !ok {
			return fmt.Errorf("min_transfer not found or invalid")
		}
		maxTransferStr, ok := proposal.Content["max_transfer"].(string)
		if !ok {
			return fmt.Errorf("max_transfer not found or invalid")
		}

		minTransfer, ok := new(big.Int).SetString(minTransferStr, 10)
		if !ok {
			return fmt.Errorf("invalid min_transfer format")
		}
		maxTransfer, ok := new(big.Int).SetString(maxTransferStr, 10)
		if !ok {
			return fmt.Errorf("invalid max_transfer format")
		}

		if maxTransfer.Sign() <= 0 {
			return fmt.Errorf("max_transfer must be positive")
		}
		if minTransfer.Cmp(maxTransfer) > 0 {
			return fmt.Errorf("min_transfer cannot exceed max_transfer")
		}

		gs.params.MinTransferAmount = minTransfer
		gs.params.MaxTransferAmount = maxTransfer

	default:
		return fmt.Errorf("unknown cross-chain config action: %s", action)
	}

	gs.logger.Info("Cross-chain config updated via governance",
		zap.String("proposal_id", proposal.ID),
		zap.String("action", action),
	)

	return nil
}

// executeEmergencyActionProposal executes an emergency action
func (gs *GovernanceSystem) executeEmergencyActionProposal(proposal *Proposal) error {
	action, ok := proposal.Content["action"].(string)
	if !ok {
		return fmt.Errorf("action not found in proposal content")
	}

	gs.logger.Warn("Emergency action executed",
		zap.String("proposal_id", proposal.ID),
		zap.String("action", action),
	)

	// Emergency actions would be handled by external systems
	// This is just logging for now
	return nil
}

// maxExactContentInteger is 2^53: every whole number up to it is exact in a
// float64, the type proposal Content numbers carry.
const maxExactContentInteger = 1 << 53

// contentNumber reads a numeric proposal Content field. Content is a
// map[string]interface{}: numbers arrive as json.Number (the API and Hydrate
// decode with UseNumber, T-195) or as float64 (an in-process caller). Anything
// else, and a number float64 cannot hold (NaN, an infinity, out of range such as
// 1e999999), is refused.
func contentNumber(content map[string]interface{}, key string) (float64, error) {
	var f float64
	switch v := content[key].(type) {
	case float64:
		f = v
	case json.Number:
		parsed, err := strconv.ParseFloat(string(v), 64)
		if err != nil {
			return 0, fmt.Errorf("%s not found or invalid: %w", key, err)
		}
		f = parsed
	default:
		return 0, fmt.Errorf("%s not found or invalid", key)
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("%s not found or invalid", key)
	}
	return f, nil
}

// contentPositiveUint reads a whole-number Content field (1 .. 2^64-1). A
// json.Number (the API and Hydrate) is parsed EXACTLY from its text with
// strconv.ParseUint: no float path, so 2^53+1 stays 2^53+1, and a fraction,
// exponent text ("1e3"), sign or out-of-range value is refused, never rounded.
// A float64 (an in-process caller) must be a whole number no larger than 2^53,
// the range in which every whole float64 is exact.
func contentPositiveUint(content map[string]interface{}, key string) (uint64, error) {
	switch v := content[key].(type) {
	case json.Number:
		u, err := strconv.ParseUint(string(v), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%s must be a whole number in 1..2^64-1: %w", key, err)
		}
		if u == 0 {
			return 0, fmt.Errorf("%s must be positive", key)
		}
		return u, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("%s not found or invalid", key)
		}
		if v <= 0 {
			return 0, fmt.Errorf("%s must be positive", key)
		}
		if v != math.Trunc(v) {
			return 0, fmt.Errorf("%s must be a whole number", key)
		}
		if v > maxExactContentInteger {
			return 0, fmt.Errorf("%s must be at most 2^53", key)
		}
		return uint64(v), nil
	default:
		return 0, fmt.Errorf("%s not found or invalid", key)
	}
}

// contentRate reads a Content rate that must lie in [0, 1].
func contentRate(content map[string]interface{}, key string) (float64, error) {
	rate, err := contentNumber(content, key)
	if err != nil {
		return 0, err
	}
	if rate < 0 || rate > 1 {
		return 0, fmt.Errorf("%s must be between 0 and 1", key)
	}
	return rate, nil
}

// exactNumbers returns v with every float64 that is a whole number of
// magnitude 2^53 or more replaced by a json.Number holding its exact integer
// text (a float that large is always a whole number). encoding/json prints such
// a float in shortest or exponent form ("1e+21"), which a *big.Int field cannot
// read or reads as a different integer. Smaller floats, json.Number and all
// other values are returned unchanged; maps and lists are copied, not mutated.
func exactNumbers(v interface{}) interface{} {
	switch x := v.(type) {
	case float64:
		if math.Abs(x) >= maxExactContentInteger && !math.IsInf(x, 0) {
			return json.Number(new(big.Float).SetFloat64(x).Text('f', 0))
		}
		return x
	case map[string]interface{}:
		out := make(map[string]interface{}, len(x))
		for k, inner := range x {
			out[k] = exactNumbers(inner)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(x))
		for i, inner := range x {
			out[i] = exactNumbers(inner)
		}
		return out
	default:
		return v
	}
}
