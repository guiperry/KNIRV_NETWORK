package tunnel

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"testing"
)

// Q509 / Q484: the price table. Every amount is NRN BASE UNITS (18 decimals).

func TestEmptyPriceTableMeansCostZeroEverywhere(t *testing.T) {
	var nilTable *PriceTable
	empties := map[string]*PriceTable{"nil": nilTable, "zero value": {}}
	for name, in := range map[string]string{"empty input": "", "blank": "  \n", "empty object": "{}", "empty list": `{"prices":[]}`} {
		p, err := LoadPriceTable([]byte(in))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		empties["loaded "+name] = p
	}
	for name, p := range empties {
		for _, rc := range [][2]string{{"knirv://a", "invoke"}, {"", ""}, {"x", "y"}} {
			if got, err := p.Lookup(rc[0], rc[1]); err != nil || got != 0 {
				t.Errorf("%s: Lookup%v = %d, %v; want 0, nil (no metered route until a price is set)", name, rc, got, err)
			}
		}
		if got, err := p.PriceFunc()("knirv://a", "invoke"); err != nil || got != 0 {
			t.Errorf("%s: PriceFunc = %d, %v", name, got, err)
		}
	}
}

func TestPriceTableNamedPricesAndUnnamedAreDenied(t *testing.T) {
	p, err := LoadPriceTable([]byte(`{"prices":[
		{"resource":"knirv://a","action":"invoke","base_units":"1000"},
		{"resource":"knirv://a","action":"read","base_units":"0"},
		{"resource":"knirv://b","action":"invoke","base_units":"18446744073709551615"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[[2]string]uint64{
		{"knirv://a", "invoke"}: 1000,
		{"knirv://a", "read"}:   0, // an explicit free route
		{"knirv://b", "invoke"}: math.MaxUint64,
	} {
		if got, err := p.Lookup(k[0], k[1]); err != nil || got != want {
			t.Errorf("Lookup%v = %d, %v; want %d", k, got, err, want)
		}
	}
	// A non-empty table prices only what it names: anything else is denied, not free.
	for _, k := range [][2]string{{"knirv://a", "delete"}, {"knirv://c", "invoke"}, {"", ""}} {
		if got, err := p.Lookup(k[0], k[1]); !errors.Is(err, ErrPriceNotSet) || got != 0 {
			t.Errorf("Lookup%v = %d, %v; want ErrPriceNotSet", k, got, err)
		}
	}
}

func TestPriceTableAmountsAreBaseUnitsAndNeverWrap(t *testing.T) {
	oneNRN := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil) // 1 NRN in base units
	p, err := LoadPriceTable([]byte(fmt.Sprintf(`{"prices":[{"resource":"r","action":"a","base_units":%q}]}`, oneNRN.String())))
	if err != nil {
		t.Fatalf("1 NRN (10^18 base units) fits uint64: %v", err)
	}
	if got, _ := p.Lookup("r", "a"); new(big.Int).SetUint64(got).Cmp(oneNRN) != 0 {
		t.Fatalf("1 NRN = %d base units, want %s", got, oneNRN)
	}
	nineteen := new(big.Int).Mul(big.NewInt(19), oneNRN) // 19 NRN > 2^64-1
	for name, v := range map[string]string{
		"2^64":   "18446744073709551616",
		"19 NRN": nineteen.String(),
	} {
		_, err := LoadPriceTable([]byte(fmt.Sprintf(`{"prices":[{"resource":"r","action":"a","base_units":%q}]}`, v)))
		if !errors.Is(err, ErrPriceTooLarge) {
			t.Errorf("%s: got %v, want ErrPriceTooLarge (the signed ticket field is uint64)", name, err)
		}
	}
}

func TestPriceTableRefusesBadEntriesAndSyntax(t *testing.T) {
	entry := func(r, a, v string) string {
		return fmt.Sprintf(`{"prices":[{"resource":%q,"action":%q,"base_units":%q}]}`, r, a, v)
	}
	for name, in := range map[string]string{
		"empty resource": entry("", "a", "1"),
		"empty action":   entry("r", "", "1"),
		"empty amount":   entry("r", "a", ""),
		"negative":       entry("r", "a", "-1"),
		"plus sign":      entry("r", "a", "+1"),
		"leading zero":   entry("r", "a", "01"),
		"space":          entry("r", "a", " 1"),
		"fraction":       entry("r", "a", "1.5"),
		"exponent":       entry("r", "a", "1e3"),
		"hex":            entry("r", "a", "0x10"),
		"letters":        entry("r", "a", "abc"),
		"21 digits":      entry("r", "a", strings.Repeat("1", 21)),
		"duplicate":      `{"prices":[{"resource":"r","action":"a","base_units":"1"},{"resource":"r","action":"a","base_units":"2"}]}`,
	} {
		if _, err := LoadPriceTable([]byte(in)); !errors.Is(err, ErrPriceEntry) {
			t.Errorf("%s: got %v, want ErrPriceEntry", name, err)
		}
	}
	for name, in := range map[string]string{
		"unknown field": `{"prices":[],"extra":1}`,
		"number amount": `{"prices":[{"resource":"r","action":"a","base_units":5}]}`,
		"trailing":      `{"prices":[]} {}`,
		"not json":      `nope`,
	} {
		if _, err := LoadPriceTable([]byte(in)); !errors.Is(err, ErrPriceTableSyntax) {
			t.Errorf("%s: got %v, want ErrPriceTableSyntax", name, err)
		}
	}
	if _, err := LoadPriceTable([]byte(`{"prices":[],"pad":"` + strings.Repeat("x", 257<<10) + `"}`)); !errors.Is(err, ErrPriceTableSyntax) {
		t.Errorf("too large: got %v", err)
	}
}
