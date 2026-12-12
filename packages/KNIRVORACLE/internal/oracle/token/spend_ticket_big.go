package token

// Q506 T1: the spend-ticket max spend as a decimal string of BASE UNITS.
//
// The old request field max_spend_nrn is a uint64 read as BASE UNITS (1 NRN =
// 10^Decimals() base units, 10^18 today), despite its name. A uint64 holds at most
// 2^64-1 = 18446744073709551615 base units (about 18.4 NRN), so a larger ask needs
// the new field max_spend_base_units: a decimal string, parsed as a big.Int.
//
// Rules (fail closed on every doubt):
//   - one field present: its value is the max spend;
//   - both present: they must be equal, otherwise the request is REFUSED;
//   - neither present: nil, and the issuer refuses it as a shape error (max spend
//     must be positive);
//   - the string must be plain digits, no sign, space, exponent, hex or leading
//     zero (except the single "0"), at most 78 digits (2^256 has 78): anything else
//     is a shape error.
//
// LIMIT (SDK, held): the signed knirvsigning.ResourceTicket carries MaxSpendNRN as
// a uint64 inside the signed bytes. A ticket above 2^64-1 base units cannot be
// signed until the SDK type is widened, so IssueSpendTicketBig refuses it with
// ErrSpendTicketFieldWidth (nothing is signed, never silently capped).

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// maxSpendDecimalDigits bounds the length of the decimal string (2^256 has 78
// digits); a longer string is refused before it is parsed.
const maxSpendDecimalDigits = 78

// ErrSpendTicketFieldWidth is returned when the max spend does not fit the signed
// ticket's uint64 field. The request is well formed; this build cannot sign it.
var ErrSpendTicketFieldWidth = errors.New("spend ticket: max spend does not fit the signed ticket's uint64 field")

// ResolveSpendTicketMaxSpend turns the two request fields into one max spend in
// base units. legacy is the old max_spend_nrn (nil when absent); decimal is
// max_spend_base_units (nil when absent; an explicit empty string is malformed).
// It returns nil when neither is present.
func ResolveSpendTicketMaxSpend(legacy *uint64, decimal *string) (*big.Int, error) {
	var fromString *big.Int
	if decimal != nil {
		v, err := parseSpendDecimal(*decimal)
		if err != nil {
			return nil, fmt.Errorf("%w: max_spend_base_units %v", ErrSpendTicketShape, err)
		}
		fromString = v
	}
	var fromLegacy *big.Int
	if legacy != nil {
		fromLegacy = new(big.Int).SetUint64(*legacy)
	}
	switch {
	case fromString != nil && fromLegacy != nil:
		if fromString.Cmp(fromLegacy) != 0 {
			return nil, fmt.Errorf("%w: max_spend_nrn and max_spend_base_units disagree", ErrSpendTicketShape)
		}
		return fromString, nil
	case fromString != nil:
		return fromString, nil
	default:
		return fromLegacy, nil
	}
}

// parseSpendDecimal parses a canonical non-negative decimal string.
func parseSpendDecimal(s string) (*big.Int, error) {
	switch {
	case s == "":
		return nil, errors.New("is empty")
	case len(s) > maxSpendDecimalDigits:
		return nil, fmt.Errorf("has more than %d digits", maxSpendDecimalDigits)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return nil, errors.New("must be a plain decimal string of digits")
		}
	}
	if len(s) > 1 && s[0] == '0' {
		return nil, errors.New("must not have leading zeros")
	}
	v, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return nil, errors.New("is not a decimal number")
	}
	return v, nil
}

// IssueSpendTicketBig is IssueSpendTicket with the max spend given as a big.Int of
// base units (req.MaxSpendNRN is ignored and set from maxSpendBaseUnits). nil and
// zero are shape errors (as a zero MaxSpendNRN is in IssueSpendTicket); a negative
// value is a shape error; a value above 2^64-1 is ErrSpendTicketFieldWidth. All
// refusals happen before the hold is read and before anything is signed.
func (n *NRN) IssueSpendTicketBig(ctx context.Context, signer knirvsigning.RemoteSigner, chainID string, rootEpoch uint64, holdID string, req knirvsigning.ResourceTicket, maxSpendBaseUnits *big.Int, now time.Time, ttl time.Duration) (knirvsigning.ResourceTicketRecord, error) {
	var none knirvsigning.ResourceTicketRecord
	req.MaxSpendNRN = 0
	if maxSpendBaseUnits != nil {
		switch {
		case maxSpendBaseUnits.Sign() < 0:
			return none, fmt.Errorf("%w: max spend is negative", ErrSpendTicketShape)
		case !maxSpendBaseUnits.IsUint64():
			return none, fmt.Errorf("%w (%d bits)", ErrSpendTicketFieldWidth, maxSpendBaseUnits.BitLen())
		}
		req.MaxSpendNRN = maxSpendBaseUnits.Uint64()
	}
	return n.IssueSpendTicket(ctx, signer, chainID, rootEpoch, holdID, req, now, ttl)
}
