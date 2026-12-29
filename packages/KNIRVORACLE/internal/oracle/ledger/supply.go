package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
)

// ErrStaleSupplyCap means the ledger's genesis max supply differs from the cap
// this binary is configured with. T-932 (OQ-1321 B): a ledger still on an old cap
// must never be treated as the new network. The Oracle flags it degraded.
var ErrStaleSupplyCap = errors.New("ledger: genesis max supply differs from the configured cap")

// CheckSupplyCap compares the replayed genesis max supply with the configured
// cap as integers, so the decimal spelling cannot cause a false match or miss.
func CheckSupplyCap(s *State, configuredMax string) error {
	if s == nil {
		return errors.New("ledger: nil state in supply cap check")
	}
	ledgerMax, ok := new(big.Int).SetString(s.MaxSupply, 10)
	if !ok {
		return fmt.Errorf("ledger: ledger max supply %q is not a decimal integer", s.MaxSupply)
	}
	configured, ok := new(big.Int).SetString(configuredMax, 10)
	if !ok {
		return fmt.Errorf("ledger: configured max supply %q is not a decimal integer", configuredMax)
	}
	if ledgerMax.Cmp(configured) != 0 {
		return fmt.Errorf("%w: ledger %s, configured %s", ErrStaleSupplyCap, ledgerMax, configured)
	}
	return nil
}

// SupplyReport is the issued-versus-burned view of a ledger, in base units.
//
//	Issued   = genesis initial supply + every token_mint
//	Burned   = Issued - Current (every path that shrinks TotalSupply)
//	Explicit = burns named by token_burn and token_fee records
//	Other    = Burned - Explicit (burns made by capture/settle records)
type SupplyReport struct {
	Genesis  string `json:"genesis"`
	Minted   string `json:"minted"`
	Issued   string `json:"issued"`
	Burned   string `json:"burned"`
	Explicit string `json:"explicit_burns"`
	Other    string `json:"other_burns"`
	Current  string `json:"current"`
	MaxCap   string `json:"max_supply"`
}

// BuildSupplyReport replays the records and returns the supply accounting.
// It reads records only; it never writes the log.
func BuildSupplyReport(records []Record) (SupplyReport, error) {
	state, err := Replay(records)
	if err != nil {
		return SupplyReport{}, err
	}
	minted := new(big.Int)
	explicit := new(big.Int)
	for _, r := range records {
		switch r.Kind {
		case KindTokenMint:
			var m TokenMint
			if err := json.Unmarshal(r.Payload, &m); err != nil {
				return SupplyReport{}, fmt.Errorf("token_mint seq %d: %w", r.Seq, err)
			}
			if err := addBig(minted, m.Amount); err != nil {
				return SupplyReport{}, fmt.Errorf("token_mint seq %d: %w", r.Seq, err)
			}
		case KindTokenBurn:
			var b TokenBurn
			if err := json.Unmarshal(r.Payload, &b); err != nil {
				return SupplyReport{}, fmt.Errorf("token_burn seq %d: %w", r.Seq, err)
			}
			if err := addBig(explicit, b.Amount); err != nil {
				return SupplyReport{}, fmt.Errorf("token_burn seq %d: %w", r.Seq, err)
			}
		case KindTokenFee:
			var f TokenFee
			if err := json.Unmarshal(r.Payload, &f); err != nil {
				return SupplyReport{}, fmt.Errorf("token_fee seq %d: %w", r.Seq, err)
			}
			if err := addBig(explicit, f.Burn); err != nil {
				return SupplyReport{}, fmt.Errorf("token_fee seq %d: %w", r.Seq, err)
			}
		}
	}

	genesis, err := parseBig("genesis initial supply", state.InitialSupply)
	if err != nil {
		return SupplyReport{}, err
	}
	current, err := parseBig("total supply", state.TotalSupply)
	if err != nil {
		return SupplyReport{}, err
	}
	issued := new(big.Int).Add(genesis, minted)
	burned := new(big.Int).Sub(issued, current)
	if burned.Sign() < 0 {
		return SupplyReport{}, fmt.Errorf("ledger: total supply %s exceeds issued %s", current, issued)
	}
	other := new(big.Int).Sub(burned, explicit)
	if other.Sign() < 0 {
		return SupplyReport{}, fmt.Errorf("ledger: explicit burns %s exceed total burned %s", explicit, burned)
	}
	return SupplyReport{
		Genesis:  genesis.String(),
		Minted:   minted.String(),
		Issued:   issued.String(),
		Burned:   burned.String(),
		Explicit: explicit.String(),
		Other:    other.String(),
		Current:  current.String(),
		MaxCap:   state.MaxSupply,
	}, nil
}

func parseBig(what, v string) (*big.Int, error) {
	n, ok := new(big.Int).SetString(v, 10)
	if !ok {
		return nil, fmt.Errorf("ledger: %s %q is not a decimal integer", what, v)
	}
	return n, nil
}

func addBig(acc *big.Int, v string) error {
	n, err := parseBig("amount", v)
	if err != nil {
		return err
	}
	acc.Add(acc, n)
	return nil
}
