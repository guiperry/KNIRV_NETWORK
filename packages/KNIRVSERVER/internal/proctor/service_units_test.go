package proctor

import (
	"errors"
	"math"
	"math/big"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Q506 T2: every "NRN" amount here is WHOLE NRN, the cap is checked in base units
// with big.Int, and the records carry the exact base-unit amount as a string.

// zeros is 10^NRNDecimals written as "1" followed by that many zeros; appending it
// to a whole-NRN decimal string multiplies exactly, with no arithmetic at all.
func withScale(whole string) string { return whole + strings.Repeat("0", NRNDecimals) }

func capGrant(t *testing.T, capNRN uint64) (*Proctor, GrantRef) {
	t.Helper()
	p, g := svcOne(t)
	g.CapNRN = svcCap(capNRN) // Check believes the presented GrantRef (WIRING HARD LINE 1)
	return p, g
}

func TestNRNScaleMatchesTheTokenSource(t *testing.T) {
	src, err := os.ReadFile("../../../KNIRVORACLE/internal/oracle/token/nrn.go")
	if err != nil {
		t.Skipf("token source not found next to this module (%v): scale drift not checked", err)
	}
	m := regexp.MustCompile(`decimals:\s+(\d+),`).FindSubmatch(src)
	if m == nil {
		t.Fatal("no `decimals: N,` initialiser found in nrn.go: update this test")
	}
	if got, _ := strconv.Atoi(string(m[1])); got != NRNDecimals {
		t.Fatalf("nrn.go has %d decimals, this package has NRNDecimals = %d", got, NRNDecimals)
	}
}

func TestNRNToBaseUnitsIsExact(t *testing.T) {
	for whole, want := range map[uint64]string{
		0:              "0",
		1:              withScale("1"),
		19:             withScale("19"),
		math.MaxUint64: withScale(strconv.FormatUint(math.MaxUint64, 10)),
	} {
		if got := NRNToBaseUnits(whole).String(); got != want {
			t.Errorf("NRNToBaseUnits(%d) = %s, want %s", whole, got, want)
		}
	}
	if NRNToBaseUnits(19).IsUint64() {
		t.Fatal("19 NRN in base units must not fit a uint64")
	}
	if !NRNToBaseUnits(18).IsUint64() {
		t.Fatal("18 NRN in base units fits a uint64 (the boundary this unit exists for)")
	}
}

// The 18/19 NRN boundary: a 19 NRN cap and a 19 NRN request work, though 19 NRN in
// base units overflows a uint64; a request above the cap is refused.
func TestBoundary18And19NRN(t *testing.T) {
	want19 := withScale("19")
	p, g := capGrant(t, 19)
	d, err := p.Check(g, svcReq("r19", "conn-a", 19), svcNow)
	if err != nil {
		t.Fatalf("19 NRN under a 19 NRN cap: %v", err)
	}
	if d.Hold.AmountBaseUnits != want19 || d.Ticket.MaxSpendBaseUnits != want19 {
		t.Fatalf("base units = %q / %q, want %q", d.Hold.AmountBaseUnits, d.Ticket.MaxSpendBaseUnits, want19)
	}
	if d.Hold.AmountNRN != 19 || d.Ticket.MaxSpendNRN != 19 {
		t.Fatalf("whole-NRN fields changed: %d / %d", d.Hold.AmountNRN, d.Ticket.MaxSpendNRN)
	}
	if v, ok := new(big.Int).SetString(want19, 10); !ok || v.IsUint64() {
		t.Fatal("the test amount must not fit a uint64")
	}

	p18, g18 := capGrant(t, 18)
	if _, err := p18.Check(g18, svcReq("r19", "conn-a", 19), svcNow); !errors.Is(err, ErrOverCap) {
		t.Fatalf("19 NRN under an 18 NRN cap: %v, want ErrOverCap", err)
	}
	if p18.CommittedNRN() != 0 || p18.CommittedBaseUnits().Sign() != 0 || len(p18.Requests()) != 0 {
		t.Fatal("a refused request left state behind")
	}

	// Cumulative: 18 + 1 reaches the cap, one more does not fit.
	pc, gc := capGrant(t, 19)
	for i, n := range []uint64{18, 1} {
		if _, err := pc.Check(gc, svcReq("c"+strconv.Itoa(i), "conn-a", n), svcNow); err != nil {
			t.Fatalf("request %d of %d NRN: %v", i, n, err)
		}
	}
	if _, err := pc.Check(gc, svcReq("c-over", "conn-a", 1), svcNow); !errors.Is(err, ErrOverCap) {
		t.Fatalf("one NRN above the cap: %v, want ErrOverCap", err)
	}
	if pc.CommittedNRN() != 19 || pc.CommittedBaseUnits().String() != want19 {
		t.Fatalf("committed = %d NRN / %s base units, want 19 / %s", pc.CommittedNRN(), pc.CommittedBaseUnits(), want19)
	}
}

// At the edge of the uint64 whole-NRN range nothing wraps.
func TestCapComparisonDoesNotWrapAtTheUint64Edge(t *testing.T) {
	maxStr := strconv.FormatUint(math.MaxUint64, 10)
	p, g := capGrant(t, math.MaxUint64)
	d, err := p.Check(g, svcReq("rmax", "conn-a", math.MaxUint64), svcNow)
	if err != nil {
		t.Fatalf("max request under a max cap: %v", err)
	}
	if d.Ticket.MaxSpendBaseUnits != withScale(maxStr) {
		t.Fatalf("base units = %s", d.Ticket.MaxSpendBaseUnits)
	}
	if _, err := p.Check(g, svcReq("rmax-1", "conn-a", 1), svcNow); !errors.Is(err, ErrOverCap) {
		t.Fatalf("one NRN above a full max cap: %v, want ErrOverCap (no wraparound)", err)
	}
	if p.CommittedNRN() != math.MaxUint64 {
		t.Fatalf("committed = %d", p.CommittedNRN())
	}

	q, gq := capGrant(t, math.MaxUint64)
	if _, err := q.Check(gq, svcReq("a", "conn-a", math.MaxUint64-1), svcNow); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Check(gq, svcReq("b", "conn-a", 2), svcNow); !errors.Is(err, ErrOverCap) {
		t.Fatalf("2 NRN with 1 NRN left: %v, want ErrOverCap", err)
	}
	if _, err := q.Check(gq, svcReq("c", "conn-a", 1), svcNow); err != nil {
		t.Fatalf("the last NRN: %v", err)
	}
}

func TestZeroSpendCarriesZeroBaseUnitsAndNeedsNoCap(t *testing.T) {
	p, g := svcOne(t)
	g.CapNRN = nil
	d, err := p.Check(g, svcReq("r0", "conn-a", 0), svcNow)
	if err != nil {
		t.Fatalf("a request that spends nothing needs no cap: %v", err)
	}
	if d.Hold.AmountBaseUnits != "0" || d.Ticket.MaxSpendBaseUnits != "0" {
		t.Fatalf("base units = %q / %q, want 0", d.Hold.AmountBaseUnits, d.Ticket.MaxSpendBaseUnits)
	}
	if _, err := p.Check(g, svcReq("r1", "conn-a", 1), svcNow); !errors.Is(err, ErrNoCap) {
		t.Fatalf("a spend without a cap: %v, want ErrNoCap", err)
	}
}

func TestRetryReturnsTheSameBaseUnitRecordsAndCountsOnce(t *testing.T) {
	p, g := capGrant(t, 19)
	first, err := p.Check(g, svcReq("r1", "conn-a", 19), svcNow)
	if err != nil {
		t.Fatal(err)
	}
	again, err := p.Check(g, svcReq("r1", "conn-a", 19), svcNow)
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatalf("retry = %+v, %v; want the first answer", again, err)
	}
	if p.CommittedBaseUnits().String() != withScale("19") {
		t.Fatalf("retry counted twice: %s", p.CommittedBaseUnits())
	}
}

func TestCommittedBaseUnitsIsACopy(t *testing.T) {
	p, g := capGrant(t, 19)
	if _, err := p.Check(g, svcReq("r1", "conn-a", 5), svcNow); err != nil {
		t.Fatal(err)
	}
	c := p.CommittedBaseUnits()
	c.SetInt64(0)
	if p.CommittedBaseUnits().String() != withScale("5") || p.CommittedNRN() != 5 {
		t.Fatal("changing the returned value changed the Proctor's total")
	}
}

// Tripwire: the package must not scale by a literal. The scale is NRNDecimals only.
func TestServiceFileHasNoLiteralScale(t *testing.T) {
	src, err := os.ReadFile("service.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"1e18", "1000000000000000000", "1_000_000_000_000_000_000"} {
		if strings.Contains(string(src), bad) {
			t.Errorf("service.go contains the literal scale %q: use NRNDecimals", bad)
		}
	}
}
