package eql

import (
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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

// operators are the characters that Lucene can read as operators and that are
// plain characters elsewhere.
const operators = plan.LuceneOperators

// regex turns a pattern of another language into one that matches the whole
// value in EQL. caseless is set for a leading "i" flag. ok is false for syntax
// EQL does not have.
func (w *writer) regex(m *plan.Match, pattern string) (out string, caseless, ok bool) {
	pattern, caseless, ok = leadingFlags(pattern)
	if !ok {
		return "", false, false
	}
	// An anchor beside a top-level "|" holds for one branch only, so then every
	// branch is written on its own.
	branches := topBranches(pattern)
	if len(branches) == 1 || !slices.ContainsFunc(branches, anchored) {
		branches = []string{pattern}
	}
	for i, branch := range branches {
		if inner, found := ungroup(branch); found && len(branches) > 1 && anchored(branch) {
			branch = inner
		}
		if branches[i], ok = w.branch(m, branch); !ok {
			return "", false, false
		}
	}
	if m.Flavor != plan.EQL && !strings.Contains(flagsOf(m), "s") && anyCharacter(pattern) {
		w.note(m.Span, plan.NoteRegexDialect, `In EQL "." also stands for a line break.`)
	}
	return strings.Join(branches, "|"), caseless, true
}

// flagsOf returns the letters of the flag groups a pattern starts with.
func flagsOf(m *plan.Match) string {
	lit, ok := m.Pattern.(*plan.Lit)
	if !ok {
		return ""
	}
	pattern, flags := lit.Text, ""
	for strings.HasPrefix(pattern, "(?") {
		end := strings.IndexByte(pattern, ')')
		if end < 3 || strings.Trim(pattern[2:end], "isx") != "" {
			break
		}
		flags, pattern = flags+pattern[2:end], pattern[end+1:]
	}
	return flags
}

// anyCharacter reports whether a pattern has a "." that is not escaped and
// outside every class.
func anyCharacter(pattern string) bool {
	class := false
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case c == '\\':
			i++
		case class:
			class = c != ']'
		case c == '[':
			class = true
		case c == '.':
			return true
		}
	}
	return false
}

// leadingFlags takes the flags off the front of a pattern. "s" says what
// Lucene's "." does anyway; "x" ignores white space and comments.
func leadingFlags(pattern string) (rest string, caseless, ok bool) {
	extended := false
	for strings.HasPrefix(pattern, "(?") {
		end := strings.IndexByte(pattern, ')')
		if end < 3 || strings.Trim(pattern[2:end], "isx") != "" {
			break
		}
		flags := pattern[2:end]
		caseless = caseless || strings.Contains(flags, "i")
		extended = extended || strings.Contains(flags, "x")
		pattern = pattern[end+1:]
	}
	if extended {
		pattern = compact(pattern)
	}
	// "(?i:...)" around the whole pattern is the same flag.
	if inner, found := strings.CutPrefix(pattern, "(?i:"); found && closingGroup(pattern) == len(pattern)-1 {
		pattern, caseless = inner[:len(inner)-1], true
		if len(topBranches(pattern)) > 1 {
			pattern = "(?:" + pattern + ")"
		}
	}
	return pattern, caseless, true
}

// compact removes the white space and the comments of an extended pattern.
// Inside a class and after a backslash they stay.
func compact(pattern string) string {
	var b strings.Builder
	class := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case c == '\\' && i+1 < len(pattern):
			b.WriteString(pattern[i : i+2])
			i++
			continue
		case class:
			class = c != ']'
		case c == '[':
			class = true
		case c == '#':
			for i+1 < len(pattern) && pattern[i+1] != '\n' {
				i++
			}
			continue
		case strings.IndexByte(" \t\n\r\f\v", c) >= 0:
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// outside calls f for the brackets and "|" of a pattern that are neither
// escaped nor inside a class, with the number of groups around each.
func outside(pattern string, f func(i int, c byte, depth int)) {
	depth, class := 0, false
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case c == '\\':
			i++
		case class:
			class = c != ']'
		case c == '[':
			class = true
		case c == '(':
			f(i, c, depth)
			depth++
		case c == ')':
			depth--
			f(i, c, depth)
		case c == '|':
			f(i, c, depth)
		}
	}
}

// topBranches splits a pattern at the "|" outside every group and class.
func topBranches(pattern string) []string {
	var out []string
	start := 0
	outside(pattern, func(i int, c byte, depth int) {
		if c == '|' && depth == 0 {
			out = append(out, pattern[start:i])
			start = i + 1
		}
	})
	return append(out, pattern[start:])
}

// closingGroup returns the index of the ")" that closes the first group, or -1.
func closingGroup(pattern string) int {
	at := -1
	outside(pattern, func(i int, c byte, depth int) {
		if at < 0 && c == ')' && depth == 0 {
			at = i
		}
	})
	return at
}

// ungroup returns the inside of a branch that is one group without "|".
func ungroup(branch string) (string, bool) {
	inner, found := strings.CutPrefix(branch, "(")
	if !found || !strings.HasSuffix(inner, ")") || escaped(inner, len(inner)-1) {
		return "", false
	}
	inner = strings.TrimPrefix(inner[:len(inner)-1], "?:")
	if strings.ContainsAny(inner, "()|") {
		return "", false
	}
	return inner, true
}

// anchored reports whether a branch starts or ends at an anchor, also inside a
// group around all of it.
func anchored(branch string) bool {
	if inner, found := ungroup(branch); found {
		branch = inner
	}
	return strings.HasPrefix(branch, "^") || (strings.HasSuffix(branch, "$") && !escaped(branch, len(branch)-1))
}

// branch writes a pattern that has its anchors, if any, at its two ends.
func (w *writer) branch(m *plan.Match, pattern string) (string, bool) {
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
				return "", false
			}
			// Lucene reads a backslash and a letter as the letter, so an
			// escape that names a character is written as that character.
			if char, length, ok := character(pattern[i:]); ok {
				if char < utf8.RuneSelf && unicode.IsPunct(char) || unicode.IsSymbol(char) {
					b.WriteByte('\\')
				}
				b.WriteRune(char)
				i += length - 1
				continue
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
					return "", false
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
			return "", false
		case c == '?' && wasQuantifier:
			continue // lazy or greedy makes no difference to a yes or no
		case c == '*' || c == '+' || c == '?' || c == '}':
			quantified = true
		case m.Flavor != plan.EQL && strings.IndexByte(operators, c) >= 0:
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	out := b.String()
	if alternation && (start || end) {
		return "", false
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
		w.note(m.Span, plan.NoteRegexDialect, "The regular expression uses escapes that EQL may read differently.")
	}
	return out, true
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

// controls are the characters that an escape names by a letter.
var controls = map[byte]rune{'n': '\n', 't': '\t', 'r': '\r', 'f': '\f', 'v': '\v'}

// character reads an escape that stands for one character at the start of s:
// "\n", "\x41", "\x{263a}" or "\u0041". length is that of the escape.
func character(s string) (char rune, length int, ok bool) {
	if c, found := controls[s[1]]; found {
		return c, 2, true
	}
	digits, length := "", 0
	switch {
	case strings.HasPrefix(s, `\x{`):
		if end := strings.IndexByte(s, '}'); end > 0 {
			digits, length = s[3:end], end+1
		}
	case s[1] == 'x' && len(s) >= 4:
		digits, length = s[2:4], 4
	case s[1] == 'u' && len(s) >= 6:
		digits, length = s[2:6], 6
	}
	n, err := strconv.ParseUint(digits, 16, 32)
	if err != nil || !utf8.ValidRune(rune(n)) {
		return 0, 0, false
	}
	return rune(n), length, true
}
