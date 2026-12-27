package plan

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// regexForm is a regular expression in the parts that have one spelling
// each: (?i)^(?:a.*)$ and a whole-value "a.*" are one test.
type regexForm struct {
	ci      bool   // letter case is ignored
	dotAll  bool   // the dot also stands for a line break
	dialect bool   // the line-break question is left out (Loose.Dialect)
	flags   string // other flags, as written; the body is then left as it is
	start   bool   // a match begins at the start of the value
	end     bool   // a match ends at the end of the value
	whole   bool   // Lucene's kind: "^" and "$" fix nothing, its own operators do
	quoted  bool   // a quoted run (\Q...\E) is in it; the expression is left as it is
	core    string
}

// asWritten reports whether the body is left as it is written: nothing is
// read out of it and no rule rewrites it.
func (f regexForm) asWritten() bool { return f.flags != "" || f.quoted }

// quotedRun reports whether an expression holds the start of a quoted run:
// between \Q and \E every character is text, an anchor and a brace too, so
// none of the rules for operators holds there.
func quotedRun(pattern string) bool {
	for i := 0; i+1 < len(pattern); i++ {
		if pattern[i] == '\\' {
			if pattern[i+1] == 'Q' {
				return true
			}
			i++
		}
	}
	return false
}

// otherFlags are the inline flags that change how the body reads (lines,
// white space, greed): an expression with one of them is not taken apart.
const otherFlags = "mxU"

// readRegex takes a regular expression apart. whole is set for one that must
// match the whole value: that is Lucene's kind (EQL), which has no flags in
// its text and whose dot is any character. With dialect set, every dot counts
// as any character.
func readRegex(pattern string, whole, dialect bool) regexForm {
	f := regexForm{core: pattern, dotAll: dialect, dialect: dialect, whole: whole}
	if quotedRun(pattern) {
		f.quoted = true
		return f
	}
	switch {
	case whole:
		f.start, f.end, f.dotAll = true, true, true
		f.core = plainEscapes(f.core)
	default:
		// One flag group or several in a row say the same, and so does a
		// group with flags around everything.
		for {
			rest, ok := strings.CutPrefix(f.core, "(?")
			if !ok {
				break
			}
			end := strings.IndexAny(rest, "):")
			if end <= 0 || strings.Trim(rest[:end], "is"+otherFlags) != "" {
				break
			}
			flags, body := rest[:end], rest[end+1:]
			if rest[end] == ':' {
				around := "(?:" + body
				if body = unwrapped(around); body == around {
					break
				}
			}
			for _, flag := range flags {
				switch flag {
				case 'i':
					f.ci = true
				case 's':
					f.dotAll = true
				default:
					f.flags += string(flag)
				}
			}
			f.core = body
		}
		if strings.Contains(f.flags, "x") {
			// Laid out with spaces and remarks: without them it says the same.
			f.flags, f.core = strings.ReplaceAll(f.flags, "x", ""), laidOut(f.core)
		}
		if f.flags != "" {
			return f
		}
		f.core = bracesAsText(textEnds(controlEscapes(plainEscapes(numbered(f.core)))))
		if alternates(f.core) {
			// Nothing reads what a group of a test holds: a group with a
			// number around an alternative is a group without one.
			f.core = uncaptured(namedGroups(f.core))
			f.branches()
		} else {
			if rest, ok := strings.CutPrefix(f.core, "^"); ok {
				f.start, f.core = true, rest
			}
			if n := len(f.core); n > 0 && f.core[n-1] == '$' && !escapedAt(f.core, n-1) {
				f.end, f.core = true, f.core[:n-1]
			}
		}
	}
	for {
		before := f.core
		f.core = unwrapped(f.core)
		if !alternates(f.core) {
			f.trim()
		}
		if f.core == before {
			return f
		}
	}
}

// branches takes the two ends out of a choice in which every alternative is
// fixed there: (?:^a$)|(?:^b$) is ^(?:a|b)$.
func (f *regexForm) branches() {
	var parts []string
	last := 0
	scanRegex(f.core, func(i, depth int) bool {
		if f.core[i] == '|' && depth == 0 {
			parts = append(parts, f.core[last:i])
			last = i + 1
		}
		return false
	})
	parts = append(parts, f.core[last:])
	start, end := true, true
	for i, part := range parts {
		for inside := unwrapped(part); inside != part; inside = unwrapped(part) {
			part = inside
		}
		if alternates(part) {
			return
		}
		n := len(part)
		start = start && strings.HasPrefix(part, "^")
		end = end && n > 0 && part[n-1] == '$' && !escapedAt(part, n-1)
		parts[i] = part
	}
	if !start && !end {
		return
	}
	for i, part := range parts {
		if start {
			part = part[1:]
		}
		if end {
			part = part[:len(part)-1]
		}
		parts[i] = part
	}
	f.start, f.end, f.core = start, end, strings.Join(parts, "|")
}

// trim takes "any text" off the two ends: before an open end it changes
// nothing, and at a fixed end it opens that end when the dot is any
// character.
func (f *regexForm) trim() {
	for {
		rest, ok := strings.CutPrefix(f.core, ".*")
		if !ok || f.start && !f.dotAll || strings.HasPrefix(rest, "+") {
			break
		}
		f.core, f.start = strings.TrimPrefix(rest, "?"), false
	}
	for {
		n, cut := len(f.core), 0
		switch {
		case strings.HasSuffix(f.core, ".*?"):
			cut = 3
		case strings.HasSuffix(f.core, ".*"):
			cut = 2
		}
		if cut == 0 || f.end && !f.dotAll || escapedAt(f.core, n-cut) {
			break
		}
		f.core, f.end = f.core[:n-cut], false
	}
}

// glob returns the wildcard pattern the expression says, when it says no more
// than one: literal text, "." and ".*", with a dot that is any character.
func (f regexForm) glob() ([]GlobTok, bool) {
	if f.asWritten() {
		return nil, false
	}
	tokens, ok := globOf(f.core, f.dotAll)
	if !ok {
		return nil, false
	}
	if !f.start {
		tokens = append([]GlobTok{{Any: true}}, tokens...)
	}
	if !f.end {
		tokens = append(tokens, GlobTok{Any: true})
	}
	return tokens, true
}

// maxRegexExpansions bounds the predicates or wildcard patterns one regular
// expression is spelled out as, before equivalent parts are combined.
const maxRegexExpansions = 32

// LowerRegexLookaheads lowers an assertion-only SPL Boolean regex at one
// unique start position to same-start body searches. It preserves complete
// bodies and source flavor; it adds no end anchor or full-match requirement.
// On success the result owns its nodes and slices independently of m and its
// siblings. On refusal it returns nil, false and leaves m unchanged.
func LowerRegexLookaheads(m *Match) (Expr, bool) {
	if m == nil || m.Kind != Regex || m.Flavor != SPL || m.Full || m.CI || m.X == nil || !derived(m.X) {
		return nil, false
	}
	lit, ok := m.Pattern.(*Lit)
	if !ok || lit.Kind != String {
		return nil, false
	}
	anchor, rest := "", lit.Text
	switch {
	case strings.HasPrefix(rest, "^"):
		anchor, rest = "^", rest[1:]
	case strings.HasPrefix(rest, `\A`):
		anchor, rest = `\A`, rest[2:]
	default:
		return nil, false
	}
	var bodies []string
	for rest != "" {
		if len(bodies) == maxRegexExpansions || !strings.HasPrefix(rest, "(?=") {
			return nil, false
		}
		end := -1
		scanRegex(rest, func(i, depth int) bool {
			if rest[i] == ')' && depth == 0 {
				end = i
				return true
			}
			return false
		})
		if end < 3 || !lookaheadBody(rest[3:end]) {
			return nil, false
		}
		bodies = append(bodies, rest[3:end])
		rest = rest[end+1:]
	}
	if len(bodies) == 0 {
		return nil, false
	}
	items := make([]Expr, len(bodies))
	for i, body := range bodies {
		child := Map(m, func(e Expr) Expr { return e }).(*Match)
		pattern := *lit
		pattern.Text = anchor + body
		child.Pattern = &pattern
		items[i] = child
	}
	if len(items) == 1 {
		return items[0], true
	}
	return &And{Span: m.Span, Items: items}, true
}

// lookaheadBody admits a literal, prefix+class, or prefix+.*+class in common
// printable ASCII pattern syntax. This restricts patterns, never string data.
func lookaheadBody(body string) bool {
	i := 0
	for i < len(body) && body[i] >= ' ' && body[i] <= '~' && !strings.ContainsRune(`\.^$*+?{}[]()|`, rune(body[i])) {
		i++
	}
	if i == len(body) {
		return i > 0
	}
	if strings.HasPrefix(body[i:], ".*") {
		i += 2
	}
	if i >= len(body) || body[i] != '[' || body[len(body)-1] != ']' {
		return false
	}
	class := body[i+1 : len(body)-1]
	if class == "" || class[0] == '^' || strings.Contains(class, "&&") || strings.Contains(class, "--") || strings.Contains(class, "~~") {
		return false
	}
	for j := 0; j < len(class); j++ {
		if class[j] < ' ' || class[j] > '~' || strings.ContainsRune(`\[]`, rune(class[j])) {
			return false
		}
	}
	for j := 0; j < len(class); j++ {
		if class[j] == '-' {
			return false
		}
		if j+1 < len(class) && class[j+1] == '-' {
			if j+2 >= len(class) || class[j+2] == '-' || class[j] > class[j+2] {
				return false
			}
			j += 2
		}
	}
	return true
}

// The marks of a spelled-out expression beside its literal characters.
const (
	runMark   rune = -1 - iota // ".*"
	oneMark                    // "."
	startMark                  // "^"
	endMark                    // "$"
)

// globs returns the wildcard patterns of which the expression says that one
// matches, when it says no more than that: literal text, "." and ".*" with a
// dot that is any character, a choice, and "^" and "$" at the ends of an
// alternative. A choice inside text is spelled out: "a(?:b|c)" is "ab" or
// "ac". A pattern that is any text alone is not one: it says something else
// about a row without the value.
func (f regexForm) globs() ([][]GlobTok, bool) {
	if f.asWritten() {
		return nil, false
	}
	p := &regexSpeller{text: []rune(f.core), whole: f.whole}
	choices, ok := p.choice()
	if !ok || p.at != len(p.text) {
		return nil, false
	}
	var all [][]GlobTok
	for _, marks := range choices {
		start, end := f.start, f.end
		if len(marks) > 0 && marks[0] == startMark {
			start, marks = true, marks[1:]
		}
		if n := len(marks); n > 0 && marks[n-1] == endMark {
			end, marks = true, marks[:n-1]
		}
		var tokens []GlobTok
		literal := false
		run := func() {
			if n := len(tokens); n == 0 || !tokens[n-1].Any {
				tokens = append(tokens, GlobTok{Any: true})
			}
		}
		if !start {
			run()
		}
		for i, mark := range marks {
			switch mark {
			case startMark, endMark:
				return nil, false
			case runMark:
				// Any text at an open end changes nothing; elsewhere it is
				// any text only when the dot is any character.
				open := i == 0 && !start || i == len(marks)-1 && !end
				if !open && !f.dotAll {
					return nil, false
				}
				run()
			case oneMark:
				if !f.dotAll {
					return nil, false
				}
				tokens = append(tokens, GlobTok{One: true})
			default:
				literal = true
				if n := len(tokens); n > 0 && !tokens[n-1].Any && !tokens[n-1].One {
					tokens[n-1].Lit += string(mark)
				} else {
					tokens = append(tokens, GlobTok{Lit: string(mark)})
				}
			}
		}
		if !end {
			run()
		}
		if !literal {
			return nil, false
		}
		all = append(all, tokens)
	}
	return all, true
}

// regexSpeller spells a regular expression out: every text it can stand for,
// as literal characters and marks.
type regexSpeller struct {
	text  []rune
	at    int
	whole bool
}

// choice reads "a|b".
func (p *regexSpeller) choice() ([][]rune, bool) {
	var all [][]rune
	for {
		one, ok := p.sequence()
		if !ok {
			return nil, false
		}
		all = append(all, one...)
		if len(all) > maxRegexExpansions {
			return nil, false
		}
		if p.at == len(p.text) || p.text[p.at] != '|' {
			return all, true
		}
		p.at++
	}
}

// sequence reads the parts of one alternative, each with every way of the
// part before it.
func (p *regexSpeller) sequence() ([][]rune, bool) {
	all := [][]rune{nil}
	for p.at < len(p.text) && p.text[p.at] != '|' && p.text[p.at] != ')' {
		next, ok := p.atom()
		if !ok || len(all)*len(next) > maxRegexExpansions {
			return nil, false
		}
		var joined [][]rune
		for _, head := range all {
			for _, tail := range next {
				joined = append(joined, append(append([]rune(nil), head...), tail...))
			}
		}
		all = joined
	}
	return all, true
}

func (p *regexSpeller) atom() ([][]rune, bool) {
	r := p.text[p.at]
	p.at++
	one := func(r rune) ([][]rune, bool) { return [][]rune{{r}}, true }
	switch r {
	case '(':
		if p.at < len(p.text) && p.text[p.at] == '?' {
			if p.at+1 >= len(p.text) || p.text[p.at+1] != ':' {
				return nil, false // a group that says more than "together"
			}
			p.at += 2
		}
		inside, ok := p.choice()
		if !ok || p.at == len(p.text) || p.repeated(p.at+1) {
			return nil, false
		}
		p.at++
		return inside, true
	case '.':
		if p.at == len(p.text) || p.text[p.at] != '*' {
			if p.repeated(p.at) {
				return nil, false
			}
			return one(oneMark)
		}
		p.at++
		if p.at < len(p.text) && p.text[p.at] == '?' {
			p.at++ // as little or as much as it can, the same rows match
		}
		if p.repeated(p.at) {
			return nil, false
		}
		return one(runMark)
	case '^', '$':
		if p.whole {
			return nil, false
		}
		if r == '^' {
			return one(startMark)
		}
		return one(endMark)
	case '\\':
		if p.at == len(p.text) {
			return nil, false
		}
		r = p.text[p.at]
		p.at++
		// A letter, a digit or "_" after a backslash is a class or a special.
		if r == '_' || r < 0x80 && letterOrDigit(byte(r)) || p.repeated(p.at) {
			return nil, false
		}
		return one(r)
	case '[', ']', '{', '}', '+', '*', '?':
		return nil, false
	}
	if p.repeated(p.at) || p.whole && strings.ContainsRune(LuceneOperators, r) {
		return nil, false
	}
	return one(r)
}

// repeated reports whether what ends before at is repeated or optional.
func (p *regexSpeller) repeated(at int) bool {
	return at < len(p.text) && strings.ContainsRune("*+?{", p.text[at])
}

// RegexGlobs returns the wildcard patterns that a test with a regular
// expression says, one of which has to match, for a writer whose language has
// no regular expressions. ci is set when the expression ignores letter case.
// nearly is set when the patterns say the same only if "any character" may be
// a line break too (NoteRegexDialect).
func RegexGlobs(m *Match) (globs [][]GlobTok, ci, nearly, ok bool) {
	lit, isText := m.Pattern.(*Lit)
	if m.Kind != Regex || !isText || lit.Kind != String || m.Flavor == EQL && luceneOnly(lit.Text) {
		return nil, false, false, false
	}
	for _, dialect := range []bool{false, true} {
		form := readRegex(lit.Text, m.Full, dialect)
		if tokens, one := form.glob(); one {
			return [][]GlobTok{tokens}, form.ci, dialect, true
		}
		if globs, ok = form.globs(); ok {
			return globs, form.ci, dialect, true
		}
	}
	return nil, false, false, false
}

// termBoundaries are the spellings of "a character that ends a term": one
// that is no letter and no digit. The pages on term tests say "alphanumeric"
// and do not say of which script, so the class of ASCII and the class of
// every script are the same boundary here.
var termBoundaries = []string{`[^0-9A-Za-z]`, `[^A-Za-z0-9]`, `[^a-zA-Z0-9]`, `[^0-9a-zA-Z]`, `[^\p{L}\p{N}]`, `[^\p{N}\p{L}]`}

// term returns the term test the expression says, when it is the spelling of
// one: plain text with the end of a term on both sides (a term), before it
// (the start of a term) or after it (the end of a term). The end of a term is
// a boundary character or that end of the value:
//
//	(^|B)text($|B)          where a match may begin anywhere
//	^(.*B)?text(B.*)?$      for the whole value, with a dot that is any character
func (f regexForm) term() (kind MatchKind, text string, ok bool) {
	if f.asWritten() {
		return "", "", false
	}
	cut := func(s string, spellings []string, prefix bool) (string, bool) {
		for _, spelling := range spellings {
			for _, group := range []string{"(", "(?:"} {
				part := strings.Replace(spelling, "(", group, 1)
				if prefix && strings.HasPrefix(s, part) {
					return s[len(part):], true
				}
				if !prefix && strings.HasSuffix(s, part) {
					return s[:len(s)-len(part)], true
				}
			}
		}
		return s, false
	}
	core, before, after := f.core, false, false
	for _, b := range termBoundaries {
		if !before {
			if !f.start {
				core, before = cut(core, []string{"(^|" + b + ")", "(" + b + "|^)"}, true)
			} else if f.dotAll {
				core, before = cut(core, []string{"(.*" + b + ")?"}, true)
			}
		}
		if !after {
			if !f.end {
				core, after = cut(core, []string{"($|" + b + ")", "(" + b + "|$)"}, false)
			} else if f.dotAll {
				core, after = cut(core, []string{"(" + b + ".*)?"}, false)
			}
		}
	}
	switch {
	case before && after:
		kind = Term
	case before && !f.end:
		kind = TermPrefix
	case after && !f.start:
		kind = TermSuffix
	default:
		return "", "", false
	}
	tokens, plain := globOf(core, f.dotAll)
	if !plain || len(tokens) != 1 || tokens[0].Any || tokens[0].One {
		return "", "", false
	}
	return kind, tokens[0].Lit, true
}

// text writes the expression in its one spelling. Letter case is not part of
// it: the test carries that mark.
func (f regexForm) text() string {
	if f.quoted {
		return f.core
	}
	core := greedy(uncaptured(plainEscapes(namedGroups(f.core))))
	// A group around everything groups nothing.
	for inside := unwrapped(core); inside != core; inside = unwrapped(core) {
		core = inside
	}
	flags := f.flags
	if f.dotAll && !f.dialect && hasDot(core) {
		flags = "s" + flags
	}
	var b strings.Builder
	if flags != "" {
		b.WriteString("(?" + flags + ")")
	}
	if f.start {
		b.WriteByte('^')
	}
	if (f.start || f.end) && alternates(core) {
		b.WriteString("(?:" + core + ")")
	} else {
		b.WriteString(core)
	}
	if f.end {
		b.WriteByte('$')
	}
	return b.String()
}

// laidOut takes the layout out of an expression written with the flag "x":
// white space and remarks ("# ..." to the end of the line) outside a set of
// characters. A space with a backslash before it stays.
func laidOut(s string) string {
	var b strings.Builder
	class := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			b.WriteByte(c)
			i++
			b.WriteByte(s[i])
		case class:
			class = c != ']'
			b.WriteByte(c)
		case c == '[':
			class = true
			b.WriteByte(c)
		case c == '#':
			for i+1 < len(s) && s[i+1] != '\n' {
				i++
			}
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// counts matches the inside of a counted repetition: {2}, {2,}, {2,5}.
var counts = regexp.MustCompile(`^\d+(,\d*)?$`)

// greedy drops the marks that make a repetition take as little as it can
// ("+?", "*?", "??", "{2,}?"). Whether an expression matches does not depend
// on them; what a group holds does, so this is for expressions that only test.
func greedy(s string) string {
	var b strings.Builder
	at, after := 0, -1 // after: the place right behind a repetition
	scanRegex(s, func(i, depth int) bool {
		switch c := s[i]; {
		case c == '?' && after == i:
			b.WriteString(s[at:i])
			at, after = i+1, -1
		case c == '*' || c == '+':
			after = i + 1
		case c == '?' && (i == 0 || s[i-1] != '('):
			after = i + 1
		case c == '}':
			after = -1
			if open := strings.LastIndexByte(s[:i], '{'); open > 0 && counts.MatchString(s[open+1:i]) && !escapedAt(s, open) &&
				!(open >= 2 && s[open-2] == '\\' && strings.IndexByte("pPx", s[open-1]) >= 0) {
				after = i + 1
			}
		default:
			after = -1
		}
		return false
	})
	b.WriteString(s[at:])
	return b.String()
}

// refersBack matches a reference to an earlier group: \1, \k<name>, (?P=name).
var refersBack = regexp.MustCompile(`\\[1-9]|\\k<|\(\?P=`)

// uncaptured writes the groups of an expression that only tests without their
// numbers and names: nothing reads what they hold. An expression that refers
// back to a group stays as it is.
func uncaptured(s string) string {
	if refersBack.MatchString(s) {
		return s
	}
	var b strings.Builder
	at := 0
	scanRegex(s, func(i, depth int) bool {
		if s[i] != '(' {
			return false
		}
		rest := s[i+1:]
		switch {
		case !strings.HasPrefix(rest, "?"):
			b.WriteString(s[at:i+1] + "?:")
			at = i + 1
		case groupName.MatchString(rest):
			b.WriteString(s[at:i+1] + "?:")
			at = i + 1 + len(groupName.FindString(rest))
		}
		return false
	})
	b.WriteString(s[at:])
	return b.String()
}

// scanRegex calls visit for every character of a regular expression that is
// not escaped and not inside a character class, with the number of groups
// open around it. A bracket and its partner get the same number. It stops
// when visit returns true.
func scanRegex(s string, visit func(i, depth int) bool) {
	depth, class := 0, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i++
		case class:
			class = c != ']'
		case c == '[':
			class = true
			// A closing bracket that comes first stands for itself.
			if i+1 < len(s) && s[i+1] == '^' {
				i++
			}
			if i+1 < len(s) && s[i+1] == ']' {
				i++
			}
		default:
			if c == ')' {
				depth--
			}
			if visit(i, depth) {
				return
			}
			if c == '(' {
				depth++
			}
		}
	}
}

// alternates reports whether the expression is a choice at its top level.
func alternates(s string) bool {
	found := false
	scanRegex(s, func(i, depth int) bool {
		found = s[i] == '|' && depth == 0
		return found
	})
	return found
}

// hasDot reports whether the expression has a dot that stands for a character.
func hasDot(s string) bool {
	found := false
	scanRegex(s, func(i, _ int) bool {
		found = s[i] == '.'
		return found
	})
	return found
}

// unwrapped returns the inside of an expression that is one group without a
// name or number around everything.
func unwrapped(s string) string {
	if !strings.HasPrefix(s, "(?:") {
		return s
	}
	closes := -1
	scanRegex(s, func(i, depth int) bool {
		if s[i] == ')' && depth == 0 {
			closes = i
		}
		return closes >= 0
	})
	if closes != len(s)-1 {
		return s
	}
	return s[len("(?:") : len(s)-1]
}

// wholeGroup returns the inside of an expression that is one capture group
// around everything, and the expression itself when it is not.
func wholeGroup(s string) string {
	if !strings.HasPrefix(s, "(") || strings.HasPrefix(s, "(?") {
		return s
	}
	closes := -1
	scanRegex(s, func(i, depth int) bool {
		if s[i] == ')' && depth == 0 {
			closes = i
		}
		return closes >= 0
	})
	if closes != len(s)-1 {
		return s
	}
	return s[1 : len(s)-1]
}

// escapedAt reports whether the character at i has a backslash that escapes it.
func escapedAt(s string, i int) bool {
	n := 0
	for i > n && s[i-1-n] == '\\' {
		n++
	}
	return n%2 == 1
}

// needlessEscapes are the characters that stand for themselves with a
// backslash before them in every dialect, and without one in every dialect
// but the one that has LuceneOperators (see luceneOnly).
const needlessEscapes = "/:=!%,;'\"_`&@#~<>"

// luceneOnly reports whether a regular expression of EQL uses one of the
// operators only its dialect has. Such an expression says something else than
// its text does in any other dialect.
func luceneOnly(pattern string) bool {
	found := false
	scanRegex(pattern, func(i, depth int) bool {
		found = strings.IndexByte(LuceneOperators, pattern[i]) >= 0
		return found
	})
	return found
}

// textEnds writes the start and the end of the text, "\A" and "\z", as "^"
// and "$". They are the same places in an expression without the flag for
// lines, the only kind that is taken apart. Inside a character class nothing
// changes.
func textEnds(s string) string {
	if !strings.Contains(s, `\A`) && !strings.Contains(s, `\z`) {
		return s
	}
	var b strings.Builder
	class := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			switch next := s[i+1]; {
			case class:
				b.WriteByte(c)
				b.WriteByte(next)
			case next == 'A':
				b.WriteByte('^')
			case next == 'z':
				b.WriteByte('$')
			default:
				b.WriteByte(c)
				b.WriteByte(next)
			}
			i++
			continue
		}
		switch {
		case class:
			class = c != ']'
		case c == '[':
			class = true
		}
		b.WriteByte(c)
	}
	return b.String()
}

// repeats matches the braces that repeat what stands before them: {2},
// {2,} and {2,5}.
var repeats = regexp.MustCompile(`^\{[0-9]+(,[0-9]*)?\}`)

// bracesAsText writes a brace that repeats nothing with a backslash: "a{x}"
// and "a\{x\}" are the same text. One dialect needs the backslash (Lucene),
// the others take the brace as it is. A closing brace is text wherever it
// does not end a repetition. Inside a character class nothing changes, and
// "{,5}" stays as written: the dialects do not agree on it.
func bracesAsText(s string) string {
	if !strings.ContainsAny(s, "{}") {
		return s
	}
	var b strings.Builder
	class := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			b.WriteByte(c)
			b.WriteByte(s[i+1])
			i++
			continue
		}
		switch {
		case class:
			class = c != ']'
		case c == '[':
			class = true
		case c == '{':
			if n := len(repeats.FindString(s[i:])); n > 0 {
				b.WriteString(s[i : i+n])
				i += n - 1
				continue
			}
			if strings.HasPrefix(s[i:], "{,") {
				return s
			}
			b.WriteByte('\\')
		case c == '}':
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	return b.String()
}

// plainEscapes drops the backslash before a character that needs none ("\/").
// A hyphen needs one only inside a character class.
func plainEscapes(s string) string {
	var b strings.Builder
	class := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			next := s[i+1]
			if strings.IndexByte(needlessEscapes, next) < 0 && (next != '-' || class) {
				b.WriteByte(c)
			}
			b.WriteByte(next)
			i++
			continue
		}
		switch {
		case class:
			class = c != ']'
		case c == '[':
			class = true
		}
		b.WriteByte(c)
	}
	return b.String()
}

// byNumber matches a character written by its number to the base sixteen:
// \x41, \x{1F300}, \u00e9.
var byNumber = regexp.MustCompile(`^(?:x([0-9A-Fa-f]{2})|x\{([0-9A-Fa-f]{1,6})\}|u([0-9A-Fa-f]{4}))`)

// numbered writes a character that is given by its number as the character.
// One that says something else on its own in a regular expression keeps a
// backslash. Not for Lucene's dialect, where a backslash before a letter
// gives that letter.
func numbered(s string) string {
	if !strings.Contains(s, `\x`) && !strings.Contains(s, `\u`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		m := byNumber.FindStringSubmatch(s[i+1:])
		if m == nil {
			b.WriteString(s[i : i+2])
			i++
			continue
		}
		code, _ := strconv.ParseUint(m[1]+m[2]+m[3], 16, 32)
		r := rune(code)
		if !utf8.ValidRune(r) {
			b.WriteString(s[i : i+2])
			i++
			continue
		}
		if r > ' ' && r < 0x7f && !letterOrDigit(byte(r)) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
		i += len(m[0])
	}
	return b.String()
}

// letterOrDigit reports whether a character is a letter or a digit of ASCII:
// one that says nothing else in a regular expression.
func letterOrDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// controlEscapes writes the escapes for a line break, a tab and a carriage
// return as the characters they stand for. Not for Lucene's dialect, where a
// backslash before a letter gives that letter.
func controlEscapes(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// needsCharacter reports whether a regular expression cannot match empty
// text. For one that Go's engine does not read the answer is no: nothing is
// known about it.
func needsCharacter(pattern string, whole bool) bool {
	if whole {
		pattern = "^(?:" + pattern + ")$"
	}
	re, err := regexp.Compile(pattern)
	return err == nil && !re.MatchString("")
}

// groupName matches what follows the bracket of a named capture group, in
// either notation: ?<name> and ?P<name>.
var groupName = regexp.MustCompile(`^\?P?<([A-Za-z_][A-Za-z0-9_]*)>`)

// namedGroups writes the named capture groups of a regular expression in one
// of the two notations for them.
func namedGroups(regex string) string { return strings.ReplaceAll(regex, "(?P<", "(?<") }

// captureGroups numbers the capture groups of a regular expression as a
// match returns them: byName holds the numbers of the groups of every name
// (alternatives may share one), names the places where each name starts.
func captureGroups(s string) (byName map[string][]int, names []Span) {
	byName = map[string][]int{}
	count := 0
	scanRegex(s, func(i, _ int) bool {
		if s[i] != '(' {
			return false
		}
		rest := s[i+1:]
		switch m := groupName.FindStringSubmatch(rest); {
		case m != nil:
			count++
			byName[m[1]] = append(byName[m[1]], count)
			names = append(names, Span{Start: i + 1, End: i + 1 + len(m[0])})
		case !strings.HasPrefix(rest, "?"):
			count++
		}
		return false
	})
	return byName, names
}

// unnamedGroups writes every named capture group without its name. The text a
// group returns by its number is the same. An expression that refers to a
// group by name stays as it is.
func unnamedGroups(regex string) string {
	if strings.Contains(regex, `\k<`) || strings.Contains(regex, "(?P=") {
		return namedGroups(regex)
	}
	_, names := captureGroups(regex)
	var b strings.Builder
	at := 0
	for _, name := range names {
		b.WriteString(regex[at:name.Start])
		at = name.End
	}
	b.WriteString(regex[at:])
	return b.String()
}

// globOf reads a regular expression body that is nothing but literal text,
// "." and ".*". A dot is one character of a wildcard pattern only when it
// also stands for a line break.
func globOf(regex string, dotAll bool) (tokens []GlobTok, ok bool) {
	runes := []rune(regex)
	literal := func(r rune) {
		if n := len(tokens); n > 0 && !tokens[n-1].Any && !tokens[n-1].One {
			tokens[n-1].Lit += string(r)
			return
		}
		tokens = append(tokens, GlobTok{Lit: string(r)})
	}
	for i := 0; i < len(runes); i++ {
		switch r := runes[i]; {
		case r == '\\':
			i++
			if i == len(runes) || runes[i] < 0x80 && (runes[i] == '_' || runes[i] >= '0' && runes[i] <= '9' || runes[i] >= 'a' && runes[i] <= 'z' || runes[i] >= 'A' && runes[i] <= 'Z') {
				return nil, false // a class or a special escape
			}
			literal(runes[i])
		case r == '.':
			if !dotAll {
				return nil, false
			}
			if i+1 < len(runes) && runes[i+1] == '*' {
				i++
				if i+1 < len(runes) && runes[i+1] == '?' {
					i++ // lazy or greedy, the same rows match
				}
				tokens = append(tokens, GlobTok{Any: true})
				continue
			}
			if i+1 < len(runes) && strings.ContainsRune("+?{", runes[i+1]) {
				return nil, false
			}
			tokens = append(tokens, GlobTok{One: true})
		case strings.ContainsRune(`[](){}|+*?^$`, r):
			return nil, false
		default:
			literal(r)
		}
	}
	return tokens, true
}
