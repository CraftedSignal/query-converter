package fql

import (
	"math/big"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

const (
	termNote   = "FQL text match ignores punctuation between words, which a whole-term test does not."
	substrNote = "A whole-term test is written as a substring test, which also matches inside a longer word."
	timeNote   = "The event time is read from the property \"timestamp\"; the FQL data set decides its name."
	// nowNote and windowNote are declared where a relative time is written for
	// another language: the endpoint the filter is sent to decides whether it
	// is accepted.
	nowNote    = "CrowdStrike's FQL guide says only some endpoints accept \"now\" and offsets from it."
	windowNote = "timerange() is in neither of CrowdStrike's FQL texts used here; the endpoint the query is sent to decides whether it is accepted."
	eventTime  = "timestamp"
	nullWord   = "null"

	anyTextNote = "\"*\" is written as any text, also none; the FQL reference says it matches one or more characters, so a value that is exactly the fixed text may not match."
	negatedNote = anyTextNote + " A negated wildcard is written with \"!\" before a value that holds \"*\", as in CrowdStrike's own example; whether \"*\" is a wildcard there depends on the Falcon endpoint."
)

// node is an FQL condition before brackets are placed: one test, or several
// joined by "+" or ",".
type node struct {
	text string // a test; "" for a group
	or   bool
	kids []*node
	// eqField and eqCI describe an equality test, for the brackets of a list.
	eqField string
	eqCI    bool
}

func test(text string) *node { return &node{text: text} }

// group joins nodes: a group of the same kind is spliced in and a repeated
// test is written once, so that the reading writes the same text again.
func group(or bool, kids ...*node) *node {
	out := &node{or: or}
	seen := map[string]bool{}
	add := func(k *node) {
		if s := k.print(); !seen[s] {
			seen[s] = true
			out.kids = append(out.kids, k)
		}
	}
	for _, k := range kids {
		if k.text == "" && k.or == or {
			for _, inner := range k.kids {
				add(inner)
			}
			continue
		}
		add(k)
	}
	if len(out.kids) == 1 {
		return out.kids[0]
	}
	return out
}

func (n *node) print() string {
	if n.text != "" {
		return n.text
	}
	sep := "+"
	if n.or {
		sep = ","
	}
	parts := make([]string, len(n.kids))
	for i, k := range n.kids {
		parts[i] = k.print()
		if k.text == "" {
			parts[i] = "(" + parts[i] + ")"
		}
	}
	return strings.Join(parts, sep)
}

// isList reports an "or" of equality tests on one property of which one
// ignores case: the spelling of a list, which keeps its brackets.
func (n *node) isList() bool {
	if n.text != "" || !n.or {
		return false
	}
	ci := false
	for _, k := range n.kids {
		if k.eqField == "" || k.eqField != n.kids[0].eqField {
			return false
		}
		ci = ci || k.eqCI
	}
	return ci
}

// condWriter turns one condition into nodes. present reports whether the whole
// condition can only hold when a property has a value.
type condWriter struct {
	own bool
	// alternative counts the "or" nodes around the one being written: under
	// one, a test elsewhere that needs the property no longer shows, in the
	// text, that the negation beside it needs no null alternative.
	alternative int
	present     func(name string) bool
	// timed holds the name the event time was written with: it always has a
	// value.
	timed string
	// starred is set by a "*" written into a pattern from another language,
	// negated by one behind "!". One note covers all of them.
	starred, negated bool
	// relative says that a time counted from now was written.
	relative bool
	notes    []plan.Note
}

func (c *condWriter) note(span plan.Span, code, message string) {
	c.notes = append(c.notes, plan.Note{Code: code, Message: message, Span: span})
}

func writeCondition(cond plan.Expr, span plan.Span, own bool, w *emit.Writer) (string, *emit.Cannot) {
	whole := []plan.Stage{&plan.Filter{Span: span, Cond: cond}}
	c := &condWriter{own: own, present: func(name string) bool { return plan.Present(whole, 1, name) }}
	n, no := c.node(cond)
	if no != nil {
		return "", no
	}
	for _, note := range c.notes {
		w.Note(note.Span, note.Code, "%s", note.Message)
	}
	if c.relative && !own {
		w.Note(span, "assumed-definition", "%s", nowNote)
	}
	switch {
	case c.negated:
		w.Note(span, "assumed-definition", "%s", negatedNote)
	case c.starred:
		w.Note(span, "assumed-definition", "%s", anyTextNote)
	}
	return settle(n.top(), whole), nil
}

// top spells a whole condition; a list keeps its brackets.
func (n *node) top() string {
	if n.isList() {
		return "(" + n.print() + ")"
	}
	return n.print()
}

// settlePasses bounds the rewriting of a text into its own reading.
const settlePasses = 3

// settle writes a text the way its own reading writes it: the reader folds
// tests that say the same thing ("has a value" beside a test that needs one,
// the null alternative of a negation), which can change their order.
func settle(text string, whole []plan.Stage) string {
	for range settlePasses {
		read := &plan.Query{Lang: plan.FQL, Text: text}
		read.Root = &plan.Pipeline{Stages: []plan.Stage{readFilter(read, lex(text))}}
		filter, ok := finish(read).Root.Stages[0].(*plan.Filter)
		if !ok {
			break
		}
		c := &condWriter{own: true, present: func(name string) bool { return plan.Present(whole, 1, name) }}
		n, no := c.node(filter.Cond)
		if no != nil {
			break
		}
		next := n.top()
		if next == text {
			break
		}
		text = next
	}
	return text
}

func (c *condWriter) node(e plan.Expr) (*node, *emit.Cannot) {
	switch x := e.(type) {
	case *plan.And:
		return c.join(false, x.Items)
	case *plan.Or:
		return c.join(true, x.Items)
	case *plan.Not:
		return c.not(x)
	case *plan.Cmp:
		return c.cmp(x, false, false)
	case *plan.Match:
		return c.match(x, false, false)
	case *plan.In:
		return c.in(x, false, false)
	case *plan.IsNull:
		return c.presence(x.X, ":")
	case *plan.IsEmpty:
		missing, no := c.presence(x.X, ":")
		if no != nil {
			return nil, no
		}
		name, no := c.property(x.X)
		if no != nil {
			return nil, no
		}
		return group(true, missing, test(name+":['']")), nil
	case *plan.Field:
		return c.truth(x, false, false)
	case *plan.OpaqueExpr:
		if x.Lang != plan.FQL {
			return nil, emit.No(x.Reason, x.What)
		}
		return test(x.Text), nil
	}
	return nil, unsupported(e)
}

func (c *condWriter) join(or bool, items []plan.Expr) (*node, *emit.Cannot) {
	if len(items) == 0 {
		return nil, emit.No(plan.NotMapped, "constant")
	}
	kids := make([]*node, len(items))
	if or {
		c.alternative++
		defer func() { c.alternative-- }()
	}
	for i, item := range items {
		k, no := c.node(item)
		if no != nil {
			return nil, no
		}
		kids[i] = k
	}
	return group(or, kids...), nil
}

// unsupported names a node that has no FQL form.
func unsupported(e plan.Expr) *emit.Cannot {
	switch x := e.(type) {
	case *plan.AnyField:
		return emit.No(plan.NoEquivalent, "free-text")
	case *plan.EventTime:
		return emit.No(plan.NoEquivalent, "event-time")
	case *plan.Call:
		name := x.Fn
		if name == "" {
			name = x.Native
		}
		return emit.No(plan.NoEquivalent, "fn:"+name)
	case *plan.Arith, *plan.Neg:
		return emit.No(plan.NoEquivalent, "arithmetic")
	case *plan.InQuery, *plan.Scalar:
		return emit.No(plan.NoEquivalent, "sub-query")
	case *plan.Field:
		return emit.No(plan.NoEquivalent, "field-comparison")
	case *plan.Lit:
		return emit.No(plan.NoEquivalent, "constant")
	case *plan.Index:
		return emit.No(plan.NoEquivalent, "index")
	case *plan.And, *plan.Or, *plan.Not, *plan.Cmp, *plan.Match, *plan.In, *plan.IsNull, *plan.IsEmpty:
		// A test used as a value.
		return emit.No(plan.NoEquivalent, "test-as-value")
	case *plan.OpaqueExpr:
		return emit.No(x.Reason, x.What)
	}
	return emit.No(plan.NotMapped, "expression")
}

// property returns the name of a field that FQL can spell.
func (c *condWriter) property(e plan.Expr) (string, *emit.Cannot) {
	if t, ok := e.(*plan.EventTime); ok {
		return c.eventTime(t.Span), nil
	}
	f, ok := e.(*plan.Field)
	if !ok {
		return "", unsupported(e)
	}
	if f.Name == plan.TimeName {
		return c.eventTime(f.Span), nil
	}
	if !propertyPath.MatchString(f.Name) || !utf8.ValidString(f.Name) ||
		strings.IndexFunc(f.Name, func(r rune) bool {
			return isBad(r) || r != '[' && r != ']' && (isBlank(r) || strings.ContainsRune(boundaries, r))
		}) >= 0 {
		return "", emit.No(plan.NoEquivalent, "field-name")
	}
	if f.Name == eventTime {
		// FQL reads this name as the event time, which always has a value.
		c.timed = eventTime
	}
	return f.Name, nil
}

func (c *condWriter) eventTime(span plan.Span) string {
	// FQL text that names the property needs no remark about its own name.
	if !c.own {
		c.note(span, "assumed-definition", timeNote)
	}
	c.timed = eventTime
	return eventTime
}

func (c *condWriter) presence(x plan.Expr, op string) (*node, *emit.Cannot) {
	name, no := c.property(x)
	if no != nil {
		return nil, no
	}
	return test(name + op + nullWord), nil
}

// keepMissing completes a plain negation: FQL drops records without the
// property under a negated operator, so they are named as an alternative.
// present is true where the rest of the condition already requires it.
func (c *condWriter) keepMissing(n *node, name string, negated, strict bool) *node {
	if !negated || strict || name == c.timed || c.alternative == 0 && c.present != nil && c.present(name) {
		return n
	}
	return group(true, test(name+":"+nullWord), n)
}

func (c *condWriter) not(x *plan.Not) (*node, *emit.Cannot) {
	switch inner := x.X.(type) {
	case *plan.Cmp:
		return c.cmp(inner, true, x.Strict)
	case *plan.Match:
		return c.match(inner, true, x.Strict)
	case *plan.In:
		return c.in(inner, true, x.Strict)
	case *plan.IsNull:
		return c.presence(inner.X, ":!")
	case *plan.IsEmpty:
		present, no := c.presence(inner.X, ":!")
		if no != nil {
			return nil, no
		}
		name, no := c.property(inner.X)
		if no != nil {
			return nil, no
		}
		empty, no := equals(name, plan.Str(""), false, true)
		if no != nil {
			return nil, no
		}
		return group(false, present, empty), nil
	case *plan.Field:
		return c.truth(inner, true, x.Strict)
	case *plan.OpaqueExpr:
		// The keyword keeps the kept text as it is; a leading "!" would
		// read as a part of it.
		if inner.Lang == plan.FQL && c.own {
			return test("NOT " + inner.Text), nil
		}
		return nil, emit.No(inner.Reason, inner.What)
	}
	return nil, unsupported(x.X)
}

// truth is a field used as a condition.
func (c *condWriter) truth(f *plan.Field, negated, strict bool) (*node, *emit.Cannot) {
	name, no := c.property(f)
	if no != nil {
		return nil, no
	}
	if negated {
		return c.keepMissing(test(name+":!true"), name, negated, strict), nil
	}
	return test(name + ":true"), nil
}

var (
	orderOps = map[plan.CmpOp]string{plan.Gt: ":>", plan.Ge: ":>=", plan.Lt: ":<", plan.Le: ":<="}
	inverse  = map[plan.CmpOp]plan.CmpOp{plan.Gt: plan.Le, plan.Le: plan.Gt, plan.Lt: plan.Ge, plan.Ge: plan.Lt}
)

func (c *condWriter) cmp(x *plan.Cmp, negated, strict bool) (*node, *emit.Cannot) {
	name, no := c.property(x.L)
	if no != nil {
		return nil, no
	}
	switch x.R.(type) {
	case *plan.Lit, *plan.Call:
	default:
		return nil, unsupported(x.R)
	}
	if x.Op == plan.Eq {
		n, no := equals(name, x.R, x.CI, negated)
		if no != nil {
			return nil, no
		}
		return c.keepMissing(n, name, negated, strict), nil
	}
	if x.CI {
		return nil, emit.No(plan.NoEquivalent, "case-insensitive-order")
	}
	op, prefix := x.Op, ""
	if negated {
		// FQL drops records without the property either way, so the inverse
		// operator says the same. A plan read from FQL keeps its "!".
		if c.own {
			prefix = "!"
		} else {
			op = inverse[op]
		}
	}
	if orderOps[op] == "" {
		return nil, emit.No(plan.NotMapped, "comparison")
	}
	right, no := orderValue(x.R, c.own)
	if no != nil {
		return nil, no
	}
	if _, moment := x.R.(*plan.Call); moment {
		c.relative = true
	}
	return c.keepMissing(test(prefix+name+orderOps[op]+right), name, negated, strict), nil
}

// equals writes "property equals literal", or its negation.
func equals(name string, value plan.Expr, ci, negated bool) (*node, *emit.Cannot) {
	lit, ok := value.(*plan.Lit)
	if !ok {
		return nil, unsupported(value)
	}
	not := ""
	if negated {
		not = "!"
	}
	if negated && lit.Kind == plan.String && lit.Text == "" {
		// "Not the empty text" is read back as "not missing or empty", which
		// is these two tests.
		return group(false, test(name+":!"+nullWord), test(name+":!['']")), nil
	}
	n := &node{eqField: name}
	switch lit.Kind {
	case plan.String:
		if !utf8.ValidString(lit.Text) {
			return nil, emit.No(plan.NoEquivalent, "value")
		}
		if ci {
			n.text, n.eqCI = name+":~*"+not+quote(escapePattern(lit.Text)), true
		} else {
			n.text = name + ":" + not + "[" + quoteText(lit.Text) + "]"
		}
	case plan.Int, plan.Float, plan.Bool:
		bare, no := bare(lit)
		if no != nil {
			return nil, no
		}
		n.text = name + ":" + not + bare
	case plan.Time:
		return timeEquals(name, lit, negated)
	default:
		// FQL has no duration values, and "null" is its test for no value.
		return nil, emit.No(plan.NoEquivalent, "comparison")
	}
	if negated {
		n.eqField = ""
	}
	return n, nil
}

// timeEquals writes "the instant t" as both bounds: FQL equality on a quoted
// value is a text test, the ordering operators compare timestamps.
func timeEquals(name string, lit *plan.Lit, negated bool) (*node, *emit.Cannot) {
	at, no := orderValue(lit, false)
	if no != nil {
		return nil, no
	}
	if negated {
		return group(true, test(name+":<"+at), test(name+":>"+at)), nil
	}
	return group(false, test(name+":>="+at), test(name+":<="+at)), nil
}

// bare spells a number or a boolean without quotes. FQL numbers are decimal,
// so a hexadecimal one is converted and ".5" gets its zero.
func bare(lit *plan.Lit) (string, *emit.Cannot) {
	text := lit.Text
	if lit.Kind == plan.Int && len(text) > 2 && strings.EqualFold(text[:2], "0x") {
		if n, ok := new(big.Int).SetString(text[2:], 16); ok {
			text = n.String()
		}
	}
	if lit.Kind == plan.Float && strings.HasPrefix(text, ".") {
		text = "0" + text
	}
	read := literal(value{body: text})
	if read.Kind != lit.Kind && !(lit.Kind == plan.Float && read.Kind == plan.Int) {
		return "", emit.No(plan.NoEquivalent, "number")
	}
	return text, nil
}

// vendorUnits are the units, largest first, that CrowdStrike's public FQL
// texts count a time before now in. Their FQL reference page names none; their
// provider guide shows 'now-15d' and their falcon-mcp guides 'now-24h' too.
var vendorUnits = []string{"d", "h"}

// unitMillis is the length of each unit a span can carry.
var unitMillis = map[string]int64{"ms": 1, "s": 1000, "m": 60_000, "h": 3_600_000, "d": 86_400_000, "w": 604_800_000}

// relativeSpan spells the span of 'now-…'. A query from FQL keeps its own
// unit. Another span is written in a vendor unit, and only where it is a whole
// number of them: rounding would select other events.
func relativeSpan(span string, own bool) (string, bool) {
	m := window.FindStringSubmatch(span)
	if m == nil {
		return "", false
	}
	if own || slices.Contains(vendorUnits, m[1]) {
		return span, true
	}
	total, ok := new(big.Int).SetString(strings.TrimSuffix(span, m[1]), 10)
	if !ok {
		return "", false
	}
	total.Mul(total, big.NewInt(unitMillis[m[1]]))
	for _, unit := range vendorUnits {
		count, rest := new(big.Int).QuoRem(total, big.NewInt(unitMillis[unit]), new(big.Int))
		if rest.Sign() == 0 {
			return count.String() + unit, true
		}
	}
	return "", false
}

// orderValue spells the right side of >, >=, < and <=.
func orderValue(e plan.Expr, own bool) (string, *emit.Cannot) {
	switch x := e.(type) {
	case *plan.Call:
		if x.Fn == plan.FnNow && len(x.Args) == 0 {
			return quote("now"), nil
		}
		if d, ok := agoOf(x); ok {
			if d, ok = relativeSpan(d, own); ok {
				return quote("now-" + d), nil
			}
		}
		if x.Fn == plan.FnAgo {
			// Only a literal whole number of a vendor unit can stand in 'now-…'.
			return "", emit.No(plan.NoEquivalent, "relative-time")
		}
		return "", unsupported(x)
	case *plan.Lit:
		switch x.Kind {
		case plan.Int, plan.Float:
			return bare(x)
		case plan.Time:
			// A month or day of one digit gets its zero; the zone stays as
			// written.
			if at := shortDate.ReplaceAllString(x.Text, "${1}-0${2}"); timePattern.MatchString(padded(at)) {
				return quote(padded(at)), nil
			}
			return "", emit.No(plan.NotMapped, "time-format")
		case plan.Bool, plan.Null, plan.Duration:
			return "", emit.No(plan.NoEquivalent, "comparison")
		case plan.String:
			// A value that would read as something else has no spelling.
			if utf8.ValidString(x.Text) && !relativeTime.MatchString(x.Text) && !nowExpr.MatchString(x.Text) && !strings.Contains(x.Text, "*") {
				return quoteText(x.Text), nil
			}
		}
	}
	return "", emit.No(plan.NotMapped, "comparison")
}

// shortDate and padded give a date such as 2024-5-1 two digits everywhere.
var (
	shortDate = regexp.MustCompile(`^([0-9]{4})-([0-9])\b`)
	shortDay  = regexp.MustCompile(`^([0-9]{4}-[0-9]{2})-([0-9])\b`)
)

func padded(date string) string { return shortDay.ReplaceAllString(date, "${1}-0${2}") }

var escaper = strings.NewReplacer(`\`, `\\`, `'`, `\'`)
var patternEscaper = strings.NewReplacer(`\`, `\\`, `'`, `\'`, `*`, `\*`)

// quote puts single quotes around text that is already escaped.
func quote(escaped string) string { return "'" + escaped + "'" }

// quoteText spells a value of "[...]", ":~" and the comparisons.
func quoteText(s string) string { return quote(escaper.Replace(s)) }

// escapePattern escapes a literal piece of a ":*" or ":~*" value.
func escapePattern(s string) string { return patternEscaper.Replace(s) }

// tokensOf gives the wildcard pattern a substring test means.
func tokensOf(x *plan.Match) ([]plan.GlobTok, *emit.Cannot) {
	if x.Kind == plan.Glob {
		return x.Glob, nil
	}
	lit, ok := x.Pattern.(*plan.Lit)
	if !ok {
		if _, isField := x.Pattern.(*plan.Field); isField {
			return nil, emit.No(plan.NoEquivalent, "field-comparison")
		}
		return nil, unsupported(x.Pattern)
	}
	var out []plan.GlobTok
	if x.Kind != plan.Prefix {
		out = append(out, plan.GlobTok{Any: true})
	}
	out = append(out, plan.GlobTok{Lit: lit.Text})
	if x.Kind != plan.Suffix {
		out = append(out, plan.GlobTok{Any: true})
	}
	return out, nil
}

func (c *condWriter) match(x *plan.Match, negated, strict bool) (*node, *emit.Cannot) {
	name, no := c.property(x.X)
	if no != nil {
		return nil, no
	}
	not := ""
	if negated {
		not = "!"
	}
	switch x.Kind {
	case plan.Contains, plan.Prefix, plan.Suffix, plan.Glob:
	case plan.Term, plan.TermPrefix, plan.TermSuffix:
		if x.Kind == plan.Term && x.CI && textMatches(x.Pattern) {
			return c.term(name, x, negated, strict)
		}
		// The closest form FQL has: the text anywhere in the value.
		substring := *x
		substring.Kind = plan.Contains
		c.note(x.Span, "term-match", substrNote)
		return c.match(&substring, negated, strict)
	case plan.Regex:
		return c.regex(x, name, negated, strict)
	case plan.CIDR:
		// The FQL reference has no address type and no network operator.
		return nil, emit.No(plan.NoEquivalent, "cidr")
	default:
		return nil, emit.No(plan.NotMapped, "match")
	}
	tokens, no := tokensOf(x)
	if no != nil {
		return nil, no
	}
	var pattern, plain strings.Builder
	wild, anyRun, lastAny := false, false, false
	for _, tok := range tokens {
		switch {
		case tok.Any:
			if !lastAny {
				pattern.WriteByte('*')
			}
			wild, anyRun, lastAny = true, true, true
			continue
		case tok.One:
			// The FQL reference names "*" as its only wildcard.
			return nil, emit.No(plan.NoEquivalent, "one-char-wildcard")
		case tok.Lit == "":
			continue
		default:
			pattern.WriteString(escapePattern(tok.Lit))
			plain.WriteString(tok.Lit)
		}
		lastAny = false
	}
	if !utf8.ValidString(pattern.String()) {
		return nil, emit.No(plan.NoEquivalent, "value")
	}
	if !wild {
		n, no := equals(name, plan.Str(plain.String()), x.CI, negated)
		if no != nil {
			return nil, no
		}
		return c.keepMissing(n, name, negated, strict), nil
	}
	if anyRun && pattern.String() == "*" {
		// Any text at all: the property has a value.
		switch {
		case !negated:
			return test(name + ":!" + nullWord), nil
		case !strict:
			return test(name + ":" + nullWord), nil
		}
		// "Has a value and matches none" holds for no record.
		return nil, emit.No(plan.NoEquivalent, "constant")
	}
	// anyRun: the pattern holds a "*" (one that is all "*" left above).
	c.starred = c.starred || anyRun && !c.own
	if x.CI {
		return c.keepMissing(test(name+":~*"+not+quote(pattern.String())), name, negated, strict), nil
	}
	if negated {
		// ":!" before a value that holds "*", as in the FQL reference's
		// "hostname:!'g2-*'".
		c.negated = c.negated || !c.own
		return c.keepMissing(test(name+":!"+quote(pattern.String())), name, negated, strict), nil
	}
	return c.keepMissing(test(name+":*"+quote(pattern.String())), name, negated, strict), nil
}

// textMatches reports whether ":~" can say a whole-term test: the reader
// accepts a text that starts and ends with a letter or digit and has no "*".
func textMatches(pattern plan.Expr) bool {
	lit, ok := pattern.(*plan.Lit)
	if !ok || !utf8.ValidString(lit.Text) || strings.Contains(lit.Text, "*") {
		return false
	}
	first, _ := utf8.DecodeRuneInString(lit.Text)
	last, _ := utf8.DecodeLastRuneInString(lit.Text)
	return alnum(first) && alnum(last)
}

func alnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// term writes a whole-term test as a text match.
func (c *condWriter) term(name string, x *plan.Match, negated, strict bool) (*node, *emit.Cannot) {
	lit := x.Pattern.(*plan.Lit)
	if !c.own && strings.IndexFunc(lit.Text, func(r rune) bool { return !alnum(r) }) >= 0 {
		c.note(x.Span, "term-match", termNote)
	}
	not := ""
	if negated {
		not = "!"
	}
	return c.keepMissing(test(name+":"+not+"~"+quoteText(lit.Text)), name, negated, strict), nil
}

func (c *condWriter) in(x *plan.In, negated, strict bool) (*node, *emit.Cannot) {
	name, no := c.property(x.X)
	if no != nil {
		return nil, no
	}
	if len(x.Items) == 0 {
		return nil, emit.No(plan.NoEquivalent, "empty-list")
	}
	// A list ignoring case is one test per value; any other is "[a,b]".
	var kids []*node
	var values []string
	ciStrings := false
	seen := map[string]bool{}
	for _, item := range x.Items {
		lit, ok := item.(*plan.Lit)
		if !ok {
			return nil, unsupported(item)
		}
		ciStrings = ciStrings || x.CI && lit.Kind == plan.String
		n, no := equals(name, lit, x.CI, negated)
		if no != nil {
			return nil, no
		}
		kids = append(kids, n)
		text := lit.Text
		if lit.Kind == plan.String {
			text = quoteText(lit.Text)
		}
		if !seen[text] {
			seen[text] = true
			values = append(values, text)
		}
	}
	// Times are ranges and have no list form either.
	first, ok := x.Items[0].(*plan.Lit)
	isTime := ok && first.Kind == plan.Time
	if ciStrings || isTime {
		return c.keepMissing(group(!negated, kids...), name, negated, strict), nil
	}
	if len(values) == 1 {
		return c.keepMissing(kids[0], name, negated, strict), nil
	}
	not := ""
	if negated {
		not = "!"
	}
	return c.keepMissing(test(name+":"+not+"["+strings.Join(values, ",")+"]"), name, negated, strict), nil
}
