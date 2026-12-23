package governance

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"sort"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
	"go.uber.org/zap"
)

// snapshotLocked exports the whole governance state in a deterministic order.
// Governance mutates proposals, votes, validators and parameters together, so
// one snapshot per successful mutation is both smaller than a per-entity
// protocol and impossible to replay partially.
type snapshot struct {
	Proposals  []*Proposal                 `json:"proposals"`
	Votes      map[string]map[string]*Vote `json:"votes"`
	Validators []*Validator                `json:"validators"`
	Params     *NetworkParameters          `json:"params"`
}

// SetRecorder installs the durable-ledger hook. Call before serving requests.
func (gs *GovernanceSystem) SetRecorder(recorder func(kind string, payload any) error) {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	gs.recorder = recorder
	gs.lastFingerprint = ""
}

// record writes a snapshot if the state changed since the last one. The caller
// must hold gs.mu (it is called from deferred functions inside the mutators, so
// it runs after the mutation and before the lock is released).
func (gs *GovernanceSystem) snapshotLocked() {
	snap := gs.exportLocked()
	body, err := json.Marshal(snap)
	if err != nil {
		gs.logger.Warn("governance snapshot encode failed; not recorded", zap.Error(err))
		return
	}
	sum := sha256.Sum256(body)
	fingerprint := hex.EncodeToString(sum[:])
	if fingerprint == gs.lastFingerprint {
		return
	}
	if gs.recorder != nil {
		if err := gs.recorder(ledger.KindGovernanceState, ledger.GovernanceState{
			Proposals: snap.Proposals, Votes: snap.Votes, Validators: snap.Validators, Params: snap.Params,
		}); err != nil {
			gs.logger.Warn("governance record failed; state is in memory only", zap.Error(err))
			return
		}
	}
	gs.lastFingerprint = fingerprint
}

func (gs *GovernanceSystem) exportLocked() snapshot {
	proposals := make([]*Proposal, 0, len(gs.proposals))
	for _, p := range gs.proposals {
		proposals = append(proposals, p)
	}
	sort.Slice(proposals, func(i, j int) bool { return proposals[i].ID < proposals[j].ID })

	validators := make([]*Validator, 0, len(gs.validators))
	for _, v := range gs.validators {
		validators = append(validators, v)
	}
	sort.Slice(validators, func(i, j int) bool { return validators[i].Address.String() < validators[j].Address.String() })

	votes := make(map[string]map[string]*Vote, len(gs.votes))
	for proposalID, byVoter := range gs.votes {
		inner := make(map[string]*Vote, len(byVoter))
		for voter, vote := range byVoter {
			inner[voter.String()] = vote
		}
		votes[proposalID] = inner
	}
	return snapshot{Proposals: proposals, Votes: votes, Validators: validators, Params: gs.params}
}

// Hydrate replaces the in-memory governance read model with state replayed from
// the ledger.
func (gs *GovernanceSystem) Hydrate(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var snap snapshot
	// UseNumber: proposal Content is map[string]interface{}; a float64 decode
	// would round amounts above 2^53 and turn 1e21 into "1e+21" on the next
	// re-marshal. json.Number keeps the recorded digits (T-195).
	if err := unmarshalUseNumber(raw, &snap); err != nil {
		return fmt.Errorf("governance hydrate: %w", err)
	}

	gs.mu.Lock()
	defer gs.mu.Unlock()
	gs.proposals = make(map[string]*Proposal, len(snap.Proposals))
	for _, p := range snap.Proposals {
		if p != nil {
			gs.proposals[p.ID] = p
		}
	}
	gs.validators = make(map[types.Address]*Validator, len(snap.Validators))
	for _, v := range snap.Validators {
		if v != nil {
			gs.validators[v.Address] = v
		}
	}
	gs.votes = make(map[string]map[types.Address]*Vote, len(snap.Votes))
	for proposalID, byVoter := range snap.Votes {
		inner := make(map[types.Address]*Vote, len(byVoter))
		for rawVoter, vote := range byVoter {
			address, err := types.AddressFromString(rawVoter)
			if err != nil {
				return fmt.Errorf("governance hydrate voter %q: %w", rawVoter, err)
			}
			inner[address] = vote
		}
		gs.votes[proposalID] = inner
	}
	if snap.Params != nil {
		gs.params = snap.Params
		// Q506: a snapshot written before the 6-decimal slip was fixed carries the
		// legacy 1e9 default, which was never a governance choice: replace exactly
		// that value with the configured minimum, once, and log old and new. Any
		// other persisted value was set on purpose (a governance vote): keep it,
		// warn if it differs from the configured default, never rewrite it.
		// A persisted minimum that is absent, zero or negative is INVALID (it would
		// mean "no minimum"), not a governance decision: replace it with the
		// configured minimum (built-in default when none is configured), log an
		// error once with old and new, and keep starting.
		if gs.params.MinValidatorStake == nil || gs.params.MinValidatorStake.Sign() <= 0 {
			replacement := gs.minStakeConfigured
			if replacement == nil {
				replacement = MinValidatorStakeBaseUnits(DefaultMinValidatorStakeNRN, DefaultNRNDecimals)
			}
			old := "<nil>"
			if gs.params.MinValidatorStake != nil {
				old = gs.params.MinValidatorStake.String()
			}
			gs.logger.Error("persisted min validator stake is not positive; replacing it with the configured minimum",
				zap.String("old", old),
				zap.String("new", replacement.String()))
			gs.params.MinValidatorStake = new(big.Int).Set(replacement)
		} else if gs.minStakeConfigured != nil {
			switch {
			case gs.params.MinValidatorStake.Cmp(legacyMinValidatorStake()) == 0:
				gs.logger.Info("min validator stake migrated from the legacy 6-decimal default",
					zap.String("old", gs.params.MinValidatorStake.String()),
					zap.String("new", gs.minStakeConfigured.String()))
				gs.params.MinValidatorStake = new(big.Int).Set(gs.minStakeConfigured)
			case gs.params.MinValidatorStake.Cmp(gs.minStakeConfigured) != 0:
				gs.logger.Warn("persisted min validator stake differs from the configured default; keeping the persisted (governance) value",
					zap.String("persisted", gs.params.MinValidatorStake.String()),
					zap.String("configured", gs.minStakeConfigured.String()))
			}
		}
		// Q506 diff 2: the proposal deposit had the same 6-decimal slip. Same rule:
		// ONLY the exact legacy 1e8 is replaced by the configured value (once, old
		// and new logged); any other persisted value is a governance decision and is
		// kept, with a warning when it differs from the configured default.
		// A persisted deposit that is absent, zero or negative is INVALID (a free
		// proposal), not a governance decision: replace it with the configured
		// deposit (built-in default when none is configured), log one error with old
		// and new, keep starting.
		if gs.params.ProposalDeposit == nil || gs.params.ProposalDeposit.Sign() <= 0 {
			replacement := gs.depositConfigured
			if replacement == nil {
				replacement = MinValidatorStakeBaseUnits(DefaultProposalDepositNRN, DefaultNRNDecimals)
			}
			old := "<nil>"
			if gs.params.ProposalDeposit != nil {
				old = gs.params.ProposalDeposit.String()
			}
			gs.logger.Error("persisted proposal deposit is not positive; replacing it with the configured deposit",
				zap.String("old", old),
				zap.String("new", replacement.String()))
			gs.params.ProposalDeposit = new(big.Int).Set(replacement)
		} else {
			gs.migrateLegacyParam("proposal deposit", &gs.params.ProposalDeposit, legacyProposalDeposit(), gs.depositConfigured)
		}
		// Q506 diff 3: the maximum transfer amount had the same 6-decimal slip. Same
		// rule: ONLY the exact legacy 1e12 is replaced by the configured value
		// (once, old and new logged); any other persisted value is a governance
		// decision and is kept, with a warning when it differs from the configured
		// default. A persisted maximum that is absent, zero or negative is INVALID
		// (no transfer could ever pass), not a governance decision: replace it with
		// the configured maximum (built-in default when none is configured), log one
		// error with old and new, keep starting. MinTransferAmount is not touched.
		if gs.params.MaxTransferAmount == nil || gs.params.MaxTransferAmount.Sign() <= 0 {
			replacement := gs.maxTransferConfigured
			if replacement == nil {
				replacement = MinValidatorStakeBaseUnits(DefaultMaxTransferNRN, DefaultNRNDecimals)
			}
			old := "<nil>"
			if gs.params.MaxTransferAmount != nil {
				old = gs.params.MaxTransferAmount.String()
			}
			gs.logger.Error("persisted max transfer amount is not positive; replacing it with the configured maximum",
				zap.String("old", old),
				zap.String("new", replacement.String()))
			gs.params.MaxTransferAmount = new(big.Int).Set(replacement)
		} else {
			gs.migrateLegacyParam("max transfer amount", &gs.params.MaxTransferAmount, legacyMaxTransfer(), gs.maxTransferConfigured)
		}
	}
	gs.lastFingerprint = ""
	return nil
}

// unmarshalUseNumber decodes like json.Unmarshal (one JSON value, nothing after
// it) but leaves numbers in interface{} values as json.Number, so their text is
// kept exactly. Typed fields (*big.Int, float64, uint64) decode as before.
func unmarshalUseNumber(data []byte, v interface{}) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("unexpected data after the JSON value")
	}
	return nil
}
