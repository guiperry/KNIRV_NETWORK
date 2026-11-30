package factslice

import (
	"context"
	"testing"

	"knirvmodels/pkg/evidence"
)

// Finding F2 (DIRECT_GPU_Live3x): the deterministic structured check must fire through
// CheckClaim when a caller claim (Prepare) meets a fact hit, and it must decide without
// the judge. The daemon-side cause (a long-lived index handle that does not see facts
// written later by another process) is outside this package; see the unit report.
func TestStructuredCheckFiresThroughCheckClaimWithAFactHit(t *testing.T) {
	ix, err := evidence.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ix.Close)
	if _, err := ix.Ingest(evidence.Batch{Tier: evidence.TierReference, Docs: []evidence.Doc{{
		ID: "everest", Title: "Mount Everest", Text: "Mount Everest is the highest mountain above sea level, at 8,849 metres.",
		Facts: []evidence.Fact{{Subject: "Mount Everest", Property: "height", Value: "8849 metres"}},
	}}}); err != nil {
		t.Fatal(err)
	}
	llm := citing("SUPPORTED", 0.999)
	e := engineFor(ix, llm, fittedIdentity())
	cases := []struct {
		text, value string
		want        Verdict
	}{
		{"Mount Everest height is 8000 metres", "8000 metres", Refuted},
		{"Mount Everest height is 8849 metres", "8849 metres", Supported},
	}
	for _, tc := range cases {
		c := Prepare(tc.text, "Mount Everest", "height", tc.value)
		r := e.CheckClaim(context.Background(), c, Request{K: 8})
		if r.Verdict != tc.want || r.Source != SourceStructured {
			t.Errorf("%q: verdict %s source %s, want %s structured (%+v)", tc.text, r.Verdict, r.Source, tc.want, r)
		}
	}
	if n := llm.count("hasher.judge"); n != 0 {
		t.Fatalf("the judge ran %d times on a deterministic fact case", n)
	}
}

// Finding F1: a judge that agrees with a wrong figure must not get a SUPPORTED verdict
// when the cited span states a different number, even though the entity is shared.
func TestNumericGuardRejectsSupportedWithWrongFigure(t *testing.T) {
	ix, err := evidence.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ix.Close)
	if _, err := ix.Ingest(evidence.Batch{Tier: evidence.TierReference, Docs: []evidence.Doc{{
		ID: "everest", Title: "Mount Everest", Text: "Mount Everest is the highest mountain above sea level, at 8,849 metres.",
	}}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text, value string
		judge       string
		want        Verdict
	}{
		{"Mount Everest is 9,000 metres high", "9,000 metres", "SUPPORTED", NEI},
		{"Mount Everest height is 8000 metres", "8000 metres", "SUPPORTED", NEI},
		{"Mount Everest is 8,849 metres high", "8,849 metres", "SUPPORTED", Supported},
		{"Mount Everest is 8849 feet high", "8849 feet", "SUPPORTED", NEI},
		{"Mount Everest is 9,000 metres high", "9,000 metres", "REFUTED", Refuted},
		{"Mount Everest is 8,849 metres high", "8,849 metres", "REFUTED", NEI},
	} {
		e := engineFor(ix, citing(tc.judge, 0.999), fittedIdentity())
		c := Prepare(tc.text, "", "", tc.value)
		c.Type = TypeNumber
		r := e.CheckClaim(context.Background(), c, Request{K: 8})
		if r.Verdict != tc.want {
			t.Errorf("%q judged %s: verdict %s, want %s (reason %q)", tc.text, tc.judge, r.Verdict, tc.want, r.Reason)
		}
	}
}

func TestUnitNumbersCanonicalNumbersAndUnits(t *testing.T) {
	got, unparsed := unitNumbers("Everest is 8,849 metres, 45% steep, 100 °C, 3.5 kg and 1889 apples")
	want := []numUnit{{"8849", "m"}, {"45", "%"}, {"100", "C"}, {"3.5", "kg"}, {"1889", ""}}
	if unparsed {
		t.Fatal("no figure here is unreadable")
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: got %v want %v", i, got[i], want[i])
		}
	}
}

// Finding 1 (NumericGuard2): a minus sign is part of the figure; a hyphen that joins two
// numbers (a range, an ISO date) is not a sign.
func TestUnitNumbersSignAndRange(t *testing.T) {
	cases := []struct {
		in   string
		want []numUnit
	}{
		{"The temperature is -5 °C", []numUnit{{"-5", "C"}}},
		{"The temperature is −5 °C", []numUnit{{"-5", "C"}}}, // U+2212 minus
		{"from -5 to 10 °C", []numUnit{{"-5", ""}, {"10", "C"}}},
		{"between 5-10 °C", []numUnit{{"5", ""}, {"10", "C"}}},
		{"on 2026-11-28", []numUnit{{"2026", ""}, {"11", ""}, {"28", ""}}},
		{"(-5) units", []numUnit{{"-5", ""}}},
	}
	for _, tc := range cases {
		got, unparsed := unitNumbers(tc.in)
		if unparsed || len(got) != len(tc.want) {
			t.Fatalf("%q: got %v (unparsed %v), want %v", tc.in, got, unparsed, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Errorf("%q[%d]: got %v want %v", tc.in, i, got[i], tc.want[i])
			}
		}
	}
}

// Finding 2 (NumericGuard2): a figure written in words is read as a figure.
func TestUnitNumbersSpelledOut(t *testing.T) {
	cases := []struct {
		in   string
		want []numUnit
	}{
		{"nine thousand metres", []numUnit{{"9000", "m"}}},
		{"eight thousand eight hundred forty-nine metres", []numUnit{{"8849", "m"}}},
		{"one hundred and five apples", []numUnit{{"105", ""}}},
		{"twelve kg", []numUnit{{"12", "kg"}}},
		{"one of the peaks", nil}, // "one" as a pronoun is not a figure
		// Comma-adjacent number words are two figures (NumericGuard2 finding 1 test gap).
		{"two, three apples", []numUnit{{"2", ""}, {"3", ""}}},
	}
	for _, tc := range cases {
		got, unparsed := unitNumbers(tc.in)
		if unparsed || len(got) != len(tc.want) {
			t.Fatalf("%q: got %v (unparsed %v), want %v", tc.in, got, unparsed, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Errorf("%q[%d]: got %v want %v", tc.in, i, got[i], tc.want[i])
			}
		}
	}
}

// Finding 5 / spacing (NumericGuard2): a space-grouped thousands figure is one figure, but a
// year followed by a number is not merged, and a chemical name's digit is not a figure.
func TestUnitNumbersSpaceThousandsAndNames(t *testing.T) {
	got, _ := unitNumbers("it is 8 849 metres")
	if len(got) != 1 || got[0] != (numUnit{"8849", "m"}) {
		t.Errorf("space thousands: got %v", got)
	}
	got, _ = unitNumbers("in 2026 849 people")
	if len(got) != 2 || got[0].n != "2026" || got[1].n != "849" {
		t.Errorf("year then number must not merge: got %v", got)
	}
	got, _ = unitNumbers("CO2 levels")
	if len(got) != 0 {
		t.Errorf("CO2 digit is not a figure: got %v", got)
	}
}

// Finding 3 and 4 (NumericGuard2): an unparsable figure is reported, not guessed.
func TestUnitNumbersUnparsedFlag(t *testing.T) {
	for _, s := range []string{"Hundreds of climbers", "about twice as many", "sizes are 5,6 km"} {
		if _, unparsed := unitNumbers(s); !unparsed {
			t.Errorf("%q: expected the unparsed flag", s)
		}
	}
}

func TestUnitsCompatible(t *testing.T) {
	cases := []struct {
		claim string
		span  []string
		want  bool
	}{
		{"", []string{"m"}, true},
		{"", nil, true},
		{"m", []string{""}, false}, // a bare span figure does not back a claim with a unit
		{"m", []string{"m", "ft"}, true},
		{"m", []string{"", "m"}, true},
		{"ft", []string{"m"}, false},
		{"m", nil, false},
	}
	for _, tc := range cases {
		if got := unitsCompatible(tc.claim, tc.span); got != tc.want {
			t.Errorf("unitsCompatible(%q, %v) = %v", tc.claim, tc.span, got)
		}
	}
}

func TestUnitsMayAgree(t *testing.T) {
	cases := []struct {
		claim string
		span  []string
		want  bool
	}{
		{"m", []string{""}, true}, // a bare figure may be the same figure (used by REFUTED)
		{"ft", []string{"m"}, false},
		{"", []string{"ft"}, true},
	}
	for _, tc := range cases {
		if got := unitsMayAgree(tc.claim, tc.span); got != tc.want {
			t.Errorf("unitsMayAgree(%q, %v) = %v", tc.claim, tc.span, got)
		}
	}
}

// Finding 2 (NumericGuard2 finding 2): a bare "s" is seconds only after a space.
func TestUnitNumbersBareSecondNeedsSpace(t *testing.T) {
	cases := []struct {
		in   string
		want []numUnit
	}{
		{"in the 1980s", []numUnit{{"1980", ""}}},
		{"wait 5 s", []numUnit{{"5", "s"}}},
		{"wait 5 seconds", []numUnit{{"5", "s"}}},
	}
	for _, tc := range cases {
		got, unparsed := unitNumbers(tc.in)
		if unparsed || len(got) != len(tc.want) {
			t.Fatalf("%q: got %v (unparsed %v), want %v", tc.in, got, unparsed, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Errorf("%q[%d]: got %v want %v", tc.in, i, got[i], tc.want[i])
			}
		}
	}
}

// extractDates reads ISO and prose dates as calendar dates. An invalid date or a prose date
// without a year is not one, and stays as figures.
func TestExtractDates(t *testing.T) {
	cases := []struct {
		in   string
		want []calDate
	}{
		{"2026-11-28", []calDate{{2026, 11, 28}}},
		{"November 28, 2026", []calDate{{2026, 11, 28}}},
		{"Nov. 28 2026", []calDate{{2026, 11, 28}}},
		{"28th of November, 2026", []calDate{{2026, 11, 28}}},
		{"2026-02-30", nil}, // not a real date: stays as figures
		{"May 28", nil},     // no year: not a date
		{"in 2026 with 849 people", nil},
	}
	for _, tc := range cases {
		got, _ := extractDates(tc.in)
		if len(got) != len(tc.want) {
			t.Fatalf("%q: got %v want %v", tc.in, got, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Errorf("%q[%d]: got %v want %v", tc.in, i, got[i], tc.want[i])
			}
		}
	}
}

// A claim with no figure keeps its verdict: the numeric guard has nothing to check.
func TestNoFigureClaimKeepsVerdict(t *testing.T) {
	c := Prepare("Everest is the tallest mountain", "", "", "")
	if !numericConsistent(c, Supported, []evidence.Hit{{Text: "Everest is the tallest mountain"}}) {
		t.Fatal("a claim with no figure must stay consistent")
	}
}

// The validator's attack table (DIRECT_V_NumericGuard section 6), with the expected verdict
// of the guard now. "want" is what a correct guard returns (true = the verdict stands).
// Rows marked CHANGED differ from the validator's "want" column; the reason is in the
// comment. The rest are the validator's own rows and the extra rows of NumericGuard2.
func TestNumericGuardAttackTable(t *testing.T) {
	rows := []struct {
		name, text, value, span string
		v                       Verdict
		want                    bool
	}{
		{"wrong figure SUPPORTED", "Everest is 9,000 metres high", "9,000 metres", "Everest is 8,849 metres high", Supported, false},
		{"sign dropped SUPPORTED", "The temperature is -5 °C", "-5 °C", "The temperature is 5 °C", Supported, false},
		{"spelled claim SUPPORTED", "Everest is nine thousand metres high", "", "Everest is 8,849 metres high", Supported, false},
		{"spelled span, correct claim", "Everest is 8849 metres high", "8849 metres", "Everest is eight thousand eight hundred forty-nine metres high", Supported, true},
		// Dates are compared as calendar dates, ISO against prose in either direction.
		{"ISO date vs words", "Released on 2026-11-28", "2026-11-28", "Released on November 28, 2026", Supported, true},
		{"ISO date vs wrong prose day", "Released on 2026-11-28", "2026-11-28", "Released on November 29, 2026", Supported, false},
		{"prose date vs ISO", "Released on November 28, 2026", "November 28, 2026", "Released on 2026-11-28", Supported, true},
		{"day-month-year prose", "Released on 28 November 2026", "28 November 2026", "Released on 2026-11-28", Supported, true},
		{"date without year in span", "Released on 2026-11-28", "2026-11-28", "Released on November 28", Supported, false},
		{"date month-year in span", "Released in 2026-11-28", "2026-11-28", "Released in November 2026", Supported, false},
		// A span date's day is not a stated quantity: "28 people" is not backed by the date's 28.
		{"date day is not a quantity", "Released on 2026-11-28 with 28 people", "28 people", "Released on November 28, 2026", Supported, false},
		{"refute ISO vs prose same date", "Released on 2026-11-28", "2026-11-28", "Released on November 28, 2026", Refuted, false},
		// Finding 2: "1980s" is a decade, not 1980 seconds.
		{"decade not seconds", "Music in the 1980s was loud", "", "Music in 1980 was loud", Supported, true},
		{"decade vs other year", "Music in the 1980s was loud", "", "Music in 1990 was loud", Supported, false},
		// Finding 1: a unitless figure with a noun is not backed by the same figure in metres.
		{"unitless noun vs unit span", "The town has 8849 people", "8849 people", "The peak is 8849 metres", Supported, false},
		// CHANGED (NumericGuard4 F2): the span names the figure's count differently: NEI.
		{"unitless noun vs other noun", "The town has 8849 people", "8849 people", "The town has 8849 residents", Supported, false},
		{"unitless noun vs same noun", "The town has 8849 people", "8849 people", "The town has 8849 people", Supported, true},
		{"unitless noun, plural vs singular", "The town has 8849 residents", "8849 residents", "The town had 8849 resident", Supported, true},
		{"unitless noun, span figure has no noun", "The town has 8849 people", "8849 people", "The peak is 8849.", Supported, false},
		{"unitless noun, two spans one matching noun", "The town has 8849 people", "8849 people", "The peak is 8849 metres and 8849 residents", Supported, false},
		{"unitless noun vs year with other noun", "The town has 2026 people", "2026 people", "In 2026 the town had 7 people", Supported, false},
		// NumericGuard5 F1: a hyphen glued after the noun makes a compound, not the bare noun.
		{"compound person-years does not back people", "The study covered 8849 people.", "8849 people", "The study covered 8849 people-years.", Supported, false},
		{"compound claim does not back other noun", "The study covered 8849 people-years.", "8849 people-years", "The town has 8849 residents.", Supported, false},
		{"compound claim vs bare same noun", "The study covered 8849 people-years.", "8849 people-years", "The study covered 8849 people.", Supported, false},
		{"compound claim vs same compound", "The study covered 8849 people-years.", "8849 people-years", "The study covered 8849 people-years.", Supported, true},
		// NumericGuard5 F2: a plural noun matches its singular ("cities" -> "city" via the "ies" strip).
		{"plural city vs city", "There are 1000 cities", "1000 cities", "There is 1000 city", Supported, true},
		// NumericGuard5 F2: a REFUTED claim with an invalid date is undecided even when the rest is consistent.
		{"refuted invalid date, otherwise consistent", "Released on 2026-02-30 with 30 people", "2026-02-30", "Released with 7 people", Refuted, false},
		// NumericGuard4 N1: a bare claim figure is not backed by a span that states it only with a unit.
		{"bare claim vs unit span", "The site is 8849.", "", "The peak is 8849 metres", Supported, false},
		{"bare claim vs bare span", "The site is 8849.", "", "The site is 8849.", Supported, true},
		// NumericGuard4: a function word after a figure ("of", "in") is not the figure's noun.
		{"function word after figure is no noun", "The site is 8849 of the peaks.", "", "The town has 8849 people", Supported, true},
		// NumericGuard4 F1: an invalid date-shaped token is undecided, not a quantity.
		{"invalid month date figures are not quantities", "Released 2026-13-01 with 13 people", "2026-13-01", "Released 2026-13-01 with 7 people", Supported, false},
		{"invalid month date does not back the same figure", "Released 2026-13-01 with 13 people", "2026-13-01", "Released 2026-13-01 with 13 people", Supported, false},
		{"invalid day date figures are not quantities", "The event is on 2026-02-30 with 30 people", "2026-02-30", "The event is on 2026-02-30 with 7 people", Supported, false},
		{"invalid date in span makes the verdict undecided", "Released on 2026-11-28 with 28 people", "28 people", "Released on 2026-11-28 with 28 people, dated 2026-02-30", Supported, false},
		{"invalid prose date is undecided", "Released on February 30, 2026 with 30 people", "30 people", "Released on February 30, 2026 with 30 people", Supported, false},
		{"invalid date undecided on REFUTED too", "The event is on 2026-02-30", "2026-02-30", "The event is on 2026-02-28", Refuted, false},
		// CHANGED: "about 8,850" is not the stated figure 8,849. Conservative NEI.
		{"approximation", "Everest is about 8,850 metres", "about 8,850 metres", "Everest is 8,849 metres", Supported, false},
		{"unit mismatch feet/metres", "Everest is 8849 feet high", "8849 feet", "Everest is 8849 metres high", Supported, false},
		{"claim % vs span bare number", "Revenue grew 45%", "45%", "The company hired 45 new employees", Supported, false},
		// CHANGED: a converted true figure gets NEI, never SUPPORTED: no conversion is implemented.
		{"conversion true claim SUPPORTED", "Everest is 29,032 feet high", "29,032 feet", "Everest is 8,849 metres high", Supported, false},
		{"conversion true claim REFUTED", "Everest is 29,032 feet high", "29,032 feet", "Everest is 8,849 metres high", Refuted, false},
		{"refute with unrelated year", "Everest was first climbed in 1953 at 8000 metres", "8000 metres", "Everest was first climbed in 1953 at 8,849 metres", Refuted, true},
		{"refute wrong figure", "Everest is 9,000 metres high", "9,000 metres", "Everest is 8,849 metres high", Refuted, true},
		{"refute true figure", "Everest is 8,849 metres high", "8,849 metres", "Everest is 8,849 metres high", Refuted, false},
		{"thousands with space", "Everest is 8849 metres high", "8849 metres", "Everest is 8 849 metres high", Supported, true},
		{"decimal trailing zero", "Mass is 3.50 kg", "3.50 kg", "Mass is 3.5 kg", Supported, true},
		{"percent vs percent word", "Rate is 45%", "45%", "Rate is 45 percent", Supported, true},
		{"M as million", "There were 2M users", "2M users", "There were 2 users", Supported, true},
		// CHANGED: "5,6 km" is ambiguous (decimal comma or a list); the second figure is not read.
		{"list 5,6 drops 6", "Sizes are 5,6 km", "5,6 km", "Sizes are 5 km and 6 metres", Supported, false},
		{"multi-number partial support", "Everest is 8849 metres and 1953 first climbed", "", "Everest is 8849 metres", Supported, false},
		{"no-digit claim SUPPORTED", "Everest is the tallest mountain", "", "Everest is the tallest mountain", Supported, true},
		{"chemical formula", "CO2 levels are 420 ppm", "420 ppm", "CO2 levels are 420 ppm", Supported, true},
		// CHANGED: a bare span figure does not back a claim with a unit (finding 3).
		{"span unit absent", "Everest is 8849 metres high", "8849 metres", "Everest height: 8849", Supported, false},

		// NumericGuard2 extra rows.
		{"sign kept, unicode minus", "The temperature is −5 °C", "−5 °C", "The temperature is -5 °C", Supported, true},
		{"sign kept, range in span", "The range is 5-10 °C", "5-10 °C", "The range is 5-10 °C", Supported, true},
		{"range claim, one end missing", "The range is 5-10 °C", "5-10 °C", "The range is 5 °C", Supported, false},
		{"negative refute, unitless span", "It is -5 °C", "-5 °C", "It is 5 °C", Refuted, true},
		{"refute with bare figure, same value", "Everest is 9000 metres", "9000 metres", "Everest is 9000", Refuted, false},
		{"spelled figure with and", "There are one hundred and five apples", "105 apples", "There are 105 apples", Supported, true},
		{"pronoun one is no figure", "Everest is one of the peaks", "", "Everest is one of the peaks", Supported, true},
		// CHANGED: a vague quantity cannot be checked against a figure (finding 2 conservative rule).
		{"vague quantity SUPPORTED", "Hundreds of climbers reached the top", "", "Hundreds of climbers reached the top", Supported, false},
		{"vague quantity REFUTED", "Twice as many climbers reached the top", "", "Many climbers reached the top", Refuted, false},
		{"refute converted unit (feet vs metres span)", "Everest is 8849 feet high", "8849 feet", "Everest is 8849 metres high", Refuted, false},
	}
	for _, r := range rows {
		c := Prepare(r.text, "", "", r.value)
		got := numericConsistent(c, r.v, []evidence.Hit{{Text: r.span}})
		if got != r.want {
			t.Errorf("%s: %s guard keeps=%v, want %v", r.name, r.v, got, r.want)
		}
	}
}
