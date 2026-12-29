package eql

import (
	"regexp"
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
	pattern = unanchored(pattern, m.Full)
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

// word and other are the characters "\b" stands between: those of a word,
// and every other.
const (
	other = "[^0-9A-Za-z_]"
	edge  = `\b`
)

// unanchored writes the anchors and word boundaries that stand beside plain
// text as the characters that may stand there, which Lucene can say. What it
// cannot rewrite stays, and branch refuses it. full is set for a pattern of
// the whole value.
func unanchored(pattern string, full bool) string {
	// One group around every branch is the branches.
	if inner, ok := group(pattern); ok && len(topBranches(pattern)) == 1 && slices.ContainsFunc(topBranches(inner), anchored) {
		pattern = inner
	}
	branches := topBranches(pattern)
	for i, branch := range branches {
		if !full {
			branch = openEnds(branch)
		}
		branches[i] = between(atEnd(atStart(branch, full), full))
	}
	return strings.Join(branches, "|")
}

// openEnds drops ".*" between a word boundary and an end of a pattern that is
// searched for anywhere in a value: any text may stand there anyway, so the
// boundary is what is left, and atStart and atEnd write it.
func openEnds(branch string) string {
	for _, start := range []string{"^.*" + edge, ".*" + edge} {
		if rest, ok := strings.CutPrefix(branch, start); ok {
			branch = edge + rest
			break
		}
	}
	for _, end := range []string{edge + ".*$", edge + ".*"} {
		if rest, ok := strings.CutSuffix(branch, end); ok && !escaped(branch, len(rest)) {
			return rest + edge
		}
	}
	return branch
}

// group returns the inside of a pattern that is one group.
func group(pattern string) (string, bool) {
	if !strings.HasPrefix(pattern, "(") || closingGroup(pattern) != len(pattern)-1 {
		return "", false
	}
	inner := pattern[1 : len(pattern)-1]
	if strings.HasPrefix(inner, "?") {
		return strings.CutPrefix(inner, "?:")
	}
	return inner, true
}

// ends splits the alternatives of a group at an edge of a pattern: whether
// the text may end there (anchor), at a word boundary, or go on with one of
// the others. cr is set when it may also end after a carriage return
// ("\r?$"). ok is false for a group that has no anchor and no boundary.
func ends(inner, anchor string) (others []string, at, boundary, cr, ok bool) {
	for _, branch := range topBranches(inner) {
		switch branch {
		case anchor:
			at = true
		case `\r?$`:
			if anchor != "$" {
				return nil, false, false, false, false
			}
			at, cr = true, true
		case edge:
			boundary = true
		default:
			if strings.ContainsAny(branch, "^$") && !strings.Contains(branch, "[") {
				return nil, false, false, false, false
			}
			others = append(others, branch)
		}
	}
	return others, at, boundary, cr, at || boundary
}

// apart is the alternatives beside an edge as one item, in parentheses of its
// own unless it is the class that stands for a boundary: that tells an edge
// from an optional tail the source wrote itself, and reanchor reads it back.
func apart(others []string) string {
	if len(others) == 1 && others[0] == other {
		return other
	}
	return "(" + strings.Join(others, "|") + ")"
}

// nonWordFirst reports whether every text the pattern matches starts with a
// character that is no word's.
func nonWordFirst(pattern string) bool {
	switch {
	case pattern == "":
		return false
	case pattern[0] == '\\':
		if len(pattern) < 2 || isWord(pattern[1]) && pattern[1] != 's' && pattern[1] != 'W' {
			return false
		}
		return !quantifies(pattern[2:]) || pattern[2] == '+'
	case pattern[0] == '(':
		close := closingGroup(pattern)
		if close < 0 || quantifies(pattern[close+1:]) && pattern[close+1] != '+' {
			return false
		}
		inner, ok := group(pattern[:close+1])
		return ok && !slices.ContainsFunc(topBranches(inner), func(b string) bool { return !nonWordFirst(b) })
	case isWord(pattern[0]) || strings.IndexByte(".[^$|)*+?{", pattern[0]) >= 0:
		return false
	}
	return !quantifies(pattern[1:]) || pattern[1] == '+'
}

// nonWordLast is nonWordFirst for the last character, of which it knows a
// plain or an escaped one.
func nonWordLast(pattern string) bool {
	n := len(pattern)
	if n == 0 {
		return false
	}
	c := pattern[n-1]
	if escaped(pattern, n-1) {
		return !isWord(c) || c == 's' || c == 'W'
	}
	return !isWord(c) && strings.IndexByte(".]^$|()*+?{}\\", c) < 0
}

// atStart rewrites what a branch starts with.
func atStart(branch string, full bool) string {
	rest, anchoredHere := strings.CutPrefix(branch, "^")
	if after, ok := strings.CutPrefix(rest, edge); ok && wordFirst(after) {
		if anchoredHere || full {
			return branch[:len(branch)-len(rest)] + after
		}
		return "^(.*" + other + ")?" + after
	}
	if anchoredHere || !strings.HasPrefix(rest, "(") {
		return branch
	}
	close := closingGroup(rest)
	if close < 0 || quantifies(rest[close+1:]) {
		return branch
	}
	inner, ok := group(rest[:close+1])
	if !ok {
		return branch
	}
	others, _, boundary, _, ok := ends(inner, "^")
	if !ok || boundary && !wordFirst(rest[close+1:]) {
		return branch
	}
	if boundary {
		others = append([]string{other}, others...)
	}
	after := rest[close+1:]
	switch {
	case len(others) == 0:
		return "^" + after
	case full:
		return apart(others) + "?" + after
	}
	return "^(.*" + apart(others) + ")?" + after
}

// atEnd rewrites what a branch ends with.
func atEnd(branch string, full bool) string {
	rest, anchoredHere := branch, false
	if strings.HasSuffix(branch, "$") && !escaped(branch, len(branch)-1) {
		rest, anchoredHere = branch[:len(branch)-1], true
	}
	closed := func(before, tail string) string {
		if full {
			return before + tail
		}
		return before + tail + "$"
	}
	if before, ok := strings.CutSuffix(rest, edge); ok && !escaped(rest, len(rest)-len(edge)) && wordLast(before) {
		if anchoredHere || full {
			return before + branch[len(rest):]
		}
		return closed(before, "("+other+".*)?")
	}
	if anchoredHere || !strings.HasSuffix(rest, ")") {
		return branch
	}
	open := opening(rest)
	if open < 0 {
		return branch
	}
	inner, ok := group(rest[open:])
	if !ok {
		return branch
	}
	others, at, boundary, cr, ok := ends(inner, "$")
	before := rest[:open]
	if !ok || boundary && !wordLast(before) {
		return branch
	}
	if boundary {
		others = append([]string{other}, others...)
	}
	switch {
	case cr:
		// The value may end here, after a carriage return that ends it, or
		// go on with one of the others.
		tail := `\r`
		if len(others) > 0 {
			more := apart(others)
			if !full {
				more += ".*"
			}
			tail = more + "|" + tail
		}
		return closed(before, "("+tail+")?")
	case len(others) == 0 && at:
		return closed(before, "")
	case full:
		return before + apart(others) + "?"
	}
	return closed(before, "("+apart(others)+".*)?")
}

// between rewrites "\\b.*" and ".*\\b" inside a pattern. Where both sides of
// the ".*" can be empty, a character of the far side gives the boundary; else
// one character that is no word's has to stand beside the word. What it cannot
// tell stays.
func between(branch string) string {
	const gap = edge + ".*" + edge
	for from := 0; ; {
		i := strings.Index(branch[from:], edge)
		if i < 0 {
			return branch
		}
		i += from
		before, after := branch[:i], branch[i:]
		from = i + len(edge)
		if escaped(branch, i) {
			continue
		}
		rest, dotted := strings.CutPrefix(after, edge+".*")
		switch {
		case strings.HasPrefix(after, gap) && wordLast(before) && wordFirst(after[len(gap):]):
			return between(before + other + "(.*" + other + ")?" + after[len(gap):])
		case dotted && wordLast(before) && !strings.HasPrefix(rest, edge):
			switch {
			case rest == "" || nonWordFirst(rest):
				return between(before + "(" + other + ".*)?" + rest)
			case wordFirst(rest):
				return between(before + other + ".*" + rest)
			}
		case strings.HasSuffix(before, ".*") && !escaped(before, len(before)-2) && wordFirst(after[len(edge):]):
			head := before[:len(before)-2]
			switch {
			case head == "" || head == "^" || nonWordLast(head):
				return between(head + "(.*" + other + ")?" + after[len(edge):])
			case wordLast(head):
				return between(head + ".*" + other + after[len(edge):])
			}
		}
	}
}

// reanchor is the inverse of unanchored: a whole-value pattern that spells
// what may stand at an edge as a pattern, for a part of the value, with that
// edge. ok is false for a pattern that spells none.
func reanchor(pattern string) (out string, ok bool) {
	if len(topBranches(pattern)) > 1 || anchored(pattern) {
		return "", false
	}
	out, start := startEdge(pattern)
	out, end := endEdge(out)
	const gap = other + "(.*" + other + ")?"
	middle := false
	for i := strings.Index(out, gap); i >= 0; i = strings.Index(out, gap) {
		if !wordLast(out[:i]) || !wordFirst(out[i+len(gap):]) {
			break
		}
		out, middle = out[:i]+edge+".*"+edge+out[i+len(gap):], true
	}
	for _, gap := range []struct {
		spelled string
		beside  func(before, after string) bool
		read    string
	}{
		{"(" + other + ".*)?", func(b, a string) bool { return wordLast(b) && (a == "" || nonWordFirst(a)) }, edge + ".*"},
		{other + ".*", func(b, a string) bool { return wordLast(b) && wordFirst(a) }, edge + ".*"},
		{".*" + other, func(b, a string) bool { return wordLast(b) && wordFirst(a) }, ".*" + edge},
	} {
		for i := strings.Index(out, gap.spelled); i >= 0; i = strings.Index(out, gap.spelled) {
			if !gap.beside(out[:i], out[i+len(gap.spelled):]) {
				break
			}
			out, middle = out[:i]+gap.read+out[i+len(gap.spelled):], true
		}
	}
	if !start && !end && !middle {
		return "", false
	}
	if !start {
		if after, found := strings.CutPrefix(out, anything); found {
			out = after
		} else {
			out = "^" + out
		}
	}
	if !end {
		if before, found := strings.CutSuffix(out, anything); found && !escaped(out, len(before)) {
			out = before
		} else {
			out += "$"
		}
	}
	return out, true
}

// startEdge reads "(.*x)?" at the start as "(^|x)" or "\b".
func startEdge(pattern string) (string, bool) {
	close := closingGroup(pattern)
	if close < 0 || !strings.HasPrefix(pattern, "("+anything) || !strings.HasPrefix(pattern[close+1:], "?") {
		return pattern, false
	}
	x, after := pattern[1+len(anything):close], pattern[close+2:]
	switch {
	case x == other:
		if wordFirst(after) {
			return edge + after, true
		}
		return pattern, false
	}
	inner, own := group(x)
	if !own {
		return pattern, false
	}
	alternatives := topBranches(inner)
	out := []string{"^"}
	for _, a := range alternatives {
		if a == other {
			if !wordFirst(after) {
				return pattern, false
			}
			a = edge
		}
		out = append(out, a)
	}
	return "(" + strings.Join(out, "|") + ")" + after, true
}

// endEdge reads "(x.*)?" at the end as "(x|$)" or "\b".
func endEdge(pattern string) (string, bool) {
	rest, found := strings.CutSuffix(pattern, "?")
	if !found || !strings.HasSuffix(rest, anything+")") {
		return pattern, false
	}
	open := opening(rest)
	if open < 0 {
		return pattern, false
	}
	before, x := rest[:open], rest[open+1:len(rest)-len(anything)-1]
	switch {
	case x == other:
		if wordLast(before) {
			return before + edge, true
		}
		return pattern, false
	}
	inner, own := group(x)
	if !own {
		return pattern, false
	}
	alternatives := topBranches(inner)
	out := []string{}
	boundary := false
	for _, a := range alternatives {
		if a == other {
			if !wordLast(before) {
				return pattern, false
			}
			a, boundary = edge, true
		}
		out = append(out, a)
	}
	if !boundary {
		out = append(out, "$")
	}
	return before + "(" + strings.Join(out, "|") + ")", true
}

// opening returns the index of the "(" that the last ")" closes, or -1.
func opening(pattern string) int {
	var open []int
	at := -1
	outside(pattern, func(i int, c byte, _ int) {
		switch c {
		case '(':
			open = append(open, i)
		case ')':
			if len(open) == 0 {
				return
			}
			if i == len(pattern)-1 {
				at = open[len(open)-1]
			}
			open = open[:len(open)-1]
		}
	})
	return at
}

// quantifies reports whether s starts with a quantifier.
func quantifies(s string) bool { return s != "" && strings.IndexByte("*+?{", s[0]) >= 0 }

func isWord(c byte) bool { return c == '_' || isLetterOrDigit(c) }

// wordFirst reports whether every text the pattern matches starts with a
// character of a word.
func wordFirst(pattern string) bool {
	switch {
	case pattern == "":
		return false
	case isWord(pattern[0]):
		return !quantifies(pattern[1:]) || pattern[1] == '+'
	case strings.HasPrefix(pattern, `\w`), strings.HasPrefix(pattern, `\d`):
		return !quantifies(pattern[2:]) || pattern[2] == '+'
	case pattern[0] == '(':
		close := closingGroup(pattern)
		if close < 0 || quantifies(pattern[close+1:]) && pattern[close+1] != '+' {
			return false
		}
		inner, ok := group(pattern[:close+1])
		return ok && !slices.ContainsFunc(topBranches(inner), func(b string) bool { return !wordFirst(b) })
	}
	return false
}

// wordLast is wordFirst for the last character.
func wordLast(pattern string) bool {
	if n := len(pattern); n > 0 && pattern[n-1] == '+' && !escaped(pattern, n-1) {
		pattern = pattern[:n-1]
	}
	n := len(pattern)
	switch {
	case n == 0:
		return false
	case pattern[n-1] == ')' && !escaped(pattern, n-1):
		open := opening(pattern)
		if open < 0 {
			return false
		}
		inner, ok := group(pattern[open:])
		return ok && !slices.ContainsFunc(topBranches(inner), func(b string) bool { return !wordLast(b) })
	case isWord(pattern[n-1]):
		// A letter after a backslash is a class or a character of its own.
		return !escaped(pattern, n-1) || pattern[n-1] == 'w' || pattern[n-1] == 'd'
	}
	return false
}

// repetition is a counted quantifier at the start of a pattern.
var repetition = regexp.MustCompile(`^\{[0-9]+(,[0-9]*)?\}`)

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
		case c == '{':
			// Only "{n}", "{n,}" and "{n,m}" repeat; else it is a brace.
			if repeat := repetition.FindString(pattern[i:]); repeat != "" {
				b.WriteString(repeat)
				i, quantified = i+len(repeat)-1, true
				continue
			}
			b.WriteByte('\\')
		case c == '}':
			b.WriteByte('\\')
		case c == '*' || c == '+' || c == '?':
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
