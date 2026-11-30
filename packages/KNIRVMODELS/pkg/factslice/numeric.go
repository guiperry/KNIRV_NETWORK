package factslice

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"knirvmodels/pkg/evidence"
)

// Numeric consistency (DIRECT_NumericGuard, finding F1 of the live run; DIRECT_NumericGuard2
// for the holes the validator found). A judge verdict on a numeric claim counts only when the
// numbers, and their units, agree with the cited spans. The judge is order-sensitive but can
// still agree with a wrong figure ("Mount Everest is 9,000 metres" SUPPORTED against
// "8,849 metres"); the overlap guard passes that because the entity is shared. This check
// reads the numbers themselves.
//
// Conservative rule: when the check cannot read a figure in a claim exactly (a vague quantity
// such as "dozens", or a token that holds two figures such as "5,6"), it does not decide.
// SUPPORTED and REFUTED then become NEI.

// reToken splits a text into the pieces this check reads: a digit run (with thousands
// separators and a decimal part), a word, a degree-letter unit, or a percent sign.
var reToken = regexp.MustCompile(`\d[\d,]*(?:\.\d+)?|[A-Za-z]+|°[cCfF]|%`)

// reSpaceThousands finds a space-grouped thousands figure ("8 849", also with a no-break or
// thin space). The leading group must be one to three digits and stand alone, so a year
// followed by a number ("2026 849") is not joined.
var reSpaceThousands = regexp.MustCompile(`\b\d{1,3}(?:[ \x{00A0}\x{202F}]\d{3})+\b`)

var spaceStrip = strings.NewReplacer(" ", "", " ", "", " ", "")

// unitWords maps the measurement words and symbols this check understands to one
// canonical unit each. Any other word is not a unit here (it is not compared).
var unitWords = map[string]string{
	"m": "m", "metre": "m", "metres": "m", "meter": "m", "meters": "m",
	"cm": "cm", "mm": "mm",
	"km": "km", "kilometre": "km", "kilometres": "km", "kilometer": "km", "kilometers": "km",
	"ft": "ft", "foot": "ft", "feet": "ft",
	"mi": "mi", "mile": "mi", "miles": "mi",
	"g": "g", "gram": "g", "grams": "g",
	"kg": "kg", "kilogram": "kg", "kilograms": "kg", "kilo": "kg", "kilos": "kg",
	"lb": "lb", "lbs": "lb", "pound": "lb", "pounds": "lb",
	"%": "%", "percent": "%",
	"°c": "C", "c": "C", "celsius": "C",
	"°f": "F", "f": "F", "fahrenheit": "F",
	"s": "s", "second": "s", "seconds": "s",
	"min": "min", "minute": "min", "minutes": "min",
	"h": "h", "hour": "h", "hours": "h",
}

// unitFamily groups units that measure the same quantity. Two units of one family differ
// only by a conversion (feet and metres), which this check does not implement.
var unitFamily = map[string]string{
	"m": "length", "cm": "length", "mm": "length", "km": "length", "ft": "length", "mi": "length",
	"g": "mass", "kg": "mass", "lb": "mass",
	"C": "temperature", "F": "temperature",
	"s": "time", "min": "time", "h": "time",
}

// cardinalWords are the spelled-out cardinals; scaleWords multiply the group before them.
var cardinalWords = map[string]int64{
	"zero": 0, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7,
	"eight": 8, "nine": 9, "ten": 10, "eleven": 11, "twelve": 12, "thirteen": 13,
	"fourteen": 14, "fifteen": 15, "sixteen": 16, "seventeen": 17, "eighteen": 18,
	"nineteen": 19, "twenty": 20, "thirty": 30, "forty": 40, "fifty": 50, "sixty": 60,
	"seventy": 70, "eighty": 80, "ninety": 90,
}

var scaleWords = map[string]int64{
	"hundred": 100, "thousand": 1000, "million": 1000000, "billion": 1000000000,
}

// vagueWords state a quantity without a figure ("dozens", "half"). A claim that uses one
// cannot be checked against a figure, so it is not decided.
var vagueWords = map[string]bool{
	"dozen": true, "dozens": true, "hundreds": true, "thousands": true, "millions": true,
	"billions": true, "half": true, "halves": true, "twice": true,
}

// numUnit is one figure of a text with the canonical unit written after it ("" when none).
type numUnit struct {
	n string
	u string
}

// unitNumbers returns every figure of s with its canonical unit, in order of appearance.
// Figures are canonical: thousands separators (also a space) are removed, so "8,849",
// "8 849" and "8849" are the same figure. A leading minus is kept ("-5" is not "5"), but a
// hyphen that joins two numbers ("5-10", "2026-11-28") is not a sign. Spelled-out
// cardinals ("nine thousand", "forty-nine") are read as figures. The bool reports a
// figure that could not be read exactly (vague quantity word, or a token holding two
// figures); a caller that must decide on exact figures treats that as undecided.
func unitNumbers(s string) ([]numUnit, bool) {
	out, _, unparsed := scanNumbers(s)
	return out, unparsed
}

// scanNumbers is unitNumbers plus, for each figure, the noun that follows it with no unit
// ("people" in "8849 people", singular: "person" form "people" stays "people"). "" when the
// figure has a unit or no noun follows. A caller compares nouns when both sides state one.
func scanNumbers(s string) ([]numUnit, []string, bool) {
	s = strings.ReplaceAll(s, "−", "-")
	s = reSpaceThousands.ReplaceAllStringFunc(s, spaceStrip.Replace)
	idx := reToken.FindAllStringIndex(s, -1)
	var out []numUnit
	var nouns []string
	unparsed := false
	for i := 0; i < len(idx); i++ {
		start, end := idx[i][0], idx[i][1]
		tok := s[start:end]
		switch {
		case tok[0] >= '0' && tok[0] <= '9':
			if precededByLetter(s, start) {
				continue // a figure inside a name ("CO2"), not a quantity
			}
			canon := evidence.Numbers(tok)
			if len(canon) == 0 {
				continue
			}
			if len(canon) > 1 {
				unparsed = true // "5,6": a decimal comma or a list; not read
				continue
			}
			val := canon[0]
			if val != "0" && negativeAt(s, start) {
				val = "-" + val
			}
			unit := unitAfter(s, idx, i+1, end)
			if unit != "" {
				i++
			}
			out = append(out, numUnit{n: val, u: unit})
			nouns = append(nouns, nounAfter(s, idx, i+1, unit))
		case isLetters(tok):
			lw := strings.ToLower(tok)
			if vagueWords[lw] {
				unparsed = true
				continue
			}
			if !isNumberWord(lw) {
				continue
			}
			val, last := spelled(s, idx, i)
			unit := unitAfter(s, idx, last+1, idx[last][1])
			if unit != "" {
				last++
			}
			// "one" alone is a pronoun ("one of the peaks"), not a figure, unless a unit follows.
			if last == i && lw == "one" && unit == "" {
				continue
			}
			out = append(out, numUnit{n: strconv.FormatInt(val, 10), u: unit})
			nouns = append(nouns, nounAfter(s, idx, last+1, unit))
			i = last
		}
	}
	return out, nouns, unparsed
}

// spelled reads a spelled-out cardinal that starts at token i ("nine thousand",
// "forty-nine", "one hundred and five"). It returns the value and the index of the last
// token it used.
func spelled(s string, idx [][]int, i int) (int64, int) {
	var total, cur int64
	last := -1
	for k := i; k < len(idx); k++ {
		tok := strings.ToLower(s[idx[k][0]:idx[k][1]])
		if last >= 0 && !joinBetween(s[idx[k-1][1]:idx[k][0]]) {
			break
		}
		if tok == "and" {
			// "and" joins a phrase only when a number word follows it.
			if last < 0 || k+1 >= len(idx) || !isNumberWord(strings.ToLower(s[idx[k+1][0]:idx[k+1][1]])) {
				break
			}
			continue
		}
		if !isNumberWord(tok) {
			break
		}
		if v, ok := cardinalWords[tok]; ok {
			cur += v
		} else if sc := scaleWords[tok]; sc == 100 {
			if cur == 0 {
				cur = 1
			}
			cur *= 100
		} else {
			if cur == 0 {
				cur = 1
			}
			total += cur * sc
			cur = 0
		}
		last = k
	}
	return total + cur, last
}

func isNumberWord(lw string) bool {
	_, c := cardinalWords[lw]
	_, s := scaleWords[lw]
	return c || s
}

// unitOf returns the canonical unit for a token, or "" if the token is not a unit.
// A capital M is not metres: "2M users" reads as "2 million", which this check does not
// convert, so it carries no unit.
func unitOf(tok string) string {
	if tok == "M" {
		return ""
	}
	return unitWords[strings.ToLower(tok)]
}

// negativeAt reports whether the figure starting at byte start carries a minus sign: a
// hyphen directly before it that does not follow a letter or digit (so "5-10" and
// "2026-11-28" have no sign, but "from -5" and "(-5)" do).
func negativeAt(s string, start int) bool {
	if start < 1 || s[start-1] != '-' {
		return false
	}
	if start-1 == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:start-1])
	return !(unicode.IsLetter(r) || unicode.IsDigit(r))
}

// precededByLetter reports whether the byte before start is a letter.
func precededByLetter(s string, start int) bool {
	if start < 1 {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s[:start])
	return unicode.IsLetter(r)
}

// blankBetween reports whether a gap between two tokens is only spaces (or nothing).
func blankBetween(gap string) bool {
	return strings.Trim(gap, " \t ") == ""
}

// unitAfter reads the unit token at idx[k] when it follows the figure that ends at byte end
// with only spaces between. A bare "s" directly after a figure is not seconds ("1980s" is a
// decade): bare s needs a space before it.
func unitAfter(s string, idx [][]int, k, end int) string {
	if k >= len(idx) {
		return ""
	}
	gap := s[end:idx[k][0]]
	if !blankBetween(gap) {
		return ""
	}
	u := unitOf(s[idx[k][0]:idx[k][1]])
	if u == "s" && gap == "" {
		return ""
	}
	return u
}

// functionWords are words that follow a figure without naming what it counts ("8849 in
// 1953", "8849 of them"). They are not nouns.
var functionWords = map[string]bool{
	"and": true, "or": true, "in": true, "at": true, "on": true, "of": true, "the": true,
	"is": true, "was": true, "are": true, "were": true, "be": true, "to": true, "from": true,
	"with": true, "by": true, "for": true, "a": true, "an": true, "that": true, "which": true,
	"as": true, "than": true, "it": true, "this": true, "its": true, "they": true,
}

// nounAfter returns the plain word that names what a unitless figure counts, lower-cased and
// singular ("people", "resident" for "residents"), or "" when the figure has a unit, no word
// follows it, the word is glued to the figure ("2M", "1980s"), or it is a number, a vague word
// or a function word. A word with a hyphen glued after it is a compound: its noun keeps a
// trailing "-" ("8849 people-years" gives "people-"), so it never matches the bare "people".
// Token k-1 is the figure's last token.
func nounAfter(s string, idx [][]int, k int, unit string) string {
	if unit != "" || k >= len(idx) || k < 1 || idx[k][0] == idx[k-1][1] {
		return ""
	}
	tok := s[idx[k][0]:idx[k][1]]
	if !isLetters(tok) {
		return ""
	}
	lw := strings.ToLower(tok)
	if isNumberWord(lw) || vagueWords[lw] || functionWords[lw] {
		return ""
	}
	if end := idx[k][1]; end < len(s) && s[end] == '-' {
		// A compound: the trailing hyphen keeps it from matching the bare noun ("people-" is
		// not "people"), on either side of the comparison.
		return singular(lw) + "-"
	}
	return singular(lw)
}

// singular is a crude plural strip so "residents" and "resident" compare equal: "ies" becomes
// "y", a final "s" is dropped (not "ss"). A form it cannot strip ("boxes") stays as it is, and
// then it does not match its singular: that is the conservative side.
func singular(w string) string {
	switch {
	case len(w) > 3 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss"):
		return w[:len(w)-1]
	}
	return w
}

// joinBetween reports whether a gap between two number words still belongs to one phrase:
// spaces or a hyphen ("forty-nine").
func joinBetween(gap string) bool {
	return strings.Trim(gap, " \t -") == ""
}

func isLetters(tok string) bool {
	r, _ := utf8.DecodeRuneInString(tok)
	return unicode.IsLetter(r)
}

// unitsCompatible reports whether a SUPPORTED claim's unit agrees with a span's unit for
// the same figure. The units must match exactly, except that a claim with no unit agrees
// with any span unit. A span figure with no unit does not back a claim that has one:
// "8849" in a span does not support "8849 metres".
func unitsCompatible(claimUnit string, spanUnits []string) bool {
	if claimUnit == "" {
		return true
	}
	for _, su := range spanUnits {
		if su == claimUnit {
			return true
		}
	}
	return false
}

// unitsMayAgree is the lenient form used when a span might state the claim's figure (for a
// REFUTED verdict): a span figure with no unit may be the same figure, so it counts.
func unitsMayAgree(claimUnit string, spanUnits []string) bool {
	if claimUnit == "" {
		return true
	}
	for _, su := range spanUnits {
		if su == "" || su == claimUnit {
			return true
		}
	}
	return false
}

// otherUnitSameFamily reports whether a span states a unit of the same quantity as u, but
// a different unit (feet against metres). Such a span may state a converted figure of the
// claim, and no conversion is implemented, so the verdict is not decided.
func otherUnitSameFamily(u string, spanUnits []string) bool {
	fam := unitFamily[u]
	if fam == "" {
		return false
	}
	for _, su := range spanUnits {
		if su != u && unitFamily[su] == fam {
			return true
		}
	}
	return false
}

// spanFigures returns, for each figure the spans state, the units it is stated with, and
// every unit the spans state.
func spanFigures(spans []evidence.Hit) (map[string][]string, []string) {
	stated := map[string][]string{}
	var all []string
	for _, h := range spans {
		figs, _ := unitNumbers(h.Text)
		for _, x := range figs {
			stated[x.n] = append(stated[x.n], x.u)
			all = append(all, x.u)
		}
	}
	return stated, all
}

// calDate is a calendar date read from text.
type calDate struct{ y, m, d int }

// reISODate is a date as 2026-11-28.
var reISODate = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)

const monthPattern = `(jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|jun(?:e)?|jul(?:y)?|aug(?:ust)?|sep(?:t(?:ember)?)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)`

// reProseMDY is "November 28, 2026" or "Nov. 28 2026"; reProseDMY is "28 November 2026" or
// "28th of Nov, 2026". Both need a year.
var (
	reProseMDY = regexp.MustCompile(`(?i)\b` + monthPattern + `\.?\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(\d{4})\b`)
	reProseDMY = regexp.MustCompile(`(?i)\b(\d{1,2})(?:st|nd|rd|th)?\s+(?:of\s+)?` + monthPattern + `\.?,?\s+(\d{4})\b`)
)

var monthNums = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

// extractDates reads the valid calendar dates in s, ISO or prose, and returns them with s
// where each one is replaced by a space, so their figures are not read as quantities. An
// invalid date (2026-02-30) stays in the text as figures. A prose date needs a year.
func extractDates(s string) ([]calDate, string) {
	var out []calDate
	prose := func(mon, day, year string) (string, bool) {
		d, _ := strconv.Atoi(day)
		y, _ := strconv.Atoi(year)
		m := monthNums[strings.ToLower(mon[:3])]
		cd, ok := validDate(y, m, d)
		if !ok {
			return "", false
		}
		out = append(out, cd)
		return " ", true
	}
	s = reISODate.ReplaceAllStringFunc(s, func(m string) string {
		g := reISODate.FindStringSubmatch(m)
		y, _ := strconv.Atoi(g[1])
		mo, _ := strconv.Atoi(g[2])
		d, _ := strconv.Atoi(g[3])
		cd, ok := validDate(y, mo, d)
		if !ok {
			return m
		}
		out = append(out, cd)
		return " "
	})
	s = reProseMDY.ReplaceAllStringFunc(s, func(m string) string {
		g := reProseMDY.FindStringSubmatch(m)
		if r, ok := prose(g[1], g[2], g[3]); ok {
			return r
		}
		return m
	})
	s = reProseDMY.ReplaceAllStringFunc(s, func(m string) string {
		g := reProseDMY.FindStringSubmatch(m)
		if r, ok := prose(g[2], g[1], g[3]); ok {
			return r
		}
		return m
	})
	return out, s
}

// validDate reports whether y, m, d is a real calendar date.
func validDate(y, m, d int) (calDate, bool) {
	if y < 1 || m < 1 || m > 12 || d < 1 {
		return calDate{}, false
	}
	if time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC).Day() != d {
		return calDate{}, false
	}
	return calDate{y, m, d}, true
}

// datesStated reports whether every claim date is a date some cited span states, in either
// form. A date and a span that states it in another form are the same date ("2026-11-28"
// and "November 28, 2026").
func datesStated(claimDates []calDate, spans []evidence.Hit) bool {
	if len(claimDates) == 0 {
		return true
	}
	have := map[calDate]bool{}
	for _, h := range spans {
		ds, _ := extractDates(h.Text)
		for _, d := range ds {
			have[d] = true
		}
	}
	for _, d := range claimDates {
		if !have[d] {
			return false
		}
	}
	return true
}

// spanFig is one figure a span states: its unit ("" when none) and the noun after it ("" when
// none).
type spanFig struct{ u, noun string }

// figuresOutsideDates returns, for each figure the spans state outside their dates, how it is
// stated (unit and noun). A span date's figures are not quantities; datesStated decides them.
func figuresOutsideDates(spans []evidence.Hit) map[string][]spanFig {
	stated := map[string][]spanFig{}
	for _, h := range spans {
		_, rest := extractDates(h.Text)
		figs, nouns, _ := scanNumbers(rest)
		for k, x := range figs {
			stated[x.n] = append(stated[x.n], spanFig{u: x.u, noun: nouns[k]})
		}
	}
	return stated
}

// unitsOf returns the unit of each span figure.
func unitsOf(figs []spanFig) []string {
	out := make([]string, 0, len(figs))
	for _, f := range figs {
		out = append(out, f.u)
	}
	return out
}

// bareBacked reports whether the span states the figure of a unitless claim figure with the
// same noun. A unitless claim figure is backed only by a unitless span figure (a span that
// states it as "8849 metres" does not back "8849 people"), and when the claim names what the
// figure counts, the span must name the same thing (a span "8849 residents" does not back
// "8849 people"; a span with no noun is unsure, so it does not back it either).
func bareBacked(claimNoun string, figs []spanFig) bool {
	for _, f := range figs {
		if f.u == "" && (claimNoun == "" || f.noun == claimNoun) {
			return true
		}
	}
	return false
}

// hasInvalidDate reports whether s holds a date-shaped token that is not a real calendar date
// ("2026-02-30", "2026-13-01", "February 30, 2026"). Its digits are not a date and must not
// back a quantity, so a verdict that depends on it is not decided.
func hasInvalidDate(s string) bool {
	for _, g := range reISODate.FindAllStringSubmatch(s, -1) {
		y, _ := strconv.Atoi(g[1])
		mo, _ := strconv.Atoi(g[2])
		d, _ := strconv.Atoi(g[3])
		if _, ok := validDate(y, mo, d); !ok {
			return true
		}
	}
	for _, g := range reProseMDY.FindAllStringSubmatch(s, -1) {
		if !validProse(g[1], g[2], g[3]) {
			return true
		}
	}
	for _, g := range reProseDMY.FindAllStringSubmatch(s, -1) {
		if !validProse(g[2], g[1], g[3]) {
			return true
		}
	}
	return false
}

// validProse reports whether a prose date (month name, day, year) is a real calendar date.
func validProse(mon, day, year string) bool {
	d, _ := strconv.Atoi(day)
	y, _ := strconv.Atoi(year)
	_, ok := validDate(y, monthNums[strings.ToLower(mon[:3])], d)
	return ok
}

// anyInvalidDate reports whether a span holds an invalid date-shaped token.
func anyInvalidDate(spans []evidence.Hit) bool {
	for _, h := range spans {
		if hasInvalidDate(h.Text) {
			return true
		}
	}
	return false
}

// numericConsistent reports whether a SUPPORTED or REFUTED verdict on c agrees with the
// figures and units in the cited spans. A claim with no figure is consistent by definition
// (the other checks decide it). Other verdicts are not checked here.
//   - SUPPORTED: every figure the claim states must appear in the cited spans with the same
//     unit. A unitless claim figure is backed only by a span that states it unitless, and when
//     the claim names what it counts ("8849 people") the span must name the same thing. A
//     figure the spans do not state cannot support the claim. A claim that cannot be read
//     exactly is not supported.
//   - Any verdict (SUPPORTED or REFUTED) that depends on a date-shaped token that is not a real
//     calendar date ("2026-02-30", "2026-13-01") is undecided.
//   - REFUTED: a refutation is consistent only when the spans do not state the claim's
//     figure (a unitless span figure may be the same figure, so it counts as stating it),
//     and the spans do not state the same quantity in another unit (no conversion is
//     implemented, so a converted figure would be refuted wrongly). The claim's figure is
//     taken from its value when it has one, so a year elsewhere in the text does not count.
func numericConsistent(c Claim, v Verdict, spans []evidence.Hit) bool {
	// An invalid date-shaped token (2026-02-30, month 13) is no date and no quantity: a verdict
	// that depends on it is undecided, whether it is in the claim or in a cited span.
	if (v == Supported || v == Refuted) && (hasInvalidDate(c.Text+" "+c.Value) || anyInvalidDate(spans)) {
		return false
	}
	switch v {
	case Supported:
		claimDates, claimRest := extractDates(c.Text + " " + c.Value)
		if !datesStated(claimDates, spans) {
			return false
		}
		claim, nouns, unparsed := scanNumbers(claimRest)
		if unparsed {
			return false
		}
		if len(claim) == 0 {
			return true
		}
		stated := figuresOutsideDates(spans)
		for k, x := range claim {
			figs, ok := stated[x.n]
			if !ok {
				return false
			}
			if x.u != "" {
				// A unit must match: "8849 feet" is not backed by "8849 metres".
				if !unitsCompatible(x.u, unitsOf(figs)) {
					return false
				}
				continue
			}
			// A unitless claim figure is backed only by a span that states it unitless (and with
			// the same noun, when the claim names one). A span stating it only with a unit
			// ("The site is 8849." against "8849 metres") does not back it.
			if !bareBacked(nouns[k], figs) {
				return false
			}
		}
		return true
	case Refuted:
		text, unparsedText := unitNumbers(c.Text)
		figs, unparsedValue := unitNumbers(c.Value)
		if unparsedText || unparsedValue {
			return false
		}
		if len(figs) == 0 {
			figs = text
		}
		if len(figs) == 0 {
			return true
		}
		stated, all := spanFigures(spans)
		for _, x := range figs {
			if units, ok := stated[x.n]; ok && unitsMayAgree(x.u, units) {
				return false
			}
			if otherUnitSameFamily(x.u, all) {
				return false
			}
		}
		return true
	}
	return true
}
