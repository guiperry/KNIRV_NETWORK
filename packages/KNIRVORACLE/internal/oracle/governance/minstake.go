package governance

import (
	"fmt"
	"math/big"

	"go.uber.org/zap"
)

// DefaultMinValidatorStakeNRN is the built-in minimum validator stake in WHOLE
// NRN (Q506 follow-up to F2). The base-unit minimum is this times 10^Decimals()
// of the token, computed with math/big; it is never a literal. The Oracle config
// key ORACLE_MIN_VALIDATOR_STAKE_NRN (OracleConfig.MinValidatorStakeNRN) overrides it.
const DefaultMinValidatorStakeNRN uint64 = 1000

// DefaultNRNDecimals is the NRN token's decimals (token.NewNRN sets 18). It only
// feeds DefaultNetworkParameters; the Oracle always applies the live token's
// Decimals() through SetMinValidatorStakeNRN.
const DefaultNRNDecimals uint8 = 18

// legacyMinValidatorStake is the old default, 1e9 base units: written as "1000
// NRN" for a 6-decimal token, it is 10^-9 NRN at 18 decimals, i.e. no minimum.
func legacyMinValidatorStake() *big.Int { return big.NewInt(1000000000) }

// MinValidatorStakeBaseUnits returns whole x 10^decimals as a fresh *big.Int. It
// never multiplies in uint64, so no whole-NRN value can overflow.
func MinValidatorStakeBaseUnits(whole uint64, decimals uint8) *big.Int {
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
	return new(big.Int).Mul(new(big.Int).SetUint64(whole), scale)
}

// SetMinValidatorStakeNRN sets the minimum validator stake to whole NRN at the
// token's decimals and remembers it as the configured default. Existing
// validators and their stakes are NOT touched: the minimum is only checked when
// a validator registers or changes its stake. Call before Hydrate.
func (gs *GovernanceSystem) SetMinValidatorStakeNRN(whole uint64, decimals uint8) error {
	if whole == 0 {
		return fmt.Errorf("minimum validator stake must be a positive whole number of NRN")
	}
	min := MinValidatorStakeBaseUnits(whole, decimals)
	gs.mu.Lock()
	defer gs.mu.Unlock()
	params := *gs.params
	params.MinValidatorStake = new(big.Int).Set(min)
	gs.params = &params
	gs.minStakeConfigured = new(big.Int).Set(min)
	return nil
}

// DefaultProposalDepositNRN is the built-in minimum proposal deposit in WHOLE
// NRN (Q506 diff 2). The base-unit value is this times 10^Decimals(), math/big.
const DefaultProposalDepositNRN uint64 = 100

// legacyProposalDeposit is the old default, 1e8 base units: written as "100
// NRN" for a 6-decimal token, it is 10^-10 NRN at 18 decimals.
func legacyProposalDeposit() *big.Int { return big.NewInt(100000000) }

// SetProposalDepositNRN sets the minimum proposal deposit to whole NRN at the
// token's decimals and remembers it as the configured default. Existing
// proposals and their deposits are NOT touched. Call before Hydrate.
func (gs *GovernanceSystem) SetProposalDepositNRN(whole uint64, decimals uint8) error {
	if whole == 0 {
		return fmt.Errorf("proposal deposit must be a positive whole number of NRN")
	}
	dep := MinValidatorStakeBaseUnits(whole, decimals)
	gs.mu.Lock()
	defer gs.mu.Unlock()
	params := *gs.params
	params.ProposalDeposit = new(big.Int).Set(dep)
	gs.params = &params
	gs.depositConfigured = new(big.Int).Set(dep)
	return nil
}

// migrateLegacyParam applies the SUP 22:28 rule to one persisted parameter: only
// the exact legacy default is replaced by the configured value (logged once, old
// and new); any other value is kept with a warning and never rewritten. The
// caller holds gs.mu. Nothing happens when no configured value was set.
func (gs *GovernanceSystem) migrateLegacyParam(name string, cur **big.Int, legacy, configured *big.Int) {
	if configured == nil || *cur == nil {
		return
	}
	switch {
	case (*cur).Cmp(legacy) == 0:
		gs.logger.Info(name+" migrated from the legacy 6-decimal default",
			zap.String("old", (*cur).String()),
			zap.String("new", configured.String()))
		*cur = new(big.Int).Set(configured)
	case (*cur).Cmp(configured) != 0:
		gs.logger.Warn("persisted "+name+" differs from the configured default; keeping the persisted (governance) value",
			zap.String("persisted", (*cur).String()),
			zap.String("configured", configured.String()))
	}
}

// DefaultMaxTransferNRN is the built-in maximum transfer amount in WHOLE NRN
// (Q506 diff 3). The base-unit value is this times 10^Decimals(), math/big.
const DefaultMaxTransferNRN uint64 = 1000000

// legacyMaxTransfer is the old default, 1e12 base units: written as "1M NRN"
// for a 6-decimal token, it is 10^-6 NRN at 18 decimals.
func legacyMaxTransfer() *big.Int { return big.NewInt(1000000000000) }

// SetMaxTransferNRN sets the maximum transfer amount to whole NRN at the
// token's decimals and remembers it as the configured default. MinTransferAmount
// and existing transfers are NOT touched. Call before Hydrate.
func (gs *GovernanceSystem) SetMaxTransferNRN(whole uint64, decimals uint8) error {
	if whole == 0 {
		return fmt.Errorf("maximum transfer amount must be a positive whole number of NRN")
	}
	max := MinValidatorStakeBaseUnits(whole, decimals)
	gs.mu.Lock()
	defer gs.mu.Unlock()
	params := *gs.params
	params.MaxTransferAmount = new(big.Int).Set(max)
	gs.params = &params
	gs.maxTransferConfigured = new(big.Int).Set(max)
	return nil
}
