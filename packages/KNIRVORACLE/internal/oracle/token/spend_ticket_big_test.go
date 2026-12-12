package token

import (
	"context"
	"errors"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

func u64p(v uint64) *uint64 { return &v }
func strp(s string) *string { return &s }

// baseUnitsOf returns whole*10^decimals as a big.Int. The scale comes from the
// token's Decimals(), never from a literal.
func baseUnitsOf(whole int64, decimals uint8) *big.Int {
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
	return new(big.Int).Mul(big.NewInt(whole), scale)
}

func TestResolveSpendTicketMaxSpendRules(t *testing.T) {
	env := newBondTestEnv(t)
	dec := env.nrn.Decimals()
	nrn19 := baseUnitsOf(19, dec)
	two64 := new(big.Int).Add(new(big.Int).SetUint64(math.MaxUint64), big.NewInt(1))

	ok := []struct {
		name   string
		legacy *uint64
		str    *string
		want   string // "" = nil result
	}{
		{"neither present", nil, nil, ""},
		{"legacy only", u64p(10), nil, "10"},
		{"string only", nil, strp("10"), "10"},
		{"both agree", u64p(10), strp("10"), "10"},
		{"legacy zero only", u64p(0), nil, "0"},
		{"string zero only", nil, strp("0"), "0"},
		{"both zero", u64p(0), strp("0"), "0"},
		{"legacy max uint64", u64p(math.MaxUint64), nil, new(big.Int).SetUint64(math.MaxUint64).String()},
		{"both max uint64 agree", u64p(math.MaxUint64), strp(new(big.Int).SetUint64(math.MaxUint64).String()), new(big.Int).SetUint64(math.MaxUint64).String()},
		{"string 2^64 parses", nil, strp(two64.String()), two64.String()},
		{"string 19 NRN parses", nil, strp(nrn19.String()), nrn19.String()},
	}
	for _, c := range ok {
		got, err := ResolveSpendTicketMaxSpend(c.legacy, c.str)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		switch {
		case c.want == "" && got != nil:
			t.Errorf("%s: got %s, want nil", c.name, got)
		case c.want != "" && (got == nil || got.String() != c.want):
			t.Errorf("%s: got %v, want %s", c.name, got, c.want)
		}
	}

	bad := []struct {
		name   string
		legacy *uint64
		str    *string
	}{
		{"disagree 10 vs 11", u64p(10), strp("11")},
		{"explicit legacy zero vs 5", u64p(0), strp("5")},
		{"legacy 5 vs explicit zero string", u64p(5), strp("0")},
		{"legacy max vs 2^64", u64p(math.MaxUint64), strp(two64.String())},
		{"empty string", nil, strp("")},
		{"letters", nil, strp("abc")},
		{"negative", nil, strp("-1")},
		{"plus sign", nil, strp("+5")},
		{"leading space", nil, strp(" 5")},
		{"trailing space", nil, strp("5 ")},
		{"hex", nil, strp("0x10")},
		{"exponent", nil, strp("1e3")},
		{"leading zero", nil, strp("01")},
		{"double zero", nil, strp("00")},
		{"fraction", nil, strp("1.5")},
		{"unicode digits", nil, strp("١٢")},
		{"79 digits", nil, strp(strings.Repeat("9", maxSpendDecimalDigits+1))},
	}
	for _, c := range bad {
		got, err := ResolveSpendTicketMaxSpend(c.legacy, c.str)
		if !errors.Is(err, ErrSpendTicketShape) || got != nil {
			t.Errorf("%s: got %v, %v; want nil and ErrSpendTicketShape", c.name, got, err)
		}
	}
	// 78 digits is inside the length bound and parses (the signed field still refuses it).
	if v, err := ResolveSpendTicketMaxSpend(nil, strp(strings.Repeat("9", maxSpendDecimalDigits))); err != nil || v == nil {
		t.Errorf("78 digits: %v, %v", v, err)
	}
}

// The 18/19 NRN boundary: a uint64 of base units tops out below 19 NRN, so 18 NRN
// reaches the hold check and 19 NRN is refused with ErrSpendTicketFieldWidth before
// the hold is read and before anything is signed. The hold is unknown on purpose:
// an error that names the hold proves the width gate was passed.
func TestIssueSpendTicketBigBoundary18And19NRN(t *testing.T) {
	env := newBondTestEnv(t)
	dec := env.nrn.Decimals()
	signer := newCountingSigner(t)
	ctx := context.Background()
	now := time.Now()
	unknown := spendHoldID("conn-big-none")
	issue := func(v *big.Int) error {
		_, err := env.nrn.IssueSpendTicketBig(ctx, signer, ritChain, spendTicketEpoch, unknown, spendTicketRequest(0), v, now, time.Minute)
		return err
	}

	if err := issue(baseUnitsOf(18, dec)); !errors.Is(err, ErrSpendHoldUnknown) {
		t.Fatalf("18 NRN: %v, want the hold lookup (ErrSpendHoldUnknown): it fits the signed field", err)
	}
	for name, v := range map[string]*big.Int{
		"19 NRN":  baseUnitsOf(19, dec),
		"100 NRN": baseUnitsOf(100, dec),
		"2^64":    new(big.Int).Add(new(big.Int).SetUint64(math.MaxUint64), big.NewInt(1)),
		"2^4096":  new(big.Int).Lsh(big.NewInt(1), 4096),
	} {
		if err := issue(v); !errors.Is(err, ErrSpendTicketFieldWidth) {
			t.Errorf("%s: %v, want ErrSpendTicketFieldWidth", name, err)
		}
	}
	if err := issue(new(big.Int).SetUint64(math.MaxUint64)); !errors.Is(err, ErrSpendHoldUnknown) {
		t.Fatalf("2^64-1: %v, want the hold lookup", err)
	}
	if signer.signs != 0 {
		t.Fatalf("root signer called %d times for refused or unknown-hold requests", signer.signs)
	}
}

func TestIssueSpendTicketBigRefusesNilZeroAndNegative(t *testing.T) {
	env := newBondTestEnv(t)
	signer := newCountingSigner(t)
	holdID := env.openSpendHold(t, "conn-big-shape", 1_000, time.Now().Add(time.Hour))
	for name, v := range map[string]*big.Int{"nil": nil, "zero": big.NewInt(0), "negative": big.NewInt(-5)} {
		// The request's own MaxSpendNRN must not rescue the call.
		_, err := env.nrn.IssueSpendTicketBig(context.Background(), signer, ritChain, spendTicketEpoch, holdID, spendTicketRequest(10), v, time.Now(), time.Minute)
		if !errors.Is(err, ErrSpendTicketShape) {
			t.Errorf("%s: %v, want ErrSpendTicketShape", name, err)
		}
	}
	if signer.signs != 0 {
		t.Fatalf("root signer called %d times for refused requests", signer.signs)
	}
}

// For a value that fits, the Big path signs exactly the ticket the uint64 path
// signs, and the hold's remainder still bounds it (refused, never capped).
func TestIssueSpendTicketBigSignsLikeTheUint64Path(t *testing.T) {
	env := newBondTestEnv(t)
	signer := newCountingSigner(t)
	holdID := env.openSpendHold(t, "conn-big-ok", 1_000, time.Now().Add(time.Hour))
	now := time.Now()
	ctx := context.Background()

	rec, err := env.nrn.IssueSpendTicketBig(ctx, signer, ritChain, spendTicketEpoch, holdID, spendTicketRequest(7), big.NewInt(600), now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Ticket.MaxSpendNRN != 600 {
		t.Fatalf("ticket max spend = %d, want 600 (the argument, not the request's 7)", rec.Ticket.MaxSpendNRN)
	}
	if err := knirvsigning.VerifyResourceTicket(rec, [][]byte{signer.PublicKey()}, ritChain, spendTicketEpoch, now); err != nil {
		t.Fatalf("ticket does not verify: %v", err)
	}
	before := signer.signs
	if _, err := env.nrn.IssueSpendTicketBig(ctx, signer, ritChain, spendTicketEpoch, holdID, spendTicketRequest(0), big.NewInt(1_001), now, time.Minute); !errors.Is(err, ErrSpendTicketOverHold) {
		t.Fatalf("above the remainder: %v, want ErrSpendTicketOverHold", err)
	}
	if signer.signs != before {
		t.Fatal("root signer was called for a request above the remainder")
	}
}
