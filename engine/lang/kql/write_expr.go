package kql

import (
	"regexp"
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Binding strength, weakest first.
const (
	lvlOr = iota + 1
	lvlAnd
	lvlTest
	lvlAdd
	lvlMul
	lvlUnary
	lvlAtom
)

// frag is a written expression. For lvlOr and lvlAnd parts holds the items.
type frag struct {
	parts []string
	level int
}

func atom(text string) frag { return frag{parts: []string{text}, level: lvlAtom} }

func leveled(text string, level int) frag { return frag{parts: []string{text}, level: level} }

func (f frag) String() string {
	switch f.level {
	case lvlOr:
		return strings.Join(f.parts, " or ")
	case lvlAnd:
		return strings.Join(f.parts, " and ")
	}
	return f.parts[0]
}

// at returns the text for a place that needs at least the given strength.
func (f frag) at(level int) string {
	if f.level < level {
		return "(" + f.String() + ")"
	}
	return f.String()
}

// combine joins items with "and" or "or", each item once.
func combine(level int, items []frag) frag {
	var parts []string
	seen := map[string]bool{}
	add := func(part string) {
		if !seen[part] {
			seen[part] = true
			parts = append(parts, part)
		}
	}
	for _, item := range items {
		if item.level == level {
			for _, part := range item.parts {
				add(part)
			}
			continue
		}
		add(item.at(level))
	}
	if level == lvlAnd {
		// A value that is not empty is not null.
		filled := map[string]bool{}
		for _, part := range parts {
			if value, ok := callOf(part, "isnotempty"); ok {
				filled[value] = true
			}
		}
		parts = slices.DeleteFunc(parts, func(part string) bool {
			value, ok := callOf(part, "isnotnull")
			return ok && filled[value]
		})
	}
	if len(parts) == 1 {
		return leveled(parts[0], lvlTest)
	}
	return frag{parts: parts, level: level}
}

// callOf returns the argument text of part where part is one call of name and
// nothing else.
func callOf(part, name string) (string, bool) {
	toks := lexChunk(part, 0).toks
	if len(toks) < 3 || toks[0].text != name || toks[1].text != "(" {
		return "", false
	}
	depth := 0
	for i, t := range toks[1:] {
		switch t.text {
		case "(":
			depth++
		case ")":
			if depth--; depth == 0 {
				return part[toks[1].end:t.start], i+2 == len(toks)
			}
		}
	}
	return "", false
}

// speller writes expressions. The first thing it cannot write is kept in no.
type speller struct {
	w   *emit.Writer
	own bool // the plan was read from KQL
	// plain holds the names of the event time that are fields of their own
	// in the pipeline of the step.
	plain map[string]bool
	// lost: an earlier step was not written.
	lost bool
	// refused are the steps before that were not written.
	refused map[plan.Stage]bool
	// extra and firstOf are the steps of the right side of a join that takes
	// the first match, while the block that keeps that row is written.
	extra   []plan.Stage
	firstOf *plan.Join
	no      *emit.Cannot
}

func newSpeller(w *emit.Writer) *speller {
	return &speller{w: w, own: w.Query().Lang == plan.KQL}
}

// field writes a reference to a field. A KQL query keeps its dotted paths; in
// a plan of another language a dot belongs to the column name.
func (c *speller) field(name string) string {
	if name == plan.TimeName {
		return c.timeName(plan.Span{})
	}
	if identifier(name) || c.own && dottedPath(name) && !c.bracketed(name) {
		return name
	}
	return bracket(name)
}

// bracketed reports whether the query writes the name in brackets.
func (c *speller) bracketed(name string) bool {
	text := c.w.Query().Text
	return strings.Contains(text, bracket(name)) || strings.Contains(text, "["+quote(name)+"]")
}

func (c *speller) cannot(reason plan.Reason, what string) frag {
	if c.no == nil {
		c.no = emit.No(reason, what)
	}
	return atom("?")
}

// condition writes a filter condition.
func (c *speller) condition(e plan.Expr) frag { return c.expr(c.regroup(plan.NNF(e))) }

// regroup turns (not a) or (not b) back into not(a and b) where every test
// keeps the rows without a value under KQL's not() too.
func (c *speller) regroup(e plan.Expr) plan.Expr {
	switch x := e.(type) {
	case *plan.And:
		items := make([]plan.Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = c.regroup(item)
		}
		return &plan.And{Span: x.Span, Items: items}
	case *plan.Or:
		items := make([]plan.Expr, len(x.Items))
		negated := len(x.Items) > 1
		for i, item := range x.Items {
			items[i] = c.regroup(item)
			n, ok := items[i].(*plan.Not)
			negated = negated && ok && !n.Strict && keptByNot(n.X)
		}
		if !negated {
			return &plan.Or{Span: x.Span, Items: items}
		}
		inner := make([]plan.Expr, len(items))
		for i, item := range items {
			inner[i] = item.(*plan.Not).X
		}
		return &plan.Not{Span: x.Span, X: &plan.And{Span: x.Span, Items: inner}}
	}
	return e
}

// keptByNot reports whether KQL's not() of this test is true for a row in
// which the field has no value.
func keptByNot(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.Match:
		return x.Kind != plan.CIDR
	case *plan.Cmp:
		_, l := x.L.(*plan.Field)
		_, r := x.R.(*plan.Field)
		return x.Op == plan.Eq && !(l && r)
	case *plan.In, *plan.InQuery, *plan.IsNull, *plan.IsEmpty:
		return true
	case *plan.And:
		for _, item := range x.Items {
			if !keptByNot(item) {
				return false
			}
		}
		return true
	}
	return false
}

func (c *speller) all(level int, items []plan.Expr) frag {
	out := make([]frag, len(items))
	for i, item := range items {
		out[i] = c.expr(item)
	}
	return combine(level, out)
}

// value writes an expression where a value stands.
func (c *speller) value(e plan.Expr) string { return c.expr(e).String() }

// operand writes a value beside an operator.
func (c *speller) operand(e plan.Expr, level int) string { return c.expr(e).at(level) }

func (c *speller) values(items []plan.Expr) string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = c.value(item)
	}
	return strings.Join(out, ", ")
}

func (c *speller) expr(e plan.Expr) frag {
	switch x := e.(type) {
	case *plan.And:
		return c.all(lvlAnd, c.withoutImplied(x.Items))
	case *plan.Or:
		return c.all(lvlOr, x.Items)
	case *plan.Not:
		return c.not(x)
	case *plan.Cmp:
		return c.cmp(x, false)
	case *plan.Match:
		return c.match(x, false)
	case *plan.In:
		return c.in(x, false)
	case *plan.InQuery:
		return c.inQuery(x, false)
	case *plan.IsNull:
		if c.own {
			return atom("isnull(" + c.value(x.X) + ")")
		}
		return atom("isempty(" + c.value(x.X) + ")")
	case *plan.IsEmpty:
		return atom("isempty(" + c.value(x.X) + ")")
	case *plan.Field:
		return atom(c.field(x.Name))
	case *plan.EventTime:
		return atom(c.eventTime(x))
	case *plan.Lit:
		return c.lit(x)
	case *plan.Arith:
		level := lvlAdd
		switch x.Op {
		case "*", "/", "%":
			level = lvlMul
		case "+", "-":
		default:
			return c.cannot(plan.NotMapped, "arithmetic")
		}
		if out, ok := c.binAt(x); ok {
			return out
		}
		if out, ok := c.weekSpan(x); ok {
			return out
		}
		return leveled(c.operand(x.L, level)+" "+x.Op+" "+c.operand(x.R, level+1), level)
	case *plan.Neg:
		return leveled("-"+c.operand(x.X, lvlUnary), lvlUnary)
	case *plan.Call:
		return c.call(x)
	case *plan.Index:
		return c.index(x)
	case *plan.Star:
		return atom("*")
	case *plan.Scalar:
		text, no := subquery(x.Sub, c.w)
		if no != nil {
			return c.cannot(no.Reason, no.What)
		}
		return atom("toscalar(" + text + ")")
	case *plan.OpaqueExpr:
		if x.Lang == plan.KQL {
			if words := " " + strings.Join(strings.Fields(x.Text), " ") + " "; enclosed(x.Text) || !strings.Contains(words, " or ") && !strings.Contains(words, " and ") {
				return leveled(x.Text, lvlTest)
			}
			return leveled(x.Text, lvlOr-1)
		}
		return c.cannot(x.Reason, x.What)
	case *plan.AnyField:
		return atom(c.eventText(x.Span))
	}
	return c.cannot(plan.NotMapped, "expression")
}

// eventText is the text of the event as a value. No KQL table has a column
// for it, so a name stands for it that the note asks to replace.
func (c *speller) eventText(span plan.Span) string {
	c.w.Note(span, plan.NoteEventText, "%s stands for the text of the event: replace it with the column that holds it.", plan.RawName)
	return plan.RawName
}

// withoutImplied drops "one of the two fields has a value" beside a != b: KQL
// reads that condition from the comparison itself.
func (c *speller) withoutImplied(items []plan.Expr) []plan.Expr {
	implied := map[string]bool{}
	for _, item := range items {
		if n, ok := item.(*plan.Not); ok && !n.Strict {
			if eq, ok := n.X.(*plan.Cmp); ok && eq.Op == plan.Eq {
				l, lok := eq.L.(*plan.Field)
				r, rok := eq.R.(*plan.Field)
				if lok && rok {
					implied[plan.DumpExpr(c.regroup(plan.OrOf(
						&plan.Not{X: &plan.IsNull{X: plan.F(l.Name)}},
						&plan.Not{X: &plan.IsNull{X: plan.F(r.Name)}})))] = true
				}
			}
		}
	}
	if len(implied) == 0 {
		return items
	}
	var out []plan.Expr
	for _, item := range items {
		if !implied[plan.DumpExpr(item)] {
			out = append(out, item)
		}
	}
	return out
}

// hasValue and noValue test whether a value is there. A KQL text is never
// missing, only empty, so a plan of another language asks for empty.
func (c *speller) hasValue(e plan.Expr) frag {
	if c.own {
		return atom("isnotnull(" + c.value(e) + ")")
	}
	return atom("isnotempty(" + c.value(e) + ")")
}

func (c *speller) noValue(e plan.Expr) frag {
	if c.own {
		return atom("isnull(" + c.value(e) + ")")
	}
	return atom("isempty(" + c.value(e) + ")")
}

// operandFields are the fields a test reads.
func operandFields(e plan.Expr) []plan.Expr {
	var out []plan.Expr
	seen := map[string]bool{}
	var walk func(plan.Expr)
	walk = func(e plan.Expr) {
		switch e.(type) {
		// A member can be missing where its column is not: it is the value
		// the test reads.
		case *plan.Field, *plan.EventTime, *plan.Index:
			if key := plan.DumpExpr(e); !seen[key] {
				seen[key] = true
				out = append(out, e)
			}
			return
		}
		for _, child := range plan.Children(e) {
			walk(child)
		}
	}
	walk(e)
	return out
}

// present adds to a test that keeps rows without a value the guards that drop
// them.
func (c *speller) present(test plan.Expr, f frag) frag {
	var items []frag
	for _, field := range operandFields(test) {
		items = append(items, c.hasValue(field))
	}
	return combine(lvlAnd, append(items, f))
}

// orMissing adds to a test that drops rows without a value the tests that
// keep them.
func (c *speller) orMissing(test plan.Expr, f frag) frag {
	var items []frag
	for _, field := range operandFields(test) {
		items = append(items, c.noValue(field))
	}
	return combine(lvlOr, append(items, f))
}

// not writes a negated test. KQL's text tests, equality and lists keep the
// rows without a value when negated; ordering, address and boolean tests drop
// them.
func (c *speller) not(n *plan.Not) frag {
	// textual writes the negation with a negated operator.
	textual := func(f frag) frag {
		if n.Strict {
			return c.present(n.X, f)
		}
		return f
	}
	// dropping writes the negation with not(), which is unknown on null.
	dropping := func(f frag) frag {
		not := atom("not(" + f.String() + ")")
		if n.Strict {
			return not
		}
		return c.orMissing(n.X, not)
	}
	switch x := n.X.(type) {
	case *plan.IsNull:
		return c.hasValue(x.X)
	case *plan.IsEmpty:
		return atom("isnotempty(" + c.value(x.X) + ")")
	case *plan.Cmp:
		if x.Op == plan.Eq {
			if isEmptyText(x) {
				return atom("isnotempty(" + c.value(x.L) + ")")
			}
			l, lok := x.L.(*plan.Field)
			r, rok := x.R.(*plan.Field)
			if lok && rok && !n.Strict && !c.own {
				c.w.Note(x.Span, "missing-values", "KQL drops the rows in which both %s and %s have no value.", l.Name, r.Name)
			}
			return textual(c.cmp(x, true))
		}
		// An ordering comparison.
		if c.own {
			return dropping(c.cmp(x, false))
		}
		flipped := *x
		flipped.Op = map[plan.CmpOp]plan.CmpOp{plan.Lt: plan.Ge, plan.Le: plan.Gt, plan.Gt: plan.Le, plan.Ge: plan.Lt}[x.Op]
		if n.Strict {
			return c.cmp(&flipped, false)
		}
		return c.orMissing(x, c.cmp(&flipped, false))
	case *plan.Match:
		if x.Kind == plan.CIDR {
			return dropping(c.match(x, false))
		}
		return textual(c.match(x, true))
	case *plan.In:
		return textual(c.in(x, true))
	case *plan.InQuery:
		return textual(c.inQuery(x, true))
	case *plan.And:
		return textual(atom("not(" + c.expr(x).String() + ")"))
	case *plan.Call:
		if x.Fn == plan.FnHasAny || x.Fn == plan.FnHasAll {
			return textual(atom("not(" + c.expr(x).String() + ")"))
		}
	case *plan.Or, *plan.Not:
		return c.cannot(plan.NotMapped, "negation")
	}
	return dropping(c.expr(n.X))
}

// enclosed reports whether the whole text is inside one pair of brackets.
func enclosed(text string) bool {
	toks := lexChunk(text, 0).toks
	for len(toks) > 0 && toks[len(toks)-1].kind == tEOF {
		toks = toks[:len(toks)-1]
	}
	depth := 0
	for i, tok := range toks {
		switch tok.text {
		case "(":
			depth++
		case ")":
			depth--
		}
		if depth == 0 {
			return i > 0 && i == len(toks)-1
		}
	}
	return false
}

func isEmptyText(x *plan.Cmp) bool {
	lit, ok := x.R.(*plan.Lit)
	if !ok || x.Op != plan.Eq || lit.Kind != plan.String || lit.Text != "" {
		return false
	}
	_, literal := x.L.(*plan.Lit)
	return !literal
}

func stringLit(e plan.Expr) bool {
	lit, ok := e.(*plan.Lit)
	return ok && lit.Kind == plan.String
}

func nullLit(e plan.Expr) bool {
	lit, ok := e.(*plan.Lit)
	return ok && lit.Kind == plan.Null
}

func (c *speller) cmp(x *plan.Cmp, negated bool) frag {
	l, r, op := x.L, x.R, x.Op
	if _, ok := l.(*plan.Lit); ok {
		if _, ok := r.(*plan.Lit); !ok {
			l, r, op = r, l, mirrored[op]
		}
	}
	if nullLit(l) || nullLit(r) {
		return c.cannot(plan.NotMapped, "null-comparison")
	}
	if isEmptyText(x) {
		return atom("isempty(" + c.value(x.L) + ")")
	}
	var symbol string
	switch op {
	case plan.Eq:
		_, lf := l.(*plan.Field)
		_, rf := r.(*plan.Field)
		ci := x.CI && (stringLit(r) || lf && rf || !isLit(r))
		symbol = map[[2]bool]string{{false, false}: "==", {true, false}: "=~", {false, true}: "!=", {true, true}: "!~"}[[2]bool{ci, negated}]
	case plan.Lt, plan.Le, plan.Gt, plan.Ge:
		symbol = map[plan.CmpOp]string{plan.Lt: "<", plan.Le: "<=", plan.Gt: ">", plan.Ge: ">="}[op]
	default:
		return c.cannot(plan.NotMapped, "comparison")
	}
	return leveled(c.operand(l, lvlAdd)+" "+symbol+" "+c.operand(r, lvlAdd), lvlTest)
}

func isLit(e plan.Expr) bool {
	_, ok := e.(*plan.Lit)
	return ok
}

var matchOperators = map[plan.MatchKind]string{
	plan.Contains: "contains", plan.Prefix: "startswith", plan.Suffix: "endswith",
	plan.Term: "has", plan.TermPrefix: "hasprefix", plan.TermSuffix: "hassuffix",
}

// subject writes the left side of a string test; the whole row is "*".
func (c *speller) subject(e plan.Expr) string {
	if _, ok := e.(*plan.AnyField); ok {
		return "*"
	}
	return c.operand(e, lvlAdd)
}

func (c *speller) match(x *plan.Match, negated bool) frag {
	not := ""
	if negated {
		not = "!"
	}
	if _, row := x.X.(*plan.AnyField); row {
		if !c.own && x.Kind != plan.Term {
			c.w.Note(x.Span, "term-match", "The source searches the event text; KQL looks at each column.")
		}
		// "*" takes has, hasprefix, hassuffix, contains and matches regex, so
		// a test of the start or end of a value is a regular expression.
		if lit, ok := x.Pattern.(*plan.Lit); ok && (x.Kind == plan.Prefix || x.Kind == plan.Suffix) {
			pattern := regexp.QuoteMeta(lit.Text)
			if x.Kind == plan.Prefix {
				pattern = "^" + pattern
			} else {
				pattern += "$"
			}
			anchored := *x
			anchored.Kind, anchored.Flavor, anchored.Pattern = plan.Regex, plan.KQL, &plan.Lit{Kind: plan.String, Text: pattern}
			x = &anchored
		}
	}
	if op, ok := matchOperators[x.Kind]; ok {
		// Every value holds the empty text: the test says that there is one.
		if lit, isLiteral := x.Pattern.(*plan.Lit); isLiteral && lit.Kind == plan.String && lit.Text == "" && !c.own {
			if _, row := x.X.(*plan.AnyField); !row {
				if negated {
					return c.noValue(x.X)
				}
				return c.hasValue(x.X)
			}
		}
		if !x.CI {
			op += "_cs"
		}
		var pattern string
		if lit, isLiteral := x.Pattern.(*plan.Lit); isLiteral {
			pattern = quote(lit.Text)
		} else {
			pattern = c.operand(x.Pattern, lvlAdd)
		}
		return leveled(c.subject(x.X)+" "+not+op+" "+pattern, lvlTest)
	}
	var out string
	switch x.Kind {
	case plan.CIDR:
		lit, ok := x.Pattern.(*plan.Lit)
		if _, row := x.X.(*plan.AnyField); row || ok && lit.Kind != plan.String {
			return c.cannot(plan.NotMapped, "cidr")
		}
		name := "ipv4_is_in_range"
		if ok && strings.Contains(lit.Text, ":") {
			name = "ipv6_is_in_range"
		}
		return atom(name + "(" + c.value(x.X) + ", " + c.value(x.Pattern) + ")")
	case plan.Glob:
		var re strings.Builder
		re.WriteString("(?s)^")
		if x.CI {
			re.Reset()
			re.WriteString("(?is)^")
		}
		for _, tok := range x.Glob {
			switch {
			case tok.Any:
				re.WriteString(".*")
			case tok.One:
				re.WriteString(".")
			default:
				re.WriteString(regexp.QuoteMeta(tok.Lit))
			}
		}
		re.WriteString("$")
		out = quote(re.String())
	case plan.Regex:
		lit, ok := x.Pattern.(*plan.Lit)
		if !ok {
			if x.CI || x.Full {
				return c.cannot(plan.NotMapped, "regex")
			}
			out = c.operand(x.Pattern, lvlAdd)
			break
		}
		pattern := lit.Text
		if x.Flavor != plan.KQL {
			if tests, ok := lookaheadTests(pattern); ok {
				c.w.Note(x.Span, plan.NoteRegexDialect, "Look-ahead assertions were rewritten as separate RE2 tests.")
				var frags []frag
				for _, test := range tests {
					if x.CI {
						test = "(?i)" + test
					}
					frags = append(frags, leveled(c.subject(x.X)+" matches regex "+quote(test), lvlTest))
				}
				all := combine(lvlAnd, frags)
				if negated {
					return atom("not(" + all.String() + ")")
				}
				return all
			}
			var no, repaired bool
			if pattern, no, repaired = re2(pattern); no {
				// KQL regular expressions are RE2: no look-around, no back-references.
				return c.cannot(plan.NoEquivalent, "regex")
			}
			if repaired {
				c.w.Note(x.Span, plan.NoteRegexDialect, "The regular expression was rewritten for Kusto's RE2 dialect.")
			}
		}
		if x.Full {
			pattern = "^(?:" + pattern + ")$"
			// For an expression over the whole value the dot is any character.
			if strings.Contains(pattern, ".") {
				pattern = "(?s)" + pattern
			}
		}
		if x.CI {
			pattern = "(?i)" + pattern
		}
		out = quote(pattern)
	default:
		return c.cannot(plan.NotMapped, "match")
	}
	test := c.subject(x.X) + " matches regex " + out
	if negated {
		return atom("not(" + test + ")")
	}
	return leveled(test, lvlTest)
}

// re2Escapes are the letters RE2 reads after a backslash.
var re2Escapes = map[byte]bool{
	'a': true, 'b': true, 'f': true, 'n': true, 'r': true, 't': true, 'v': true,
	'A': true, 'z': true, 'B': true, 'd': true, 'D': true, 's': true, 'S': true,
	'w': true, 'W': true, 'p': true, 'P': true, 'x': true, 'u': true, 'U': true,
	'Q': true, 'E': true, 'C': true,
}

// re2 spells named groups as RE2 does, reads an unknown escape as its letter,
// rewrites a look-ahead of the form ".*(?=X)" and closes a group left open at
// the end. It reports whether the pattern is outside RE2 and whether it was
// changed.
func re2(pattern string) (string, bool, bool) {
	repaired := false
	if strings.Contains(pattern, ".*(?=") {
		if out, ok := rewriteLookahead(pattern); ok {
			pattern, repaired = out, true
		}
	}
	var b strings.Builder
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == '\\' && i+1 < len(pattern) {
			c := pattern[i+1]
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
				if !re2Escapes[c] {
					b.WriteByte(c)
					i++
					repaired = true
					continue
				}
			}
			b.WriteString(pattern[i : i+2])
			i++
			continue
		}
		rest := pattern[i:]
		if strings.HasPrefix(rest, "(?<") && !strings.HasPrefix(rest, "(?<=") && !strings.HasPrefix(rest, "(?<!") {
			b.WriteString("(?P<")
			i += 2
			continue
		}
		b.WriteByte(pattern[i])
	}
	out := b.String()
	if _, err := regexp.Compile(out); err != nil {
		if strings.Contains(err.Error(), "missing closing )") {
			out += ")"
			repaired = true
			if _, err2 := regexp.Compile(out); err2 == nil {
				return out, false, repaired
			}
		}
		return out, true, repaired
	}
	return out, false, repaired
}

// rewriteLookahead rewrites ".*(?=X)" as "[^X]*", which matches up to the
// first X without consuming it.
func rewriteLookahead(pattern string) (string, bool) {
	const marker = ".*(?="
	for {
		i := strings.Index(pattern, marker)
		if i < 0 {
			return pattern, true
		}
		j := i + len(marker)
		depth := 1
		for j < len(pattern) && depth > 0 {
			switch pattern[j] {
			case '(':
				depth++
			case ')':
				depth--
			}
			j++
		}
		if depth != 0 {
			return pattern, false
		}
		x := pattern[i+len(marker) : j-1]
		if strings.HasPrefix(x, "\\") && len(x) == 2 {
			x = x[1:]
		}
		if strings.HasPrefix(x, "[") && strings.HasSuffix(x, "]") && len(x) > 2 {
			x = x[1 : len(x)-1]
		}
		if len(x) != 1 && !strings.HasPrefix(pattern[i+len(marker):j-1], "[") {
			return pattern, false
		}
		pattern = pattern[:i] + "[^" + x + "]*" + pattern[j:]
	}
}

// lookaheadTests rewrites a pattern made only of look-aheads at the start,
// such as "^(?=.*[a-z])(?=.*[A-Z])(?=.{10,})", as the tests each asserts.
func lookaheadTests(pattern string) ([]string, bool) {
	if !strings.HasPrefix(pattern, "^") {
		return nil, false
	}
	rest := pattern[1:]
	if rest == "" || !strings.HasPrefix(rest, "(?=") {
		return nil, false
	}
	var tests []string
	for rest != "" {
		if !strings.HasPrefix(rest, "(?=") {
			return nil, false
		}
		depth, end := 1, 4
		for end < len(rest) && depth > 0 {
			switch rest[end] {
			case '(':
				depth++
			case ')':
				depth--
			}
			end++
		}
		if depth != 0 {
			return nil, false
		}
		body := rest[4 : end-1]
		rest = rest[end:]
		switch {
		case strings.HasPrefix(body, ".*"):
			x := body[2:]
			if x == "" {
				return nil, false
			}
			tests = append(tests, "^.*"+x+".*$")
		case strings.HasPrefix(body, ".{"):
			tests = append(tests, "^"+body+"$")
		default:
			return nil, false
		}
	}
	if len(tests) == 0 {
		return nil, false
	}
	return tests, true
}

// list writes the values of "in"; ci reports whether a value is a text.
func (c *speller) list(items []plan.Expr) (string, bool) {
	text := false
	for _, item := range items {
		if nullLit(item) {
			c.cannot(plan.NotMapped, "null-comparison")
		}
		text = text || stringLit(item) || !isLit(item)
	}
	if len(items) == 0 {
		c.cannot(plan.NotMapped, "empty-list")
	}
	return "(" + c.values(items) + ")", text
}

func inOperator(ci, negated bool) string {
	op := "in"
	if ci {
		op = "in~"
	}
	if negated {
		op = "!" + op
	}
	return op
}

func (c *speller) in(x *plan.In, negated bool) frag {
	list, text := c.list(x.Items)
	return leveled(c.operand(x.X, lvlAdd)+" "+inOperator(x.CI && text, negated)+" "+list, lvlTest)
}

func (c *speller) inQuery(x *plan.InQuery, negated bool) frag {
	// Of the other ways to match the values of a table, KQL has has_any only.
	if x.Kind != "" && (x.Kind != plan.Term || !x.CI) {
		return c.cannot(plan.NoEquivalent, "sub-query-match")
	}
	// A table of rows of its own with one column is a list of its values in KQL:
	// the reader reads datatable(...) in the brackets as that list.
	if x.Kind == "" && x.Sub != nil && len(x.Sub.Stages) == 0 && x.Sub.Source != nil && x.Sub.Source.Kind == plan.SourceRows && len(x.Sub.Source.Names) == 1 && len(x.Sub.Source.Rows) > 0 {
		items := make([]plan.Expr, len(x.Sub.Source.Rows))
		ok := true
		for i, row := range x.Sub.Source.Rows {
			if len(row) != 1 {
				ok = false
				break
			}
			items[i] = row[0]
		}
		if ok {
			c.w.Note(x.Span, "assumed-definition", "The rows of the table are written as a list of their values; the source tests the values of its one column.")
			return c.in(&plan.In{Span: x.Span, X: x.X, Items: items, CI: x.CI}, negated)
		}
	}
	sub, no := subquery(x.Sub, c.w)
	if no != nil {
		return c.cannot(no.Reason, no.What)
	}
	bare := x.Sub != nil && len(x.Sub.Stages) == 0 && x.Sub.Source.Kind != plan.SourceUnion && x.Sub.Source.Kind != plan.SourceRows
	if x.Kind == plan.Term {
		test := atom(c.operand(x.X, lvlAdd) + " has_any (" + sub + ")")
		if negated {
			return atom("not(" + test.String() + ")")
		}
		return leveled(test.String(), lvlTest)
	}
	if x.Sub == nil || bare {
		// A table name alone in the brackets reads as a value.
		return c.cannot(plan.NotMapped, "sub-query")
	}
	return leveled(c.operand(x.X, lvlAdd)+" "+inOperator(x.CI, negated)+" ("+sub+")", lvlTest)
}

func (c *speller) index(x *plan.Index) frag {
	base := c.expr(x.X).at(lvlAtom)
	if lit, ok := x.Key.(*plan.Lit); ok && lit.Kind == plan.String {
		if f, isField := x.X.(*plan.Field); isField && identifier(lit.Text) {
			return atom(c.field(f.Name + "." + lit.Text))
		}
		if identifier(lit.Text) {
			return atom(base + "." + lit.Text)
		}
	}
	// The pinned parser does not read an index directly on a name in
	// brackets.
	if strings.HasPrefix(base, "['") && strings.HasSuffix(base, "']") {
		base = "(" + base + ")"
	}
	return atom(base + "[" + c.value(x.Key) + "]")
}
