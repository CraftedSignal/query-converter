package eql

import (
	"strings"
	"unicode"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// EQL's "regex" matches the whole value and uses Lucene's syntax, which has
// no anchors, flags, look-arounds or word boundaries.

const (
	anything = ".*"
	// boundary is a character that is not part of a term.
	boundary = "[^0-9A-Za-z]"
)

// term writes a whole-term test as a regular expression.
func (w *writer) term(m *plan.Match, text string) string {
	var b strings.Builder
	for _, r := range text {
		if r < unicode.MaxASCII && !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsSpace(r) && !unicode.IsControl(r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	before, after := "(.*"+boundary+")?", "("+boundary+".*)?"
	switch m.Kind {
	case plan.TermPrefix:
		after = anything
	case plan.TermSuffix:
		before = anything
	}
	w.note(m.Span, "term-match", "A whole-term test is written as a regular expression that counts only ASCII letters and digits as part of a term.")
	return before + b.String() + after
}

// regex turns a pattern of another language into one that matches the whole
// value in EQL. caseless is set for a leading "(?i)". ok is false for syntax
// EQL does not have.
func (w *writer) regex(m *plan.Match, pattern string) (out string, caseless, ok bool) {
	if rest, found := strings.CutPrefix(pattern, "(?i)"); found {
		pattern, caseless = rest, true
	}
	start, end := false, false
	if strings.HasPrefix(pattern, "^") {
		pattern, start = pattern[1:], true
	}
	if strings.HasSuffix(pattern, "$") && !escaped(pattern, len(pattern)-1) {
		pattern, end = pattern[:len(pattern)-1], true
	}
	var b strings.Builder
	depth, class, alternation := 0, false, false
	classes := false
	quantified := false // the last byte written is a quantifier
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		wasQuantifier := quantified
		quantified = false
		switch {
		case c == '\\' && i+1 < len(pattern):
			next := pattern[i+1]
			if strings.IndexByte("bBAZzG", next) >= 0 || (next >= '1' && next <= '9') {
				return "", false, false
			}
			if isLetterOrDigit(next) {
				classes = true
			}
			b.WriteByte(c)
			b.WriteByte(next)
			i++
			continue
		case class:
			class = c != ']'
		case c == '[':
			class = true
			// A "]" right after the opening belongs to the class.
			b.WriteByte(c)
			if i+1 < len(pattern) && pattern[i+1] == '^' {
				b.WriteByte('^')
				i++
			}
			if i+1 < len(pattern) && pattern[i+1] == ']' {
				b.WriteString(`\]`)
				i++
			}
			continue
		case c == '(':
			depth++
			if i+1 < len(pattern) && pattern[i+1] == '?' {
				if !strings.HasPrefix(pattern[i:], "(?:") {
					return "", false, false
				}
				b.WriteByte(c)
				i += 2
				continue
			}
		case c == ')':
			depth--
		case c == '|' && depth == 0:
			alternation = true
		case c == '^' || c == '$':
			return "", false, false
		case c == '?' && wasQuantifier:
			continue // lazy or greedy makes no difference to a yes or no
		case c == '*' || c == '+' || c == '?' || c == '}':
			quantified = true
		}
		b.WriteByte(c)
	}
	out = b.String()
	// An anchor beside a top-level "|" holds for one branch only.
	if alternation && (start || end) {
		return "", false, false
	}
	if !m.Full {
		if alternation {
			out = "(" + out + ")"
		}
		if !start {
			out = anything + out
		}
		if !end {
			out += anything
		}
	}
	if classes && m.Flavor != plan.EQL {
		w.note(m.Span, "regex-dialect", "The regular expression uses escapes that EQL may read differently.")
	}
	return out, caseless, true
}

// escaped reports whether an odd number of backslashes precedes s[i].
func escaped(s string, i int) bool {
	n := 0
	for i > 0 && s[i-1] == '\\' {
		n, i = n+1, i-1
	}
	return n%2 == 1
}

func isLetterOrDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
