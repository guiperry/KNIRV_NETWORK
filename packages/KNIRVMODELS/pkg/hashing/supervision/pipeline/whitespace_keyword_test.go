package pipeline

import (
	"strings"
	"testing"
)

// Fake secrets only. Every value below is synthetic.
const fakeValue = "fakefakefake123"

// TestRedactTextCatchesNewlineTabBrokenKeywords covers the keyword-breaking
// whitespace (owner decision Q139): a secret keyword split by a newline or a
// tab must still be redacted, in RedactText and in NormalizeBronze.
func TestRedactTextCatchesNewlineTabBrokenKeywords(t *testing.T) {
	cases := []string{
		"Use this pass\n\nword=" + fakeValue,
		"Use this pass\nword=" + fakeValue,
		"Use this pass\tword: " + fakeValue,
		"set sec\tret=" + fakeValue,
		"set tok\nen: " + fakeValue,
		"set pass\n\nwd=" + fakeValue,
		"set pass \n word=" + fakeValue,
		"set api\n_key: " + fakeValue,
		"set api\tkey = " + fakeValue,
		"set api\n\tkey=" + fakeValue,
		"Use this PASS\n\nWORD=" + fakeValue,
	}
	for _, in := range cases {
		out := RedactText(in)
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("RedactText(%q) = %q: newline/tab-broken keyword not redacted", in, out)
		}
		if strings.Contains(out, fakeValue) {
			t.Fatalf("RedactText(%q) = %q: fake value survived", in, out)
		}
		if containsSecret(out) {
			t.Fatalf("RedactText(%q) = %q: output still matches a secret pattern", in, out)
		}
	}
}

// TestRedactTextKeepsUnbrokenKeywords checks that the unbroken forms, which
// matched before the whitespace change, still match.
func TestRedactTextKeepsUnbrokenKeywords(t *testing.T) {
	cases := []string{
		"set password=" + fakeValue,
		"set passwd: " + fakeValue,
		"set token=" + fakeValue,
		"set secret: " + fakeValue,
		"set apikey: " + fakeValue,
		"set api_key=" + fakeValue,
		"set api-key=" + fakeValue,
	}
	for _, in := range cases {
		out := RedactText(in)
		if !strings.Contains(out, "[REDACTED]") || strings.Contains(out, fakeValue) {
			t.Fatalf("RedactText(%q) = %q: unbroken keyword not redacted", in, out)
		}
	}
}

// TestNormalizeBronzeCatchesNewlineBrokenKeywords checks that NormalizeBronze,
// which shares the same patterns, redacts a newline-broken keyword in a text leaf.
func TestNormalizeBronzeCatchesNewlineBrokenKeywords(t *testing.T) {
	raw := []byte(`{"event_id":"e","session_id":"s","instance_id":"i","sequence":1,"event_kind":"gate","source_scope":"cli","tenant_scope":"local","workspace":{"fingerprint":"f"},"task":{"request":"Use this pass\n\nword=` + fakeValue + `","intent":"review","risk":"low"},"state_before":{"phase":"develop","budget":{}},"policy_bundle_hash":"p","trace":{"agent":"a","proposal":"ok"},"decision":{"recommended_action":"request_review","next_phase":"develop_review"},"outcome":{},"license":"operator-generated","collected_at":"2026-01-01T00:00:00Z"}`)
	ev, ok := NormalizeBronze(raw, DefaultSilverConfig())
	if !ok {
		t.Fatalf("NormalizeBronze dropped the record: %#v", ev)
	}
	if strings.Contains(ev.Task.Request, fakeValue) || !strings.Contains(ev.Task.Request, "[REDACTED]") {
		t.Fatalf("newline-broken keyword not redacted in NormalizeBronze: %q", ev.Task.Request)
	}
}

// TestRedactTextPlainSpaceIsNotABreak checks that a plain space inside a keyword
// is not a break: the phrase is left as it is (owner decision Q139).
func TestRedactTextPlainSpaceIsNotABreak(t *testing.T) {
	cases := []string{
		"Use this pass   word=" + fakeValue,
		"Use this pass word: " + fakeValue,
		"set api key = " + fakeValue,
		"Explain the api key: Explanation of the document.",
		"Explain the pass word: Explanation of the document.",
	}
	for _, in := range cases {
		if got := RedactText(in); got != in {
			t.Fatalf("plain-space phrase changed: RedactText(%q) = %q; a space must not break a keyword", in, got)
		}
	}
}

// TestRedactTextLeavesBenignSpacedText checks that ordinary prose, including
// words that merely contain a keyword, is not changed.
func TestRedactTextLeavesBenignSpacedText(t *testing.T) {
	cases := []string{
		"Explanation of how secrets are stored.",
		"Name the token: tokens are small.",
		"The pass was word of the day.",
		"Summary of the document, page 4.",
	}
	for _, in := range cases {
		if got := RedactText(in); got != in {
			t.Fatalf("RedactText changed benign text %q into %q", in, got)
		}
	}
}

// TestRedactTextBareValueIsKnownGap documents the bare-value gap that the owner
// decided to keep (Q117): a secret value with no keyword next to it is not
// redacted, and no bare-value heuristic is applied. If the owner changes that
// policy, these expectations change with it.
func TestRedactTextBareValueIsKnownGap(t *testing.T) {
	cases := []string{
		"Q token: A " + fakeValue,                  // keyword, then a 1-char word before the value
		"id AKIA0000 0000 0000 0000",               // AKIA id broken by spaces
		"id AKIA0000\n0000000000000000",            // AKIA id broken by a line break
		"the value " + fakeValue + " appears here", // bare value, no keyword
	}
	for _, in := range cases {
		if got := RedactText(in); got != in {
			t.Fatalf("known-gap case changed: RedactText(%q) = %q; a bare-value policy was added without a decision", in, got)
		}
	}
}
