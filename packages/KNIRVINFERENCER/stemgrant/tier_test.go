package stemgrant

import (
	"errors"
	"math"
	"math/big"
	"reflect"
	"strings"
	"testing"
)

func TestEverythingElseNeverGetsMemory(t *testing.T) {
	for _, tier := range []HostingTier{TierEverythingElse, "", "bogus", "self_run", "third_party", "KNIRV_HOSTED"} {
		if err := WithinTier(tier, TierRequest{Memory: true}, ceilingCfg(1<<60)); !errors.Is(err, ErrTierMemory) {
			t.Fatalf("tier %q + memory: got %v, want ErrTierMemory", tier, err)
		}
	}
}

func TestEverythingElseNeverGetsAdapter(t *testing.T) {
	for _, tier := range []HostingTier{TierEverythingElse, "", "bogus"} {
		if err := WithinTier(tier, TierRequest{Adapter: true}, ceilingCfg(1<<60)); !errors.Is(err, ErrTierAdapter) {
			t.Fatalf("tier %q + adapter: got %v, want ErrTierAdapter", tier, err)
		}
	}
}

func TestEverythingElseNeverClaimsTEE(t *testing.T) {
	if err := WithinTier(TierEverythingElse, TierRequest{ClaimsTEE: true}, TierConfig{}); !errors.Is(err, ErrTierTEE) {
		t.Fatalf("got %v, want ErrTierTEE", err)
	}
}

func ceilingCfg(nrn uint64) TierConfig { return TierConfig{EverythingElseMaxSpendNRN: &nrn} }

func spend(s string) *big.Int {
	v, ok := new(big.Int).SetString(s, 10)
	if !ok {
		panic("bad test number " + s)
	}
	return v
}

func nrnPlus(nrn uint64, extra int64) *big.Int {
	return new(big.Int).Add(NRNToBaseUnits(nrn), big.NewInt(extra))
}

func TestScaleIs18Decimals(t *testing.T) {
	if BaseUnitsPerNRN().String() != "1000000000000000000" || NRNDecimals != 18 {
		t.Fatalf("1 NRN = %s base units, want 10^18", BaseUnitsPerNRN())
	}
	if NRNToBaseUnits(100).String() != "100000000000000000000" {
		t.Fatalf("100 NRN = %s", NRNToBaseUnits(100))
	}
	if NRNToBaseUnits(100).IsUint64() {
		t.Fatal("100 NRN must not fit a uint64: the amount type must be big")
	}
}

func TestSpendAboveCeilingRefusedAtCeilingAllowed(t *testing.T) {
	cfg := ceilingCfg(100)
	if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: nrnPlus(100, 1)}, cfg); !errors.Is(err, ErrTierSpend) {
		t.Fatalf("100 NRN + 1 base unit: got %v, want ErrTierSpend", err)
	}
	for _, v := range []*big.Int{nil, big.NewInt(0), big.NewInt(1), NRNToBaseUnits(1), nrnPlus(100, -1), NRNToBaseUnits(100)} {
		if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: v}, cfg); err != nil {
			t.Fatalf("spend %v within 100 NRN: %v", v, err)
		}
	}
}

// 2^64 base units is only about 18.4 NRN, BELOW the 100 NRN default ceiling (10^20
// base units), so it is allowed under the default; values must exceed 10^20 to be
// refused. This test pins both sides, at and beyond the uint64 range.
func TestHugeSpendRefusedCleanly(t *testing.T) {
	two64 := new(big.Int).Lsh(big.NewInt(1), 64)
	pow := func(bits uint) *big.Int { return new(big.Int).Lsh(big.NewInt(1), bits) }
	plus := func(v *big.Int, n int64) *big.Int { return new(big.Int).Add(v, big.NewInt(n)) }
	mul := func(k int64, v *big.Int) *big.Int { return new(big.Int).Mul(big.NewInt(k), v) }

	// REFUSED under the default ceiling (10^20): all exceed it, none panics, none wraps.
	refused := map[string]*big.Int{
		"2^67 (1.47e20)":              pow(67),
		"2^128":                       pow(128),
		"2^4096":                      pow(4096),
		"100 NRN x 10^18 (10^38)":     new(big.Int).Mul(NRNToBaseUnits(100), BaseUnitsPerNRN()),
		"2^70 + 5 (low 64 bits = 5)":  plus(pow(70), 5),
		"6 x 2^64 (low 64 bits = 0)":  mul(6, two64),
		"2^128 + 1 (low 64 bits = 1)": plus(pow(128), 1),
		"2^4096 + 7":                  plus(pow(4096), 7),
	}
	for name, v := range refused {
		if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: v}, TierConfig{}); !errors.Is(err, ErrTierSpend) {
			t.Fatalf("%s (%d bits): got %v, want ErrTierSpend", name, v.BitLen(), err)
		}
	}
	// ALLOWED under the default: above the uint64 range is not by itself a reason to refuse.
	allowed := map[string]*big.Int{
		"2^64 (about 18.4 NRN)":   two64,
		"2^64 + 5":                plus(two64, 5),
		"5 x 2^64 (about 92 NRN)": mul(5, two64),
		"2^66 (about 73.7 NRN)":   pow(66),
	}
	for name, v := range allowed {
		if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: v}, TierConfig{}); err != nil {
			t.Fatalf("%s is below the 100 NRN default and must be allowed: %v", name, err)
		}
	}
	// With a ceiling of 1 NRN the same 2^64 is refused: the ceiling decides, not the size.
	if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: two64}, ceilingCfg(1)); !errors.Is(err, ErrTierSpend) {
		t.Fatalf("2^64 with a 1 NRN ceiling: got %v, want ErrTierSpend", err)
	}
	// The largest whole-NRN ceiling: exactly at it allowed, one base unit above refused.
	maxCeil := NRNToBaseUnits(math.MaxUint64)
	if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: maxCeil}, ceilingCfg(math.MaxUint64)); err != nil {
		t.Fatalf("spend exactly at the largest ceiling: %v", err)
	}
	if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: plus(maxCeil, 1)}, ceilingCfg(math.MaxUint64)); !errors.Is(err, ErrTierSpend) {
		t.Fatalf("max ceiling + 1: got %v, want ErrTierSpend", err)
	}
	if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: pow(4096)}, ceilingCfg(math.MaxUint64)); !errors.Is(err, ErrTierSpend) {
		t.Fatalf("2^4096 over the largest ceiling: got %v", err)
	}
	// Negative spend is invalid.
	if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: big.NewInt(-1)}, ceilingCfg(100)); !errors.Is(err, ErrTierBadSpend) {
		t.Fatalf("negative spend: got %v", err)
	}
	// Inputs are not modified by the comparison (no aliasing of the caller's big.Int).
	before := new(big.Int).Set(pow(128))
	v := pow(128)
	_ = WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: v}, TierConfig{})
	if v.Cmp(before) != 0 {
		t.Fatal("WithinTier changed the caller's amount")
	}
}

func TestDefaultCeilingIs100NRNWhenUnset(t *testing.T) {
	var cfg TierConfig // nothing set
	if DefaultEverythingElseMaxSpendNRN != 100 {
		t.Fatalf("default = %d NRN, want 100", DefaultEverythingElseMaxSpendNRN)
	}
	if got := CapsFor(TierEverythingElse, cfg).MaxSpendBaseUnits; got.Cmp(NRNToBaseUnits(100)) != 0 || got.String() != "100000000000000000000" {
		t.Fatalf("unset ceiling = %s base units, want 10^20", got)
	}
	if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: NRNToBaseUnits(100)}, cfg); err != nil {
		t.Fatalf("spend at the default ceiling: %v", err)
	}
	if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: nrnPlus(100, 1)}, cfg); !errors.Is(err, ErrTierSpend) {
		t.Fatalf("spend above the default ceiling: got %v", err)
	}
}

func TestConfigOverrideWins(t *testing.T) {
	cfg, err := ParseTierConfig([]byte(`{"everything_else_max_spend_nrn": 42}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.EverythingElseCeilingNRN(); got != 42 {
		t.Fatalf("ceiling = %d NRN, want 42", got)
	}
	if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: nrnPlus(42, 1)}, cfg); !errors.Is(err, ErrTierSpend) {
		t.Fatalf("42 NRN + 1: %v", err)
	}
	if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: NRNToBaseUnits(42)}, cfg); err != nil {
		t.Fatalf("42 NRN at 42: %v", err)
	}
}

func TestAbsentKeyIsDefaultExplicitZeroIsZero(t *testing.T) {
	absent, err := ParseTierConfig([]byte(`{}`))
	if err != nil || absent.EverythingElseMaxSpendNRN != nil || absent.EverythingElseCeilingNRN() != DefaultEverythingElseMaxSpendNRN {
		t.Fatalf("absent key: %+v %v", absent, err)
	}
	zero, err := ParseTierConfig([]byte(`{"everything_else_max_spend_nrn": 0}`))
	if err != nil || zero.EverythingElseMaxSpendNRN == nil || zero.EverythingElseCeilingNRN() != 0 {
		t.Fatalf("explicit 0: %+v %v", zero, err)
	}
	if err := WithinTier(TierEverythingElse, TierRequest{SpendBaseUnits: big.NewInt(1)}, zero); !errors.Is(err, ErrTierSpend) {
		t.Fatalf("explicit 0 must refuse any spend (even 1 base unit): %v", err)
	}
	if err := WithinTier(TierEverythingElse, TierRequest{}, zero); err != nil {
		t.Fatalf("a request that spends nothing: %v", err)
	}
}

func TestParseTierConfigRejectsBadInput(t *testing.T) {
	for _, in := range []string{
		`{"everything_else_max_spend_nrn": -1}`, `{"everything_else_max_spend_nrn": 1.5}`, `{"everything_else_max_spend_nrn": "5"}`,
		`{"everything_else_max_spend_nrn": 18446744073709551616}`, // 2^64: too large, refused cleanly
		`{"everything_else_max_spend_base_units": 1}`,             // the superseded key is unknown now
		`{"other": 1}`, `{} {}`, ``, `nope`,
	} {
		if _, err := ParseTierConfig([]byte(in)); err == nil {
			t.Fatalf("ParseTierConfig(%q) must fail", in)
		}
	}
}

func TestKnirvHostedHasNoExtraCap(t *testing.T) {
	cfg := ceilingCfg(0) // the everything-else ceiling (even 0) must not leak into this tier
	req := TierRequest{Memory: true, Adapter: true, SpendBaseUnits: new(big.Int).Lsh(big.NewInt(1), 200), ClaimsTEE: true}
	if err := WithinTier(TierKnirvHosted, req, cfg); err != nil {
		t.Fatalf("knirv_hosted: %v", err)
	}
}

func TestUnknownTierIsEverythingElse(t *testing.T) {
	cfg := ceilingCfg(5)
	for _, raw := range []string{"", "bogus", "KNIRV_HOSTED", "Knirv_Hosted", " knirv_hosted", "knirv_hosted ", "knirv-hosted", "self_run", "third_party"} {
		tier := ParseHostingTier(raw)
		if tier != TierEverythingElse {
			t.Fatalf("ParseHostingTier(%q) = %q, want everything_else", raw, tier)
		}
		if !reflect.DeepEqual(CapsFor(HostingTier(raw), cfg), CapsFor(TierEverythingElse, cfg)) {
			t.Fatalf("CapsFor(%q) differs from everything_else", raw)
		}
	}
	if ParseHostingTier("knirv_hosted") != TierKnirvHosted {
		t.Fatal("the exact string knirv_hosted must parse to the hosted tier")
	}
}

// A Stem-claimed tier never counts: the API takes the tier only as a typed value
// from the caller's server-side source. A claim arrives as a string, and
// ParseHostingTier of anything but the exact trusted value is everything_else;
// the request struct has no tier field, so a request cannot carry one.
func TestRequestCannotCarryATier(t *testing.T) {
	// The request type has exactly these fields and none names a tier or hosting:
	// adding one (for example a Tier HostingTier) must fail this test.
	want := map[string]bool{"Memory": true, "Adapter": true, "SpendBaseUnits": true, "ClaimsTEE": true}
	rt := reflect.TypeOf(TierRequest{})
	if rt.NumField() != len(want) {
		t.Fatalf("TierRequest has %d fields, want exactly %d", rt.NumField(), len(want))
	}
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if !want[f.Name] {
			t.Fatalf("unexpected TierRequest field %q", f.Name)
		}
		low := strings.ToLower(f.Name)
		if strings.Contains(low, "tier") || strings.Contains(low, "host") || f.Type == reflect.TypeOf(HostingTier("")) {
			t.Fatalf("TierRequest field %q carries a tier", f.Name)
		}
	}
	// And a claimed non-hosted tier does not unlock memory.
	if err := WithinTier(ParseHostingTier("everything_else"), TierRequest{Memory: true}, TierConfig{}); err == nil {
		t.Fatal("a claimed non-hosted tier must not unlock memory")
	}
}

func TestParseTierConfigNullAndDuplicates(t *testing.T) {
	for _, in := range []string{`null`, ` null `, `{"everything_else_max_spend_nrn": null}`, `{}`} {
		c, err := ParseTierConfig([]byte(in))
		if err != nil || c.EverythingElseMaxSpendNRN != nil || c.EverythingElseCeilingNRN() != 100 {
			t.Fatalf("%q: want the default 100 NRN, got %+v %v", in, c, err)
		}
		if got := CapsFor(TierEverythingElse, c).MaxSpendBaseUnits.String(); got != "100000000000000000000" {
			t.Fatalf("%q: ceiling %s base units, want 10^20", in, got)
		}
	}
	// A duplicated key is refused (fail closed), whichever value comes last.
	for _, in := range []string{
		`{"everything_else_max_spend_nrn": 1, "everything_else_max_spend_nrn": 2}`,
		`{"everything_else_max_spend_nrn": 5, "everything_else_max_spend_nrn": null}`,
		`{"everything_else_max_spend_nrn": null, "everything_else_max_spend_nrn": 0}`,
	} {
		if _, err := ParseTierConfig([]byte(in)); err == nil {
			t.Fatalf("a duplicated key must be refused: %q", in)
		}
	}
	// Other shapes stay errors.
	for _, in := range []string{`[]`, `[1]`, `5`, `"x"`, `true`, `{"everything_else_max_spend_nrn": 1}x`, `{"everything_else_max_spend_nrn": 1`, `{"everything_else_max_spend_nrn"`} {
		if _, err := ParseTierConfig([]byte(in)); err == nil {
			t.Fatalf("ParseTierConfig(%q) must fail", in)
		}
	}
	// A normal value still works through the token parser.
	c, err := ParseTierConfig([]byte(`{"everything_else_max_spend_nrn": 7}`))
	if err != nil || c.EverythingElseCeilingNRN() != 7 {
		t.Fatalf("explicit 7: %+v %v", c, err)
	}
}
