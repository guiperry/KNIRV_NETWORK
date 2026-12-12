package stemgrant

// S5-1b: hosting-tier caps (owner answer Q502; default ceiling Q504/Q505).
//
// TWO tiers only: KNIRV-hosted, and everything else (self-run and third-party
// merged). WORKING NAMES: the constants below are the same strings as the
// two values of S5-1a v3 (dveevidence/hosting_scope.go: knirv_hosted /
// everything_else). The two are independent definitions in two modules with no
// import between them; the S5-1c wiring unit should add one test tying the
// strings together (V_TIER_NAMES_S5_t2f.md).
//
// The tier is NEVER read from the Stem, the grant or a bind request. Callers pass
// it from a server-side source only: the KNIRV-run registry at bind time, or a
// host attestation signed by the KNIRV issuer key and verified through the
// KeyResolver seam. Until that issuer key exists, attestation verification fails
// closed, so every Stem is TierEverythingElse. This file has no key, no signing
// and no verification: it only maps a tier that is already trusted to its caps.
//
// Amounts: 1 NRN = 10^18 base units (NRN has 18 decimals,
// KNIRVORACLE internal/oracle/token/nrn.go:240; Q505). 100 NRN is 10^20 and does
// NOT fit a uint64 (max about 1.8*10^19), so spend is carried as *big.Int base
// units and the config carries WHOLE NRN, converted at comparison time.
//
// HARD LINES for the S5-1c wiring (this unit wires nothing):
//   - N2: ParseHostingTier of a string a Stem (or anything a Stem influences)
//     supplied MUST NEVER be used to obtain a tier. A Stem can send the exact
//     string "knirv_hosted". The tier comes ONLY from the result of
//     VerifyHostAttestation (or the KNIRV-run registry) on the server side;
//     ParseHostingTier is for trusted config/registry values only.
//   - N3: the end-to-end case "an unattested Stem, or any Stem while no issuer key
//     exists, WORKS under the default 100 NRN ceiling and never gets memory or
//     adapter" belongs to the wiring unit's tests; here it holds by construction
//     (anything that is not exactly knirv_hosted is everything_else).
//   - N6: a consumer that derives a tier ceiling from an allowance (for example the
//     Oracle's starter allowance) must use BASE UNITS on both sides (1 NRN = 10^18).
//
// The grant is not touched (adding fields would change its canonical bytes,
// Q453): a caller describes what a connection asks for in a TierRequest.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
)

// NRNDecimals is the number of decimals of NRN (1 NRN = 10^NRNDecimals base units).
const NRNDecimals = 18

// BaseUnitsPerNRN returns 10^18 as a fresh *big.Int.
func BaseUnitsPerNRN() *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(NRNDecimals), nil)
}

// NRNToBaseUnits converts whole NRN to base units without overflow.
func NRNToBaseUnits(nrn uint64) *big.Int {
	return new(big.Int).Mul(new(big.Int).SetUint64(nrn), BaseUnitsPerNRN())
}

// HostingTier says where a Stem runs, as known to KNIRV.
type HostingTier string

const (
	// TierKnirvHosted is a Stem KNIRV hosts itself.
	TierKnirvHosted HostingTier = "knirv_hosted"
	// TierEverythingElse is every other Stem: self-run and third-party alike.
	TierEverythingElse HostingTier = "everything_else"
)

// ParseHostingTier maps a string to a tier. Only the exact string "knirv_hosted"
// is KNIRV-hosted; an empty, unknown or differently cased value is
// TierEverythingElse (fail closed).
func ParseHostingTier(s string) HostingTier {
	if HostingTier(s) == TierKnirvHosted {
		return TierKnirvHosted
	}
	return TierEverythingElse
}

// DefaultEverythingElseMaxSpendNRN is the spend ceiling PER GRANT of the
// everything-else tier, in WHOLE NRN, when the config does not set one: 100 NRN
// (owner rule Q504, unit corrected by Q505: 1 NRN = 10^18 base units, so the
// ceiling is 100 * 10^18 = 10^20 base units). It is built in: no feature waits on
// an owner value, and a Stem with no attestation or no issuer key still works
// under it. The config key overrides it; an explicit 0 refuses all spend.
const DefaultEverythingElseMaxSpendNRN uint64 = 100

// TierConfig carries the configurable numbers. The zero value (nothing set) is
// the default ceiling. A pointer tells "absent" (nil: the default) from an
// EXPLICIT 0, which stays 0 and refuses all spend (fail closed).
type TierConfig struct {
	// EverythingElseMaxSpendNRN is the spend ceiling of the everything-else tier in
	// WHOLE NRN (not base units). nil = DefaultEverythingElseMaxSpendNRN.
	EverythingElseMaxSpendNRN *uint64 `json:"everything_else_max_spend_nrn,omitempty"`
}

// ParseTierConfig reads the tier section of a config file (JSON). An absent key
// leaves the default; an explicit value (including 0) wins. Unknown keys, a
// negative, fractional or too-large number (above uint64), a string, a DUPLICATED
// key, or trailing data are errors (the caller must then refuse the config, not
// guess). A JSON null for the key, or null as the whole document, means nothing is
// set: the default applies.
func ParseTierConfig(data []byte) (TierConfig, error) {
	fail := func(format string, args ...any) (TierConfig, error) {
		return TierConfig{}, fmt.Errorf("stemgrant: tier config: "+format, args...)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return fail("%v", err)
	}
	var c TierConfig
	switch d := tok.(type) {
	case nil: // the whole document is null: nothing set, the default applies
	case json.Delim:
		if d != '{' {
			return fail("want an object")
		}
		seen := map[string]bool{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return fail("%v", err)
			}
			key, _ := kt.(string)
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return fail("%v", err)
			}
			// A duplicated key is refused (fail closed): which value is meant is unclear.
			if seen[key] {
				return fail("duplicate key %q", key)
			}
			seen[key] = true
			if key != "everything_else_max_spend_nrn" {
				return fail("unknown key %q", key)
			}
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				continue // null = absent = the default
			}
			var v uint64
			if err := json.Unmarshal(raw, &v); err != nil {
				return fail("everything_else_max_spend_nrn: %v", err)
			}
			c.EverythingElseMaxSpendNRN = &v
		}
		if _, err := dec.Token(); err != nil { // the closing brace
			return fail("%v", err)
		}
	default:
		return fail("want an object")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fail("trailing data")
	}
	return c, nil
}

// EverythingElseCeilingNRN returns the effective ceiling in whole NRN: the
// explicit value when set (0 included), otherwise the default.
func (c TierConfig) EverythingElseCeilingNRN() uint64 {
	if c.EverythingElseMaxSpendNRN == nil {
		return DefaultEverythingElseMaxSpendNRN
	}
	return *c.EverythingElseMaxSpendNRN
}

// Caps is what a tier allows on top of whatever the grant itself allows.
type Caps struct {
	MemoryAccess  bool
	AdapterAccess bool
	// SpendUncapped is true when the tier adds no spend ceiling of its own (the
	// grant's own cap still applies). When false, MaxSpendBaseUnits is the ceiling.
	SpendUncapped     bool
	MaxSpendBaseUnits *big.Int // nil when SpendUncapped
	// ClaimsTEE says whether a Stem of this tier may claim a TEE.
	ClaimsTEE bool
}

// CapsFor returns the caps of a tier. An unknown tier is TierEverythingElse.
func CapsFor(tier HostingTier, cfg TierConfig) Caps {
	if tier == TierKnirvHosted {
		return Caps{MemoryAccess: true, AdapterAccess: true, SpendUncapped: true, ClaimsTEE: true}
	}
	return Caps{MaxSpendBaseUnits: NRNToBaseUnits(cfg.EverythingElseCeilingNRN())}
}

// TierRequest is what a connection asks for. It is separate from the grant on
// purpose (the grant's canonical bytes do not change).
type TierRequest struct {
	Memory  bool
	Adapter bool
	// SpendBaseUnits is the requested spend in base units (1 NRN = 10^18). nil
	// means no spend. A negative value is invalid and refused.
	SpendBaseUnits *big.Int
	ClaimsTEE      bool
}

// Refusals returned by WithinTier.
var (
	ErrTierMemory   = errors.New("stemgrant: tier does not allow memory access")
	ErrTierAdapter  = errors.New("stemgrant: tier does not allow adapter access")
	ErrTierSpend    = errors.New("stemgrant: requested spend is above the tier ceiling")
	ErrTierTEE      = errors.New("stemgrant: tier may not claim a TEE")
	ErrTierBadSpend = errors.New("stemgrant: requested spend is negative")
)

// WithinTier refuses a request that asks for more than the tier allows. tier
// MUST come from a server-side source; a tier a Stem claimed for itself must be
// dropped by the caller before this call (an unknown value counts as
// TierEverythingElse here). Spend is compared as big integers, so any size is
// handled without overflow.
func WithinTier(tier HostingTier, req TierRequest, cfg TierConfig) error {
	c := CapsFor(tier, cfg)
	if req.SpendBaseUnits != nil && req.SpendBaseUnits.Sign() < 0 {
		return ErrTierBadSpend
	}
	switch {
	case req.Memory && !c.MemoryAccess:
		return ErrTierMemory
	case req.Adapter && !c.AdapterAccess:
		return ErrTierAdapter
	case req.ClaimsTEE && !c.ClaimsTEE:
		return ErrTierTEE
	case !c.SpendUncapped && req.SpendBaseUnits != nil && req.SpendBaseUnits.Cmp(c.MaxSpendBaseUnits) > 0:
		return ErrTierSpend
	}
	return nil
}
