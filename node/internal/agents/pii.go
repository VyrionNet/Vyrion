package agents

// Personal-data detection and redaction. Used to warn owners when a document
// they add contains personal data, to keep such documents away from other
// people unless redacted, and to scrub replies sent to anyone but the owner.
// Pattern-based: it catches the common cases (emails, phone numbers, card
// numbers, national ids, IBANs, keys and passwords), not every possible one.

import (
	"regexp"
	"sort"
	"strings"
)

type piiRule struct {
	kind  string
	re    *regexp.Regexp
	check func(text string, start, end int) bool // extra validation (e.g. Luhn)
	label string
}

var piiRules = []piiRule{
	{kind: "private key", re: regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`), label: "[redacted private key]"},
	{kind: "API key", re: regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{30,}|xox[abpr]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{35})\b`), label: "[redacted key]"},
	{kind: "password", re: regexp.MustCompile(`(?i)\b(pass(?:word|wd)?|pwd|secret|api[_ -]?key|token)\s*[:=]\s*\S{4,}`), label: "[redacted secret]"},
	{kind: "email", re: regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`), label: "[redacted email]"},
	{kind: "card number", re: regexp.MustCompile(`\b(?:\d[ -]?){13,19}\b`), check: func(t string, a, b int) bool { return luhn(t[a:b]) }, label: "[redacted card]"},
	{kind: "IBAN", re: regexp.MustCompile(`\b[A-Z]{2}\d{2}(?:[ ]?[A-Z0-9]{4}){3,7}(?:[ ]?[A-Z0-9]{1,3})?\b`), label: "[redacted IBAN]"},
	{kind: "national id", re: regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`), label: "[redacted id]"},
	{kind: "phone number", re: regexp.MustCompile(`(?:\+\d{1,3}[\s.-]?)?(?:\(\d{2,4}\)[\s.-]?)?\d{2,4}(?:[\s.-]\d{2,4}){1,3}\b`), check: phoneLike, label: "[redacted phone]"},
}

func digits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func luhn(s string) bool {
	d := digits(s)
	if len(d) < 13 || len(d) > 19 {
		return false
	}
	sum, alt := 0, false
	for i := len(d) - 1; i >= 0; i-- {
		n := int(d[i] - '0')
		if alt {
			if n *= 2; n > 9 {
				n -= 9
			}
		}
		sum += n
		alt = !alt
	}
	return sum%10 == 0
}

// phoneLike: 9-15 digits, written like a phone number (a +country code,
// an (area) code or several separators), and not part of a longer number.
func phoneLike(t string, a, b int) bool {
	m := t[a:b]
	n := len(digits(m))
	if n < 9 || n > 15 {
		return false
	}
	seps := strings.Count(m, " ") + strings.Count(m, "-") + strings.Count(m, ".")
	if !strings.HasPrefix(m, "+") && !strings.Contains(m, "(") && seps < 2 {
		return false
	}
	isSep := func(c byte) bool { return c == ' ' || c == '-' || c == '.' }
	isDig := func(c byte) bool { return c >= '0' && c <= '9' }
	if i := a - 1; i >= 0 && (isDig(t[i]) || (isSep(t[i]) && i > 0 && isDig(t[i-1]))) {
		return false
	}
	if i := b; i < len(t) && (isDig(t[i]) || (isSep(t[i]) && i+1 < len(t) && isDig(t[i+1]))) {
		return false
	}
	return true
}

// DetectPII lists the kinds of personal data found in text (rules apply in
// order, as in RedactPII, so one item is never counted as two kinds).
func DetectPII(text string) []string {
	_, kinds := redact(text)
	out := make([]string, 0, len(kinds))
	for k := range kinds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// RedactPII replaces personal data in text, returning how many were replaced.
func RedactPII(text string) (string, int) {
	out, kinds := redact(text)
	n := 0
	for _, c := range kinds {
		n += c
	}
	return out, n
}

func redact(text string) (string, map[string]int) {
	kinds := map[string]int{}
	for _, r := range piiRules {
		locs := r.re.FindAllStringIndex(text, -1)
		if len(locs) == 0 {
			continue
		}
		var b strings.Builder
		last := 0
		for _, l := range locs {
			if r.check != nil && !r.check(text, l[0], l[1]) {
				continue
			}
			b.WriteString(text[last:l[0]])
			b.WriteString(r.label)
			last = l[1]
			kinds[r.kind]++
		}
		b.WriteString(text[last:])
		text = b.String()
	}
	return text, kinds
}
