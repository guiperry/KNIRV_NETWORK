package workflowrec

import "regexp"

// Redactor replaces likely secrets and personal identifiers with placeholders.
type Redactor struct {
	rules []redactRule
}

type redactRule struct {
	re   *regexp.Regexp
	repl string
}

// NewRedactor returns the default rule set.
func NewRedactor() *Redactor {
	return &Redactor{rules: []redactRule{
		{regexp.MustCompile(`(?i)bearer\s+[a-z0-9._\-]+`), "Bearer [REDACTED]"},
		{regexp.MustCompile(`(?i)\b(password|passwd|secret|token|api[_-]?key)(\s*[:=]\s*)\S+`), "${1}${2}[REDACTED]"},
		{regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{16,}`), "[REDACTED_KEY]"},
		{regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), "[REDACTED_KEY]"},
		{regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`), "[REDACTED_EMAIL]"},
		{regexp.MustCompile(`\b[0-9a-fA-F]{40,}\b`), "[REDACTED_HEX]"},
	}}
}

// Redact returns the cleaned text and the number of replacements made.
func (r *Redactor) Redact(text string) (string, int) {
	n := 0
	for _, rule := range r.rules {
		n += len(rule.re.FindAllStringIndex(text, -1))
		text = rule.re.ReplaceAllString(text, rule.repl)
	}
	return text, n
}
