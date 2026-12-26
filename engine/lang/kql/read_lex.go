package kql

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/craftedsignal/query-converter/engine/plan"
)

type tokKind int

const (
	tEOF tokKind = iota
	tIdent
	tString
	tNumber
	tSpan // a number with a unit: 1h, 30min
	tOp
	tRaw // the raw content of datetime(...), time(...)
	tBad // an unterminated string or an unknown character
)

type token struct {
	kind  tokKind
	start int
	end   int
	text  string // the decoded value of a string, otherwise the source text
}

// comment is one "//" line comment.
type comment struct {
	start, end int // end excludes the line break
	own        bool
}

// chunk is one stretch of query text: the tokens up to the end of the text or
// up to text that is no longer part of this query.
type chunk struct {
	toks     []token
	comments []comment
	blocks   []plan.Span // "/* */" text, which KQL does not have
	end      int         // end of the last token or "/* */" block
	repaired []plan.Span // strings in typographic quotes
	// open is set when the chunk ends inside a string, a comment or a bracket.
	open bool
}

var lineContinuationWords = words("and or by on asc desc with in between has contains startswith endswith matches nulls to from step kind")

var operandWords = words("and or by on where filter extend project summarize join union lookup take limit top sort order distinct search render with from to in between contains has startswith endswith hasprefix hassuffix has_any has_all matches regex kind mv-expand mvexpand parse not let")

func words(list string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(list) {
		out[w] = true
	}
	return out
}

func isIdentStart(r rune) bool { return r == '_' || r == '$' || unicode.IsLetter(r) }
func isIdentRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}
func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isSpaceAt(text string, i int) int {
	switch text[i] {
	case ' ', '\t', '\r', '\n', '\f', '\v':
		return 1
	}
	if strings.HasPrefix(text[i:], "\u00a0") {
		return 2
	}
	return 0
}

func lineEnd(text string, i int) int {
	if n := strings.IndexByte(text[i:], '\n'); n >= 0 {
		return i + n
	}
	return len(text)
}

// commentEnd is the end of a line comment whose line ends at end. Trailing
// spaces stay: they belong to carried text.
func commentEnd(text string, end int) int {
	if end > 0 && text[end-1] == '\r' {
		return end - 1
	}
	return end
}

func trimRight(text string, start, end int) int {
	for end > start {
		r, size := utf8.DecodeLastRuneInString(text[start:end])
		if !unicode.IsSpace(r) {
			break
		}
		end -= size
	}
	return end
}

// ownLine reports whether only white space precedes i on its line.
func ownLine(text string, i int) bool {
	for i > 0 {
		c := text[i-1]
		if c == '\n' {
			return true
		}
		if c != ' ' && c != '\t' && c != '\r' && c != '\f' && c != 0xA0 && c != 0xC2 {
			return false
		}
		i--
	}
	return true
}

type lexer struct {
	text  string
	i     int
	depth int
	out   chunk
	// comments and blocks found after the last token; they join the chunk only
	// when another token follows.
	pendingComments []comment
	pendingBlocks   []plan.Span
	// statement is the first word of the statement being read.
	statement string
	newStmt   bool
}

// lexChunk reads the query that starts at from.
func lexChunk(text string, from int) chunk {
	l := &lexer{text: text, i: from, newStmt: true}
	l.out.end = from
	for {
		newline, blank := l.skip()
		if l.i >= len(text) {
			// Comments after the last token stay outside the chunk, but an
			// unfinished "/* */" block at the end still opens it.
			break
		}
		if l.depth == 0 && len(l.out.toks) > 0 && (newline && l.ends(blank) || l.closesFence()) {
			return l.out
		}
		l.next()
	}
	if l.depth > 0 {
		l.out.open = true
	}
	return l.out
}

// skip passes white space and comments. It reports whether a line break and
// whether an empty line was passed.
func (l *lexer) skip() (newline, blank bool) {
	lineHasText := true
	for l.i < len(l.text) {
		if n := isSpaceAt(l.text, l.i); n > 0 {
			if l.text[l.i] == '\n' {
				if !lineHasText {
					blank = true
				}
				newline, lineHasText = true, false
			}
			l.i += n
			continue
		}
		if strings.HasPrefix(l.text[l.i:], "//") {
			end := lineEnd(l.text, l.i)
			l.pendingComments = append(l.pendingComments, comment{start: l.i, end: commentEnd(l.text, end), own: ownLine(l.text, l.i)})
			l.i = end
			lineHasText = true
			continue
		}
		if strings.HasPrefix(l.text[l.i:], "/*") {
			end := strings.Index(l.text[l.i+2:], "*/")
			span := plan.Span{Start: l.i}
			if end < 0 {
				span.End = trimRight(l.text, l.i, len(l.text))
				l.i = len(l.text)
				l.out.open = true
				l.out.blocks = append(l.out.blocks, span)
				return newline, blank
			}
			l.i += end + 4
			span.End = l.i
			l.pendingBlocks = append(l.pendingBlocks, span)
			lineHasText = true
			continue
		}
		break
	}
	return newline, blank
}

// ruleKey matches a line of a rule file, "name: value" from the first column
// on: no step of a query starts so.
var ruleKey = regexp.MustCompile(`^(?:version|kind|suppression(?:Duration|Enabled)|queryFrequency|queryPeriod|triggerOperator|triggerThreshold|severity|status|tactics|techniques|entityMappings|query|incidentConfiguration|eventGroupingSettings|alertDetailsOverride|customDetails):(?:[ \t\r\n]|$)`)

// typedName matches "name: type", a column of parse written from the first
// column on. The type may be on the next line, and the aliases of the scalar
// types are types too (learn.microsoft.com/kusto/query/scalar-data-types).
var typedName = regexp.MustCompile(`^\w+:[ \t\r\n]*(?:bool|boolean|datetime|date|decimal|dynamic|guid|uuid|uniqueid|int|long|real|double|string|timespan|time)\b`)

// searchNeedsPredicate reports whether the last step is a search whose
// predicate has not started yet: its options and table list are read, and
// nothing follows them. The predicate may be on the next line.
func (l *lexer) searchNeedsPredicate() bool {
	toks := l.out.toks
	start, depth := 0, 0
	for i, t := range toks {
		switch t.text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			if depth > 0 {
				depth--
			}
		case "|", ";":
			if depth == 0 {
				start = i + 1
			}
		}
	}
	if start >= len(toks) || toks[start].kind != tIdent {
		return false
	}
	if toks[start].text == "let" {
		// "let name = search …": the last step is the binding's search.
		i := start + 1
		if i < len(toks) && toks[i].text == "[" {
			i++
			if i < len(toks) && toks[i].kind == tString {
				i++
			}
			if i < len(toks) && toks[i].text == "]" {
				i++
			}
		} else if i < len(toks) && toks[i].kind == tIdent {
			i++
		}
		if i >= len(toks) || toks[i].text != "=" {
			return false
		}
		start = i + 1
	}
	if start >= len(toks) || toks[start].kind != tIdent || toks[start].text != "search" {
		return false
	}
	i := start + 1
	// Options are name=value, possibly dotted, comma separated.
	for i < len(toks) && toks[i].kind == tIdent {
		j := i + 1
		for j+1 < len(toks) && toks[j].text == "." && toks[j+1].kind == tIdent {
			j += 2
		}
		if j >= len(toks) || toks[j].text != "=" {
			break
		}
		i = j + 1
		if i < len(toks) {
			i++
		}
		if i < len(toks) && toks[i].text == "," {
			i++
		}
	}
	if i < len(toks) && toks[i].text == "in" {
		i++
		if i < len(toks) && toks[i].text == "(" {
			d := 1
			i++
			for i < len(toks) && d > 0 {
				switch toks[i].text {
				case "(":
					d++
				case ")":
					d--
				}
				i++
			}
		}
	}
	return i >= len(toks)
}

// ends reports whether the query stops before the line that starts here.
func (l *lexer) ends(blank bool) bool {
	rest := l.text[l.i:]
	if rest[0] == '#' {
		return true
	}
	if l.expectsOperand() {
		return false
	}
	if l.searchNeedsPredicate() {
		return false
	}
	if isFence(rest) || (l.i == 0 || l.text[l.i-1] == '\n') && ruleKey.MatchString(rest) && !typedName.MatchString(rest) {
		return true
	}
	if (l.i == 0 || l.text[l.i-1] == '\n') && strings.HasPrefix(rest, "union") && (len(rest) == 5 || rest[5] == ' ' || rest[5] == '\t' || rest[5] == '\r' || rest[5] == '\n') {
		return true
	}
	if !blank || l.statement == "let" || l.newStmt && (l.statement == "set" || l.statement == "declare") {
		return false
	}
	return !continuesLine(rest)
}

// closesFence reports whether all that is left is the end of a Markdown fence.
func (l *lexer) closesFence() bool {
	return strings.HasPrefix(l.text[l.i:], "```") && strings.TrimSpace(l.text[l.i+3:]) == "" && !l.expectsOperand()
}

func isFence(rest string) bool {
	if !strings.HasPrefix(rest, "```") {
		return false
	}
	line := strings.TrimSpace(rest[3:lineEnd(rest, 0)])
	switch strings.ToLower(line) {
	case "", "kql", "kusto":
		return true
	}
	return false
}

func continuesLine(rest string) bool {
	if strings.IndexByte("|)]},;.+-*/=<>!([$\"'@", rest[0]) >= 0 {
		return true
	}
	end := 0
	for end < len(rest) && (rest[end] == '_' || rest[end] >= 'a' && rest[end] <= 'z') {
		end++
	}
	return lineContinuationWords[rest[:end]]
}

// expectsOperand reports whether the last token cannot end a query.
func (l *lexer) expectsOperand() bool {
	return expectsOperand(l.out.toks, l.text)
}

func expectsOperand(toks []token, text string) bool {
	n := len(toks)
	if n == 0 {
		return false
	}
	last := toks[n-1]
	switch last.kind {
	case tOp:
		switch last.text {
		case ")", "]", "}", ";":
			return false
		case "*":
			if n < 2 {
				return false
			}
			prev := toks[n-2]
			if n >= 3 && toks[n-3].text == ":" {
				return false // the wildcard after a typed column of parse
			}
			if prev.kind == tNumber || prev.text == ")" {
				return true
			}
			if prev.end == last.start {
				return false // a name pattern such as h*
			}
			// The "*" of union is the wildcard of every table, not a product.
			for _, t := range toks[:n-1] {
				if t.text == "union" {
					return false
				}
			}
			return prev.kind == tIdent && !operandWords[prev.text] && prev.text != "find"
		}
		return true
	case tIdent:
		if n >= 3 && toks[n-2].text == "-" && toks[n-2].end == last.start {
			switch last.text {
			case "away", "keep", "rename", "reorder", "apply", "series", "nested":
				return true
			case "expand":
				return true
			}
		}
		return operandWords[last.text] || strings.HasPrefix(last.text, "!")
	}
	return false
}

func (l *lexer) emit(kind tokKind, start int, text string) {
	l.out.comments = append(l.out.comments, l.pendingComments...)
	l.out.blocks = append(l.out.blocks, l.pendingBlocks...)
	l.pendingComments, l.pendingBlocks = nil, nil
	t := token{kind: kind, start: start, end: l.i, text: text}
	l.out.toks = append(l.out.toks, t)
	l.out.end = l.i
	if l.newStmt {
		l.statement, l.newStmt = text, false
	}
	if kind == tOp {
		switch text {
		case "(", "[", "{":
			l.depth++
		case ")", "]", "}":
			if l.depth > 0 {
				l.depth--
			}
		case ";":
			if l.depth == 0 {
				l.newStmt = true
			}
		}
	}
}

var operators = []string{"==", "=~", "!=~", "!=", "!~", "<>", "<=", ">=", "..", "=>", "||", "&&"}

// escapes are the one-character escapes of a string literal.
var escapes = map[byte]byte{'\\': '\\', '"': '"', '\'': '\'', 'a': '\a', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t', 'v': '\v'}

// codeEscapes are the escapes that give a character by its number: the
// letter, the base and the most digits that are read.
var codeEscapes = map[byte]struct{ base, digits int }{'u': {16, 4}, 'U': {16, 8}, 'x': {16, 2}}

// unescape writes the character that a backslash before s stands for and
// returns how many bytes of s it takes. s is not empty.
//
// Anything that is no escape keeps both characters. Kusto's library gives the
// bare character, but the queries that hold one, "\Windows\System32\en-US",
// mean the path.
func unescape(b *strings.Builder, s string) int {
	if r, ok := escapes[s[0]]; ok {
		b.WriteByte(r)
		return 1
	}
	base, start, most := 8, 0, 3
	if code, ok := codeEscapes[s[0]]; ok {
		base, start, most = code.base, 1, code.digits
	}
	end := start
	for end < len(s) && end-start < most && digitIn(s[end], base) {
		end++
	}
	if end > start {
		n, err := strconv.ParseUint(s[start:end], base, 32)
		if err == nil && utf8.ValidRune(rune(n)) {
			b.WriteRune(rune(n))
			return end
		}
	}
	b.WriteByte('\\')
	b.WriteByte(s[0])
	return 1
}

func digitIn(c byte, base int) bool {
	_, err := strconv.ParseUint(string(c), base, 8)
	return err == nil
}

// typographic are the quotation marks that text copied from a web page holds
// where KQL has " and '.
var typographic = map[rune]string{'“': "“”", '”': "“”", '‘': "‘’", '’': "‘’"}

// pasted reads a string in typographic quotes. It reports false when there is
// none: no such quote here, or no closing one on the line.
func (l *lexer) pasted() bool {
	start := l.i
	open, size := utf8.DecodeRuneInString(l.text[start:])
	closing, ok := typographic[open]
	if !ok {
		return false
	}
	rest := l.text[start+size : lineEnd(l.text, start)]
	end := strings.IndexAny(rest, closing)
	if end < 0 {
		return false
	}
	_, after := utf8.DecodeRuneInString(rest[end:])
	l.i = start + size + end + after
	l.out.repaired = append(l.out.repaired, plan.Span{Start: start, End: l.i})
	var b strings.Builder
	for i := 0; i < end; i++ {
		if rest[i] == '\\' && i+1 < end {
			i += unescape(&b, rest[i+1:end])
			continue
		}
		b.WriteByte(rest[i])
	}
	l.emit(tString, start, b.String())
	return true
}

func (l *lexer) next() {
	text, start := l.text, l.i
	c := text[start]
	switch {
	case c >= utf8.RuneSelf && l.pasted():
		return
	case c == '"' || c == '\'':
		l.quoted(start, start, false)
		return
	case c == '@' && start+1 < len(text) && (text[start+1] == '"' || text[start+1] == '\''):
		l.quoted(start, start+1, true)
		return
	case (c == 'h' || c == 'H') && start+1 < len(text) && (text[start+1] == '"' || text[start+1] == '\''):
		l.quoted(start, start+1, false)
		return
	case (c == 'h' || c == 'H') && start+2 < len(text) && text[start+1] == '@' && (text[start+2] == '"' || text[start+2] == '\''):
		l.quoted(start, start+2, true)
		return
	case strings.HasPrefix(text[start:], "```") || strings.HasPrefix(text[start:], "~~~"):
		fence := text[start : start+3]
		n := strings.Index(text[start+3:], fence)
		if n < 0 {
			l.i = trimRight(text, start, len(text))
			l.out.open = true
			l.emit(tBad, start, text[start:l.i])
			return
		}
		l.i = start + n + 6
		l.emit(tString, start, text[start+3:start+3+n])
		return
	case isDigit(c):
		l.number(start)
		return
	}
	r, size := utf8.DecodeRuneInString(text[start:])
	if isIdentStart(r) {
		l.i += size
		l.identRest()
		word := text[start:l.i]
		if word == "in" && l.i < len(text) && text[l.i] == '~' {
			l.i++
			word = "in~"
		}
		l.emit(tIdent, start, word)
		switch word {
		case "datetime", "date", "time", "timespan", "guid":
			l.raw()
		}
		return
	}
	if c == '!' && start+1 < len(text) && text[start+1] >= 'a' && text[start+1] <= 'z' {
		l.i++
		l.identRest()
		if l.i < len(text) && text[l.i] == '~' {
			l.i++
		}
		l.emit(tIdent, start, text[start:l.i])
		return
	}
	for _, op := range operators {
		if strings.HasPrefix(text[start:], op) {
			l.i += len(op)
			l.emit(tOp, start, op)
			return
		}
	}
	l.i += size
	if strings.ContainsRune("=<>+-*/%(),.;|[]{}:", r) {
		l.emit(tOp, start, text[start:l.i])
		return
	}
	l.emit(tBad, start, text[start:l.i])
}

func (l *lexer) identRest() {
	for l.i < len(l.text) {
		r, size := utf8.DecodeRuneInString(l.text[l.i:])
		if !isIdentRune(r) {
			return
		}
		l.i += size
	}
}

func (l *lexer) number(start int) {
	text := l.text
	digits := func() {
		for l.i < len(text) && isDigit(text[l.i]) {
			l.i++
		}
	}
	if strings.HasPrefix(text[start:], "0x") || strings.HasPrefix(text[start:], "0X") {
		l.i += 2
		l.identRest()
		l.emit(tNumber, start, text[start:l.i])
		return
	}
	digits()
	if l.i+1 < len(text) && text[l.i] == '.' && isDigit(text[l.i+1]) {
		l.i++
		digits()
	}
	// "1000." is a real; "1..5" is a range and "a.1." a path.
	if l.i < len(text) && text[l.i] == '.' && (l.i+1 == len(text) || strings.IndexByte(" \t\r\n),;|]*/+-<>=!", text[l.i+1]) >= 0) {
		l.i++
		l.emit(tNumber, start, text[start:l.i]+"0")
		return
	}
	if l.i+1 < len(text) && (text[l.i] == 'e' || text[l.i] == 'E') {
		j := l.i + 1
		if j < len(text) && (text[j] == '+' || text[j] == '-') {
			j++
		}
		if j < len(text) && isDigit(text[j]) {
			l.i = j
			digits()
		}
	}
	number := l.i
	l.identRest()
	if l.i > number {
		// Column names such as 0_ and 90th_Percentile start with a digit.
		if strings.Contains(text[number:l.i], "_") {
			l.emit(tIdent, start, text[start:l.i])
			return
		}
		l.emit(tSpan, start, text[start:l.i])
		return
	}
	l.emit(tNumber, start, text[start:l.i])
}

// quoted reads a string that starts at start and whose quote is at quote.
// A KQL string ends on its own line.
func (l *lexer) quoted(start, quote int, verbatim bool) {
	text := l.text
	q := text[quote]
	var b strings.Builder
	for i := quote + 1; i < len(text); i++ {
		c := text[i]
		switch {
		case c == q:
			if verbatim && i+1 < len(text) && text[i+1] == q {
				b.WriteByte(q)
				i++
				continue
			}
			l.i = i + 1
			l.emit(tString, start, b.String())
			return
		case c == '\n':
			l.unterminated(start, i)
			return
		case c == '\\' && !verbatim && i+1 < len(text) && text[i+1] != '\n':
			i += unescape(&b, text[i+1:])
		default:
			b.WriteByte(c)
		}
	}
	l.unterminated(start, len(text))
}

func (l *lexer) unterminated(start, end int) {
	l.i = trimRight(l.text, start, end)
	if end >= len(strings.TrimRight(l.text, " \t\r\n")) {
		l.out.open = true
	}
	l.emit(tBad, start, l.text[start:l.i])
}

// raw reads the content of datetime(...) and friends, which is not made of
// KQL tokens (2024-01-01T10:00:00Z).
func (l *lexer) raw() {
	text := l.text
	i := l.i
	for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
		i++
	}
	if i >= len(text) || text[i] != '(' {
		return
	}
	end := lineEnd(text, i)
	for j := i + 1; j < end; j++ {
		switch text[j] {
		case '(':
			return
		case ')':
			l.i = j + 1
			l.emit(tRaw, i, strings.TrimSpace(text[i+1:j]))
			return
		}
	}
}
