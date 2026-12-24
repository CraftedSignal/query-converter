package eql

import (
	"strconv"
	"strings"

	eqlparser "github.com/craftedsignal/eql-parser"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// EQL is three-valued: a test on a missing field is null, and the event does
// not match, also under "not". Every test reads as a plan.Truth.

// eventTimeField is EQL's name for the time of the event.
const eventTimeField = "@timestamp"

// maxSplit bounds how deep an unreadable condition is taken apart.
const maxSplit = 32

// condition reads a boolean expression. What the module does not accept is
// split at its "or", "and", brackets and "not", so that only the unreadable
// part stays text.
func (r *reader) condition(toks []token, depth int) plan.Truth {
	if n, ok := r.attach(toks); ok {
		return r.test(n)
	}
	if depth < maxSplit {
		for _, op := range []struct {
			keyword string
			join    func(...plan.Truth) plan.Truth
		}{{"or", plan.TOr}, {"and", plan.TAnd}} {
			if parts := splitAt(toks, op.keyword); len(parts) > 1 {
				items := make([]plan.Truth, len(parts))
				for i, part := range parts {
					items[i] = r.condition(part, depth+1)
				}
				return spanned(op.join(items...), span(toks))
			}
		}
		last := len(toks) - 1
		if last > 1 && toks[0].text == "(" && toks[last].text == ")" && closing(toks) == last {
			return r.condition(toks[1:last], depth+1)
		}
		if last > 0 && word(toks[0], "not") && toks[1].text == "(" && closing(toks[1:]) == last-1 {
			return spanned(plan.TNot(r.condition(toks[1:], depth+1)), span(toks))
		}
	}
	return r.opaqueTruth(span(toks), plan.Unreadable, "")
}

// closing returns the index of the bracket that closes toks[0].
func closing(toks []token) int {
	depth := 0
	for i, t := range toks {
		if opens(t) {
			depth++
		} else if closes(t) {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// splitAt splits at the top-level keyword. It returns nil when the brackets do
// not balance or a part would be empty.
func splitAt(toks []token, keyword string) [][]token {
	var out [][]token
	depth, start := 0, 0
	for i, t := range toks {
		switch {
		case opens(t):
			depth++
		case closes(t):
			depth--
		case depth == 0 && word(t, keyword):
			if i == start {
				return nil
			}
			out = append(out, toks[start:i])
			start = i + 1
		}
	}
	if depth != 0 || start >= len(toks) {
		return nil
	}
	return append(out, toks[start:])
}

// spanned gives the true form of a truth value the range of its source text.
func spanned(t plan.Truth, at plan.Span) plan.Truth {
	switch x := t.T.(type) {
	case *plan.And:
		if x.Span.Empty() {
			x.Span = at
		}
	case *plan.Or:
		if x.Span.Empty() {
			x.Span = at
		}
	case *plan.Not:
		if x.Span.Empty() {
			x.Span = at
		}
	}
	return t
}

func (r *reader) opaqueExpr(at plan.Span, reason plan.Reason, what string) *plan.OpaqueExpr {
	return &plan.OpaqueExpr{Span: at, Lang: plan.EQL, Text: r.slice(at), Reason: reason, What: what}
}

func (r *reader) opaqueTruth(at plan.Span, reason plan.Reason, what string) plan.Truth {
	return plan.Strict(r.opaqueExpr(at, reason, what))
}

func unwrap(n *node) *node {
	for len(n.kids) == 1 {
		if _, ok := n.expr.(*eqlparser.Paren); !ok {
			break
		}
		n = n.kids[0]
	}
	return n
}

func isComparison(op string) bool {
	switch op {
	case "==", "!=", "<", "<=", ">", ">=":
		return true
	}
	return false
}

// isTest reports whether the node is a test rather than a value.
func isTest(n *node) bool {
	switch x := unwrap(n).expr.(type) {
	case *eqlparser.Binary:
		return x.Op == "and" || x.Op == "or" || isComparison(x.Op)
	case *eqlparser.Not, *eqlparser.InExpr, *eqlparser.PatternExpr, *eqlparser.Lineage:
		return true
	case *eqlparser.Call:
		return testFunctions[strings.ToLower(x.Name)]
	}
	return false
}

// operands collects the operands of a chain of one logical operator.
func operands(n *node, op string, into []*node) []*node {
	if b, ok := n.expr.(*eqlparser.Binary); ok && b.Op == op {
		return operands(n.kids[1], op, operands(n.kids[0], op, into))
	}
	return append(into, n)
}

func (r *reader) test(n *node) plan.Truth {
	switch x := n.expr.(type) {
	case *eqlparser.Paren:
		return r.test(n.kids[0])
	case *eqlparser.Binary:
		switch {
		case x.Op == "and" || x.Op == "or":
			parts := operands(n, x.Op, nil)
			items := make([]plan.Truth, len(parts))
			for i, part := range parts {
				items[i] = r.test(part)
			}
			if x.Op == "and" {
				return spanned(plan.TAnd(items...), n.at)
			}
			return spanned(plan.TOr(items...), n.at)
		case isComparison(x.Op):
			return r.comparison(n, x.Op)
		}
	case *eqlparser.Not:
		return spanned(plan.TNot(r.test(n.kids[0])), n.at)
	case *eqlparser.InExpr:
		return r.membership(n, x)
	case *eqlparser.PatternExpr:
		return r.pattern(n, x)
	case *eqlparser.Call:
		if t, ok := r.testCall(n, x); ok {
			return t
		}
		return plan.Strict(r.value(n))
	case *eqlparser.Field:
		return plan.Strict(r.value(n))
	case *eqlparser.Literal:
		if x.Kind == eqlparser.LitBool {
			return plan.Known(r.value(n))
		}
	case *eqlparser.Lineage:
		return r.opaqueTruth(n.at, plan.NotMapped, x.Kind+"_of")
	}
	return r.opaqueTruth(n.at, plan.NotMapped, "value-as-test")
}

func isNullLiteral(n *node) bool {
	lit, ok := unwrap(n).expr.(*eqlparser.Literal)
	return ok && lit.Kind == eqlparser.LitNull
}

func boolLiteral(n *node) (value, ok bool) {
	lit, ok := unwrap(n).expr.(*eqlparser.Literal)
	if !ok || lit.Kind != eqlparser.LitBool {
		return false, false
	}
	return lit.Bool, true
}

var cmpOps = map[string]plan.CmpOp{"==": plan.Eq, "!=": plan.Eq, "<": plan.Lt, "<=": plan.Le, ">": plan.Gt, ">=": plan.Ge}

// mirrored is the operator after the two sides change places.
var mirrored = map[plan.CmpOp]plan.CmpOp{plan.Eq: plan.Eq, plan.Lt: plan.Gt, plan.Le: plan.Ge, plan.Gt: plan.Lt, plan.Ge: plan.Le}

func (r *reader) comparison(n *node, op string) plan.Truth {
	left, right := n.kids[0], n.kids[1]
	negate := func(t plan.Truth, on bool) plan.Truth {
		if !on {
			return t
		}
		return spanned(plan.TNot(t), n.at)
	}
	equality := op == "==" || op == "!="
	switch {
	case isNullLiteral(left) || isNullLiteral(right):
		// "== null" is EQL's test for a missing or null value.
		other := left
		if isNullLiteral(left) {
			other = right
		}
		if !equality || isNullLiteral(other) || isTest(other) {
			return r.opaqueTruth(n.at, plan.NotMapped, "compare-null")
		}
		subject := r.value(other)
		// "?" changes nothing in a null test, and writers always set it.
		inner := subject
		if at, ok := inner.(*plan.Index); ok {
			inner = at.X
		}
		if f, ok := inner.(*plan.Field); ok {
			f.Optional = false
		}
		return negate(plan.Known(&plan.IsNull{Span: n.at, X: subject}), op == "!=")
	case isTest(left) || isTest(right):
		test, other := left, right
		if !isTest(test) {
			test, other = right, left
		}
		want, ok := boolLiteral(other)
		if !equality || !ok {
			return r.opaqueTruth(n.at, plan.NotMapped, "compare-test")
		}
		return negate(r.test(test), want == (op == "!="))
	}
	l, rv, cmp := r.value(left), r.value(right), cmpOps[op]
	if _, leftLit := l.(*plan.Lit); leftLit {
		if _, rightLit := rv.(*plan.Lit); !rightLit {
			l, rv, cmp = rv, l, mirrored[cmp]
		}
	}
	return negate(plan.Strict(&plan.Cmp{Span: n.at, Op: cmp, L: l, R: rv}), op == "!=")
}

func (r *reader) values(kids []*node) []plan.Expr {
	out := make([]plan.Expr, len(kids))
	for i, kid := range kids {
		out[i] = r.value(kid)
	}
	return out
}

func (r *reader) membership(n *node, x *eqlparser.InExpr) plan.Truth {
	for _, item := range n.kids[1:] {
		if isNullLiteral(item) {
			return r.opaqueTruth(n.at, plan.NotMapped, "in-null")
		}
	}
	t := plan.Strict(&plan.In{Span: n.at, X: r.value(n.kids[0]), Items: r.values(n.kids[1:]), CI: x.Insensitive})
	if x.Negated {
		return spanned(plan.TNot(t), n.at)
	}
	return t
}

// stringLiterals returns the decoded strings; ok is false when one of the
// nodes is something else.
func stringLiterals(kids []*node) ([]string, bool) {
	out := make([]string, len(kids))
	for i, kid := range kids {
		lit, ok := unwrap(kid).expr.(*eqlparser.Literal)
		if !ok || lit.Kind != eqlparser.LitString {
			return nil, false
		}
		out[i] = lit.Value
	}
	return out, true
}

// pattern reads ":", like and regex.
func (r *reader) pattern(n *node, x *eqlparser.PatternExpr) plan.Truth {
	subject, patterns := n.kids[0], n.kids[1:]
	// ":" ignores case; like and regex only with "~".
	ci := x.Kind == eqlparser.PatternSeq || x.Insensitive
	listed := x.Parenthesized || len(patterns) > 1
	texts, ok := stringLiterals(patterns)
	if !ok {
		// ":" with a number or a boolean is plain equality.
		if x.Kind == eqlparser.PatternSeq && !listed && len(patterns) == 1 {
			if lit, isLit := unwrap(patterns[0]).expr.(*eqlparser.Literal); isLit && lit.Kind != eqlparser.LitNull {
				return plan.Strict(&plan.Cmp{Span: n.at, Op: plan.Eq, L: r.value(subject), R: r.value(patterns[0])})
			}
		}
		return r.opaqueTruth(n.at, plan.NotMapped, "pattern-operand")
	}
	if len(texts) == 0 {
		return r.opaqueTruth(n.at, plan.Unreadable, "")
	}
	left := r.value(subject)
	if x.Kind == eqlparser.PatternRegex {
		for i, text := range texts {
			var ok bool
			if texts[i], ok = luceneRegex(text); !ok {
				return r.opaqueTruth(n.at, plan.NotMapped, "regex-syntax")
			}
		}
		return r.anyOf(n, patterns, func(i int, at plan.Span) plan.Expr {
			pattern, full := texts[i], true
			if edged, ok := reanchor(pattern); ok {
				pattern, full = edged, false
			}
			return &plan.Match{Span: n.at, Kind: plan.Regex, X: left, Pattern: &plan.Lit{Span: at, Kind: plan.String, Text: pattern},
				CI: ci, Full: full, Flavor: plan.EQL}
		})
	}
	return r.wildcards(n, left, patterns, texts, ci, listed)
}

// wildcards reads a value tested against one or several wildcard patterns. A
// list without wildcards is a membership test.
func (r *reader) wildcards(n *node, left plan.Expr, patterns []*node, texts []string, ci, listed bool) plan.Truth {
	if listed && !strings.ContainsAny(strings.Join(texts, ""), "*?") {
		items := make([]plan.Expr, len(texts))
		for i, text := range texts {
			items[i] = &plan.Lit{Span: patterns[i].at, Kind: plan.String, Text: text}
		}
		return plan.Strict(&plan.In{Span: n.at, X: left, Items: items, CI: ci})
	}
	return r.anyOf(n, patterns, func(i int, at plan.Span) plan.Expr {
		return wildcard(n.at, at, left, texts[i], ci)
	})
}

// anyOf is true when one of the tests, one per pattern, is true.
func (r *reader) anyOf(n *node, patterns []*node, test func(int, plan.Span) plan.Expr) plan.Truth {
	items := make([]plan.Truth, len(patterns))
	for i, p := range patterns {
		items[i] = plan.Strict(test(i, p.at))
	}
	if len(items) == 1 {
		return items[0]
	}
	return spanned(plan.TOr(items...), n.at)
}

// wildcard reads one pattern with "*" and "?". EQL has no escape for either.
func wildcard(at, patternAt plan.Span, x plan.Expr, pattern string, ci bool) plan.Expr {
	var toks []plan.GlobTok
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			toks = append(toks, plan.GlobTok{Lit: lit.String()})
			lit.Reset()
		}
	}
	for _, c := range pattern {
		switch c {
		case '*':
			flush()
			if len(toks) == 0 || !toks[len(toks)-1].Any {
				toks = append(toks, plan.GlobTok{Any: true})
			}
		case '?':
			flush()
			toks = append(toks, plan.GlobTok{One: true})
		default:
			lit.WriteRune(c)
		}
	}
	flush()
	text := func(s string) *plan.Lit { return &plan.Lit{Span: patternAt, Kind: plan.String, Text: s} }
	isLit := func(t plan.GlobTok) bool { return !t.Any && !t.One }
	match := func(kind plan.MatchKind, s string) plan.Expr {
		return &plan.Match{Span: at, Kind: kind, X: x, Pattern: text(s), CI: ci}
	}
	switch n := len(toks); {
	case n == 0 || (n == 1 && isLit(toks[0])):
		return &plan.Cmp{Span: at, Op: plan.Eq, L: x, R: text(pattern), CI: ci}
	case n == 1 && toks[0].Any:
		return &plan.Not{Span: at, X: &plan.IsNull{Span: at, X: x}}
	case n == 2 && toks[0].Any && isLit(toks[1]):
		return match(plan.Suffix, toks[1].Lit)
	case n == 2 && isLit(toks[0]) && toks[1].Any:
		return match(plan.Prefix, toks[0].Lit)
	case n == 3 && toks[0].Any && isLit(toks[1]) && toks[2].Any:
		return match(plan.Contains, toks[1].Lit)
	}
	return &plan.Match{Span: at, Kind: plan.Glob, X: x, Glob: toks, CI: ci}
}

// testFunctions are the functions that are tests (lower case). Function names
// are matched in any letter case.
var testFunctions = set("startswith", "endswith", "stringcontains", "wildcard", "cidrmatch", "match", "matchlite")

var substringTests = map[string]plan.MatchKind{"startswith": plan.Prefix, "endswith": plan.Suffix, "stringcontains": plan.Contains}

// testCall reads a test function. ok is false when the call is not one in a
// form the plan can say; it then stays a native call.
func (r *reader) testCall(n *node, x *eqlparser.Call) (plan.Truth, bool) {
	name := strings.ToLower(x.Name)
	if !testFunctions[name] || len(n.kids) < 2 {
		return plan.Truth{}, false
	}
	if kind, ok := substringTests[name]; ok {
		if len(n.kids) != 2 {
			return plan.Truth{}, false
		}
		return plan.Strict(&plan.Match{Span: n.at, Kind: kind, X: r.value(n.kids[0]), Pattern: r.value(n.kids[1]), CI: x.Insensitive}), true
	}
	if name == "match" || name == "matchlite" {
		return r.regexCall(n, x)
	}
	patterns := n.kids[1:]
	texts, ok := stringLiterals(patterns)
	if !ok {
		return plan.Truth{}, false
	}
	left := r.value(n.kids[0])
	if name == "wildcard" {
		return r.wildcards(n, left, patterns, texts, x.Insensitive, len(patterns) > 1), true
	}
	return r.anyOf(n, patterns, func(i int, at plan.Span) plan.Expr {
		return &plan.Match{Span: n.at, Kind: plan.CIDR, X: left, Pattern: &plan.Lit{Span: at, Kind: plan.String, Text: texts[i]}}
	}), true
}

// regexCall reads match() and matchLite(), which only Elastic Endgame's EQL
// has: one regular expression per pattern, matched at the start of the text,
// with "." also standing for a line break. Endgame also takes the pattern
// first when only the first of two arguments is a string.
func (r *reader) regexCall(n *node, x *eqlparser.Call) (plan.Truth, bool) {
	subject, patterns := n.kids[0], n.kids[1:]
	if len(patterns) == 1 {
		_, first := stringLiterals(n.kids[:1])
		if _, second := stringLiterals(patterns); first && !second {
			subject, patterns = patterns[0], n.kids[:1]
		}
	}
	texts, ok := stringLiterals(patterns)
	if !ok {
		return plan.Truth{}, false
	}
	caseless := make([]bool, len(texts))
	for i, text := range texts {
		if texts[i], caseless[i], ok = fromStart(text); !ok {
			return plan.Truth{}, false
		}
	}
	left := r.value(subject)
	r.assume(n.at, matchNote)
	return r.anyOf(n, patterns, func(i int, at plan.Span) plan.Expr {
		return &plan.Match{Span: n.at, Kind: plan.Regex, X: left, Pattern: &plan.Lit{Span: at, Kind: plan.String, Text: texts[i]},
			CI: x.Insensitive || caseless[i], Full: true, Flavor: plan.EQL}
	}), true
}

// fromStart writes a pattern that is matched at the start of a text as the
// pattern for the whole value that EQL's "regex" takes: in Lucene's syntax,
// where "." stands for every character, followed by any text. ok is false for
// syntax Lucene does not have.
func fromStart(pattern string) (out string, caseless, ok bool) {
	pattern, caseless, ok = leadingFlags(pattern)
	if !ok {
		return "", false, false
	}
	if len(topBranches(pattern)) > 1 {
		pattern = "(?:" + pattern + ")"
	}
	pattern = "^" + strings.TrimPrefix(pattern, "^")
	// The writer's own ".*" says the one the pattern ends in.
	for _, tail := range []string{".*?", anything} {
		if strings.HasSuffix(pattern, tail) && !escaped(pattern, len(pattern)-len(tail)) {
			pattern = strings.TrimSuffix(pattern, tail)
			break
		}
	}
	out, ok = (&writer{}).branch(&plan.Match{}, pattern)
	return out, caseless, ok
}

// What the reader says where the EQL reference does not.
const (
	memberNote = "A member of a list by its number is read as no value when the list is shorter; Elasticsearch rejects an array index in EQL (\"Array indexes are not supported\")."
	// Elasticsearch computes length() with Java's String.length().
	lengthNote = "length() in Elasticsearch counts UTF-16 code units: a character outside the Basic Multilingual Plane counts as two."
	matchNote  = "match() is read as Elastic Endgame's EQL defines it, from the start of the text; Elasticsearch EQL does not have the function."
)

var arithmeticFunctions = map[string]string{"add": "+", "subtract": "-", "multiply": "*", "divide": "/", "modulo": "%"}

// oneArgument are the functions of one argument with a canonical name.
var oneArgument = map[string]string{"length": plan.FnLen, "string": plan.FnToString, "number": plan.FnToNumber}

func (r *reader) call(n *node, x *eqlparser.Call) plan.Expr {
	args := r.values(n.kids)
	name := strings.ToLower(x.Name)
	canonical := func(fn string, args []plan.Expr) plan.Expr {
		return &plan.Call{Span: n.at, Fn: fn, Native: x.Name, Lang: plan.EQL, Args: args}
	}
	if !x.Insensitive {
		if op, ok := arithmeticFunctions[name]; ok && len(args) == 2 {
			return &plan.Arith{Span: n.at, Op: op, L: args[0], R: args[1]}
		}
		if fn, ok := oneArgument[name]; ok && len(args) == 1 {
			if fn == plan.FnLen {
				r.say(n.at, plan.NoteFunctionNuance, lengthNote)
			}
			return canonical(fn, args)
		}
		switch {
		case name == "concat" && len(args) > 0:
			return canonical(plan.FnConcat, args)
		case name == "substring":
			if out, ok := substring(n.at, args); ok {
				return canonical(plan.FnSubstr, out)
			}
		}
	}
	native := x.Name
	if x.Insensitive {
		native += "~"
	}
	return &plan.Call{Span: n.at, Native: native, Lang: plan.EQL, Args: args}
}

// substring turns EQL's (source, start, [end]) into (source, start, [length]).
// Both positions count from zero and a negative one from the end, as a Python
// slice does; an end before the start gives empty text.
func substring(at plan.Span, args []plan.Expr) ([]plan.Expr, bool) {
	if len(args) != 2 && len(args) != 3 {
		return nil, false
	}
	positions := make([]plan.Expr, len(args)-1)
	for i, a := range args[1:] {
		p, ok := position(at, args[0], a)
		if !ok {
			return nil, false
		}
		positions[i] = p
	}
	out := []plan.Expr{args[0], positions[0]}
	if len(positions) == 1 {
		return out, true
	}
	start, end := positions[0], positions[1]
	from, fromKnown := natural(start)
	to, toKnown := natural(end)
	switch {
	case fromKnown && toKnown:
		return append(out, intLit(at, max(to-from, 0))), true
	case fromKnown && from == 0:
		return append(out, end), true
	}
	return append(out, atLeastZero(at, &plan.Arith{Span: at, Op: "-", L: end, R: start})), true
}

// position counts a position of substring from the start of the text.
func position(at plan.Span, source, p plan.Expr) (plan.Expr, bool) {
	length := &plan.Call{Span: at, Fn: plan.FnLen, Native: "length", Lang: plan.EQL, Args: []plan.Expr{source}}
	if lit, ok := p.(*plan.Lit); ok {
		if _, ok := natural(lit); ok {
			return lit, true
		}
		back, ok := strings.CutPrefix(lit.Text, "-")
		n, err := strconv.Atoi(back)
		if lit.Kind != plan.Int || !ok || err != nil {
			return nil, false
		}
		return atLeastZero(at, &plan.Arith{Span: at, Op: "-", L: length, R: intLit(at, n)}), true
	}
	// The sign of a computed position is known only when the query runs.
	return &plan.Call{Span: at, Fn: plan.FnIf, Native: "substring", Lang: plan.EQL, Args: []plan.Expr{
		&plan.Cmp{Span: at, Op: plan.Lt, L: p, R: intLit(at, 0)},
		atLeastZero(at, &plan.Arith{Span: at, Op: "+", L: length, R: p}),
		p,
	}}, true
}

// natural is the value of a literal whole number that is not negative.
func natural(e plan.Expr) (int, bool) {
	lit, ok := e.(*plan.Lit)
	if !ok || lit.Kind != plan.Int {
		return 0, false
	}
	n, err := strconv.Atoi(lit.Text)
	return n, err == nil && n >= 0 && lit.Text[0] != '-'
}

func intLit(at plan.Span, n int) *plan.Lit {
	return &plan.Lit{Span: at, Kind: plan.Int, Text: strconv.Itoa(n)}
}

// atLeastZero is max_of(x, 0).
func atLeastZero(at plan.Span, x plan.Expr) *plan.Call {
	return &plan.Call{Span: at, Fn: plan.FnMaxOf, Native: "substring", Lang: plan.EQL, Args: []plan.Expr{x, intLit(at, 0)}}
}

func literal(at plan.Span, x *eqlparser.Literal) *plan.Lit {
	out := &plan.Lit{Span: at, Kind: plan.Null}
	switch x.Kind {
	case eqlparser.LitString:
		out.Kind, out.Text = plan.String, x.Value
	case eqlparser.LitBool:
		out.Kind, out.Text = plan.Bool, strconv.FormatBool(x.Bool)
	case eqlparser.LitNumber:
		out.Kind, out.Text = plan.Int, x.Text
		radix := len(x.Text) > 1 && x.Text[0] == '0' && strings.IndexByte("xXoObB", x.Text[1]) >= 0
		if radix {
			if v, err := strconv.ParseUint(x.Text, 0, 64); err == nil {
				out.Text = strconv.FormatUint(v, 10)
			}
		} else if strings.ContainsAny(x.Text, ".eE") {
			out.Kind = plan.Float
		}
	}
	return out
}

func (r *reader) value(n *node) plan.Expr {
	switch x := n.expr.(type) {
	case *eqlparser.Paren:
		return r.value(n.kids[0])
	case *eqlparser.Literal:
		return literal(n.at, x)
	case *eqlparser.Field:
		field := &plan.Field{Span: n.at, Name: x.Name(), Optional: x.Optional}
		// An index at the end reads a member of an array, as in the other
		// languages; one inside a path stays part of the name.
		if last := len(x.Path) - 1; last > 0 && x.Path[last].IsIndex && !x.Path[last-1].IsIndex {
			at := strings.LastIndexByte(field.Name, '[')
			key := &plan.Lit{Span: n.at, Kind: plan.Int, Text: strconv.Itoa(x.Path[last].Index)}
			field.Name = field.Name[:at]
			r.assume(n.at, memberNote)
			return &plan.Index{Span: n.at, X: field, Key: key}
		}
		return field
	case *eqlparser.Unary:
		inner := r.value(n.kids[0])
		if x.Op != "-" {
			return inner
		}
		if lit, ok := inner.(*plan.Lit); ok && (lit.Kind == plan.Int || lit.Kind == plan.Float) && !strings.HasPrefix(lit.Text, "-") {
			return &plan.Lit{Span: n.at, Kind: lit.Kind, Text: "-" + lit.Text}
		}
		return &plan.Neg{Span: n.at, X: inner}
	case *eqlparser.Binary:
		switch x.Op {
		case "+", "-", "*", "/", "%":
			return &plan.Arith{Span: n.at, Op: x.Op, L: r.value(n.kids[0]), R: r.value(n.kids[1])}
		}
	case *eqlparser.Call:
		return r.call(n, x)
	case *eqlparser.Lineage:
		return r.opaqueExpr(n.at, plan.NotMapped, x.Kind+"_of")
	}
	// A test used as a value would lose its null result.
	return r.opaqueExpr(n.at, plan.NotMapped, "test-as-value")
}

// luceneRegex says a regular expression of EQL without Lucene's own operators:
// "@" is any text. ok is false for the operators that other regular expressions
// do not have: the empty language "#", "&", "~", quoted text and the number
// range "<1-9>".
func luceneRegex(pattern string) (string, bool) {
	var b strings.Builder
	class := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case c == '\\' && i+1 < len(pattern):
			i++
			c = pattern[i]
			// A backslash makes the next character literal; only the
			// predefined classes are more than that.
			if !isLetter(c) || strings.IndexByte("dDsSwW", c) >= 0 {
				b.WriteByte('\\')
			}
		case class:
			class = c != ']'
		case c == '[':
			class = true
		case strings.IndexByte(`#&~<"`, c) >= 0:
			return "", false
		case c == '@':
			b.WriteString(".*")
			continue
		}
		b.WriteByte(c)
	}
	return b.String(), true
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
