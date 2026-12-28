package kql

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// node is a parsed expression: a value, or a condition with its three-valued
// meaning.
type node struct {
	v plan.Expr
	t *plan.Truth
}

func value(e plan.Expr) node { return node{v: e} }

func test(t plan.Truth) node { return node{t: &t} }

func (n node) value() plan.Expr {
	if n.t != nil {
		return n.t.T
	}
	return n.v
}

// truth reads the node as a condition; a value used as one is unknown when it
// has no value.
func (n node) truth() plan.Truth {
	if n.t != nil {
		return *n.t
	}
	return plan.Strict(n.v)
}

func (p *parser) enter() {
	p.depth++
	if p.depth > maxDepth {
		p.fail()
	}
}

func (p *parser) leave() { p.depth-- }

func (p *parser) expr() node {
	p.enter()
	defer p.leave()
	return p.chain("or", plan.TOr, func() node { return p.chain("and", plan.TAnd, p.comparison) })
}

// chain reads "a op b op c" for and / or.
func (p *parser) chain(word string, join func(...plan.Truth) plan.Truth, operand func() node) node {
	first := operand()
	if !p.is(word) {
		return first
	}
	items := []plan.Truth{first.truth()}
	for p.accept(word) {
		items = append(items, operand().truth())
	}
	return test(join(items...))
}

type stringOp struct {
	kind plan.MatchKind
	ci   bool
}

// stringOps maps each string operator to its test.
var stringOps = func() map[string]stringOp {
	out := map[string]stringOp{}
	for name, kind := range map[string]plan.MatchKind{
		"contains": plan.Contains, "has": plan.Term, "hasprefix": plan.TermPrefix,
		"hassuffix": plan.TermSuffix, "startswith": plan.Prefix, "endswith": plan.Suffix,
	} {
		out[name] = stringOp{kind, true}
		out[name+"_cs"] = stringOp{kind, false}
	}
	return out
}()

// oldNegations are the obsolete spellings of negated string operators.
var oldNegations = map[string]string{"notcontains": "contains", "notcontains_cs": "contains_cs"}

// aliasOps are string operators that are not documented Kusto operators but
// are read as the documented one they spell, with a note.
var aliasOps = map[string]struct {
	kind plan.MatchKind
	ci   bool
}{
	"has_suffix":    {plan.TermSuffix, true},
	"startswith_ci": {plan.Prefix, true},
}

// listOps are operators that test a value against a list of patterns, like
// has_any, with another kind of match. They are not documented Kusto
// operators and are read as the tests they spell, with a note.
var listOps = map[string]plan.MatchKind{
	"contains_any":   plan.Contains,
	"endswith_any":   plan.Suffix,
	"has_any_suffix": plan.TermSuffix,
}

const aliasNote = "%s is not a documented Kusto operator; it is read as %s."

var comparisons = map[string]plan.CmpOp{"<": plan.Lt, "<=": plan.Le, ">": plan.Gt, ">=": plan.Ge}

var mirrored = map[plan.CmpOp]plan.CmpOp{plan.Eq: plan.Eq, plan.Lt: plan.Gt, plan.Le: plan.Ge, plan.Gt: plan.Lt, plan.Ge: plan.Le}

// compare builds L op R with a literal on the right.
func compare(span plan.Span, op plan.CmpOp, l, r plan.Expr, ci bool) *plan.Cmp {
	if _, ok := l.(*plan.Lit); ok {
		if _, ok := r.(*plan.Lit); !ok {
			l, r, op = r, l, mirrored[op]
		}
	}
	return &plan.Cmp{Span: span, Op: op, L: l, R: r, CI: ci}
}

// A bare "null" is read as Kusto reads it, a name: "The null value of a scalar
// type T is represented in the query language by the null literal T(null)"
// (learn.microsoft.com/kusto/query/scalar-data-types/null-values).
const bareNull = "null is read as the name of a column: a missing value is tested with isnull() and written with its type, as T(null)."

// textOf returns the field whose value or text e is: a function that gives a
// text for a value and none for none keeps what is missing missing.
func textOf(e plan.Expr) (*plan.Field, bool) {
	for {
		switch x := e.(type) {
		case *plan.Field:
			return x, true
		case *plan.Call:
			switch x.Fn {
			case plan.FnToString, plan.FnLower, plan.FnUpper, plan.FnTrim:
				if len(x.Args) == 1 {
					e = x.Args[0]
					continue
				}
			}
		}
		return nil, false
	}
}

// equality gives the truth of l == r.
func equality(span plan.Span, l, r node, ci bool) plan.Truth {
	// A test compared with true or false is the test or its negation.
	for _, pair := range [][2]node{{l, r}, {r, l}} {
		if lit, ok := pair[1].v.(*plan.Lit); ok && lit.Kind == plan.Bool && pair[0].t != nil {
			if lit.Text == "false" {
				return plan.TNot(*pair[0].t)
			}
			return *pair[0].t
		}
	}
	eq := compare(span, plan.Eq, l.value(), r.value(), ci)
	// A KQL text value is never missing: comparing with "" asks for empty.
	if lit, ok := eq.R.(*plan.Lit); ok && lit.Kind == plan.String && lit.Text == "" {
		if _, both := eq.L.(*plan.Lit); !both {
			return plan.Known(&plan.IsEmpty{Span: span, X: eq.L})
		}
	}
	out := plan.Known(eq)
	a, aok := textOf(eq.L)
	b, bok := textOf(eq.R)
	if aok && bok {
		// Two fields without a value are neither equal nor different.
		out.F = plan.AndOf(out.F, plan.OrOf(
			&plan.Not{X: &plan.IsNull{X: plan.F(a.Name)}},
			&plan.Not{X: &plan.IsNull{X: plan.F(b.Name)}}))
	}
	return out
}

func (p *parser) comparison() node {
	p.enter()
	defer p.leave()
	start := p.pos
	left := p.additive()
	if p.search {
		return p.searchTerm(start, left)
	}
	return p.operator(start, left)
}

// operator reads the comparison that follows left, if there is one.
func (p *parser) operator(start int, left node) node {
	t := p.peek()
	if t.kind != tOp && t.kind != tIdent {
		return left
	}
	op := t.text
	negated := false
	if t.kind == tIdent && strings.HasPrefix(op, "!") {
		op, negated = op[1:], true
	}
	if old, ok := oldNegations[op]; ok && t.kind == tIdent {
		op, negated = old, true
	}
	if t.text == "!=~" {
		p.r.q.Notes = append(p.r.q.Notes, plan.Notef(p.since(start), "assumed-definition", aliasNote, "!=~", "!~"))
		op = "!~"
	}
	sign := func(truth plan.Truth) node {
		if negated {
			truth = plan.TNot(truth)
		}
		return test(truth)
	}
	switch op {
	case "==", "=~":
		p.pos++
		right := p.additive()
		return test(equality(p.since(start), left, right, op == "=~"))
	case "!=", "<>", "!~":
		p.pos++
		right := p.additive()
		return test(plan.TNot(equality(p.since(start), left, right, op == "!~")))
	case "<", "<=", ">", ">=":
		p.pos++
		right := p.additive()
		return test(plan.Strict(compare(p.since(start), comparisons[op], left.value(), right.value(), false)))
	case "in", "in~":
		p.pos++
		return p.boolCompare(start, sign(p.membership(start, left.value(), op == "in~")))
	case "between":
		p.pos++
		return p.boolCompare(start, sign(p.between(start, left.value())))
	case "has_any", "has_all":
		p.pos++
		return p.boolCompare(start, sign(p.hasList(start, left.value(), op)))
	case "matches":
		if p.peekAt(1).text != "regex" {
			return left
		}
		p.pos += 2
		pattern := p.additive().value()
		return p.boolCompare(start, sign(plan.Known(&plan.Match{Span: p.since(start), Kind: plan.Regex, X: subject(left.value()), Pattern: pattern, Flavor: plan.KQL})))
	}
	if kind, ok := listOps[op]; ok {
		p.pos++
		return p.boolCompare(start, sign(p.listMatch(start, left.value(), kind, op)))
	}
	if a, ok := aliasOps[op]; ok {
		p.pos++
		pattern := p.additive().value()
		target := map[plan.MatchKind]string{plan.TermSuffix: "hassuffix", plan.Prefix: "startswith"}[a.kind]
		p.r.q.Notes = append(p.r.q.Notes, plan.Notef(p.since(start), "assumed-definition", aliasNote, op, target))
		return p.boolCompare(start, sign(plan.Known(&plan.Match{Span: p.since(start), Kind: a.kind, X: subject(left.value()), Pattern: pattern, CI: a.ci})))
	}
	if s, ok := stringOps[op]; ok {
		p.pos++
		pattern := p.additive().value()
		if lit, ok := pattern.(*plan.Lit); ok && lit.Kind == plan.String && lit.Text == "" && (s.kind == plan.Contains || s.kind == plan.Prefix || s.kind == plan.Suffix) {
			// Every text holds the empty text, also an empty one.
			return sign(plan.TNot(nothing(p.since(start))))
		}
		return p.boolCompare(start, sign(plan.Known(&plan.Match{Span: p.since(start), Kind: s.kind, X: subject(left.value()), Pattern: pattern, CI: s.ci})))
	}
	return left
}

// boolCompare reads "== false" or "!= true" after a test, which is the test
// or its negation.
func (p *parser) boolCompare(start int, n node) node {
	t := p.peek()
	if t.kind != tOp && t.kind != tIdent {
		return n
	}
	op := t.text
	ci := false
	switch op {
	case "==", "=~":
		ci = op == "=~"
	case "!=", "<>", "!~":
		ci = op == "!~"
	default:
		return n
	}
	p.pos++
	right := p.additive()
	lit, ok := right.v.(*plan.Lit)
	if !ok || lit.Kind != plan.Bool {
		p.fail()
	}
	truth := equality(p.since(start), n, right, ci)
	if op == "!=" || op == "<>" || op == "!~" {
		truth = plan.TNot(truth)
	}
	return test(truth)
}

// listMatch reads "x contains_any (a, b)" and its siblings: one match of the
// kind for each item of the list.
func (p *parser) listMatch(start int, x plan.Expr, kind plan.MatchKind, op string) plan.Truth {
	inner := p.group()
	inner.search = false
	vals := p.expandBound(values(inner.list(), nil))
	if len(vals) == 0 {
		return nothing(p.since(start))
	}
	span := p.since(start)
	target := map[plan.MatchKind]string{plan.Contains: "contains", plan.Suffix: "endswith", plan.TermSuffix: "hassuffix"}[kind]
	p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "assumed-definition", aliasNote, op, target))
	truths := make([]plan.Truth, len(vals))
	for i, item := range vals {
		truths[i] = plan.Known(&plan.Match{Span: span, Kind: kind, X: subject(x), Pattern: item, CI: true})
	}
	return plan.TOr(truths...)
}

// expandBound flattens the literal arrays of bindings named in a list.
func (p *parser) expandBound(items []plan.Expr) []plan.Expr {
	var out []plan.Expr
	for _, item := range items {
		if f, ok := item.(*plan.Field); ok {
			if let := p.r.lets[f.Name]; let != nil && let.Value != nil && let.Params == nil {
				if c, ok := let.Value.(*plan.Call); ok && c.Fn == plan.FnArray {
					out = append(out, c.Args...)
					continue
				}
			}
		}
		out = append(out, item)
	}
	return out
}

// subject turns "*" on the left of a string test into the whole row.
func subject(e plan.Expr) plan.Expr {
	if s, ok := e.(*plan.Star); ok {
		return &plan.AnyField{Span: s.Span}
	}
	return e
}

// searchTerm reads one predicate of search: "text", column:"text", or an
// ordinary comparison.
func (p *parser) searchTerm(start int, left node) node {
	var x plan.Expr
	term := left
	switch {
	case p.accept(":"):
		x = left.value()
		term = p.additive()
	default:
		if t := p.peek(); t.kind == tOp && t.text != ")" || t.kind == tIdent && t.text != "and" && t.text != "or" {
			return p.operator(start, left)
		}
	}
	lit, ok := term.v.(*plan.Lit)
	if !ok {
		if x != nil || term.t == nil {
			p.notMapped()
		}
		return term
	}
	if x == nil {
		x = &plan.AnyField{}
	}
	text, kind := lit.Text, plan.Term
	lead, trail := strings.HasPrefix(text, "*"), strings.HasSuffix(text, "*")
	text = strings.TrimSuffix(strings.TrimPrefix(text, "*"), "*")
	switch {
	case text == "" || strings.Contains(text, "*"):
		p.notMapped()
	case lead && trail:
		kind = plan.Contains
	case lead:
		kind = plan.TermSuffix
	case trail:
		kind = plan.TermPrefix
	}
	lit = &plan.Lit{Span: lit.Span, Kind: plan.String, Text: text}
	return test(plan.Known(&plan.Match{Span: p.since(start), Kind: kind, X: x, Pattern: lit, CI: !p.searchCS}))
}

// subquery reports whether the inside of a bracket is a table expression.
func (p *parser) subquery() bool {
	if p.done() {
		return false
	}
	if p.find(p.pos, p.end, "|") < p.end {
		return true
	}
	t := p.peek()
	if t.text == "union" || t.text == "externaldata" || t.text == "datatable" || t.text == wordMaterial {
		return true
	}
	if t.text == "(" && p.match[p.pos] == p.end-1 {
		return p.sub(p.pos+1, p.end-1).subquery()
	}
	return false
}

// nested reads a table expression inside an expression.
func (p *parser) nested() *plan.Pipeline {
	for !p.done() {
		i := p.pos
		if p.toks[i].text == wordMaterial {
			i++
		}
		if i >= p.end || p.toks[i].text != "(" || p.match[i] != p.end-1 {
			break
		}
		p = p.sub(i+1, p.end-1)
	}
	if p.done() {
		p.fail()
	}
	p.enter()
	defer p.leave()
	p.search = false
	return p.pipeline()
}

// list reads comma-separated expressions that fill the range.
func (p *parser) list() []node {
	var out []node
	if p.done() {
		return out
	}
	for _, part := range p.split(p.pos, p.end, ",") {
		item := p.sub(part[0], part[1])
		if item.done() {
			p.fail()
		}
		n := item.expr()
		if !item.done() {
			item.fail()
		}
		out = append(out, n)
	}
	p.pos = p.end
	return out
}

// values flattens the literal arrays of a list of values.
func values(nodes []node, out []plan.Expr) []plan.Expr {
	for _, n := range nodes {
		e := n.value()
		if c, ok := e.(*plan.Call); ok && c.Fn == plan.FnArray {
			for _, item := range c.Args {
				out = values([]node{value(item)}, out)
			}
			continue
		}
		out = append(out, e)
	}
	return out
}

// emptyList reports whether a list holds nothing: no item, or only the names
// of bindings of an empty array.
func (p *parser) emptyList(items []plan.Expr) bool {
	for _, item := range items {
		if !p.emptyArray(item, 0) {
			return false
		}
	}
	return true
}

func (p *parser) emptyArray(e plan.Expr, depth int) bool {
	switch x := e.(type) {
	case *plan.Call:
		return x.Fn == plan.FnArray && len(x.Args) == 0
	case *plan.Field:
		if let := p.r.lets[x.Name]; let != nil && let.Value != nil && let.Params == nil && depth < maxTableDepth {
			return p.emptyArray(let.Value, depth+1)
		}
	}
	return false
}

// nothing is a membership test no row passes.
func nothing(span plan.Span) plan.Truth {
	bool := func(v string) *plan.Lit { return &plan.Lit{Span: span, Kind: plan.Bool, Text: v} }
	return plan.Truth{T: bool("false"), F: bool("true")}
}

func (p *parser) membership(start int, x plan.Expr, ci bool) plan.Truth {
	inner := p.group()
	inner.search = false // a list holds values, not search terms
	if items, ok := inner.literalTable(); ok {
		return plan.Known(&plan.In{Span: p.since(start), X: x, Items: items, CI: ci})
	}
	if inner.subquery() {
		sub := inner.nested()
		inner.firstColumn(sub)
		return plan.Known(&plan.InQuery{Span: p.since(start), X: x, Sub: sub, CI: ci})
	}
	// A bare table of several columns: only its first one counts. A table of
	// one column is left as a name, which the plan resolves itself.
	if sub, narrowed := inner.letTable(); narrowed {
		return plan.Known(&plan.InQuery{Span: p.since(start), X: x, Sub: sub, CI: ci})
	}
	items := values(inner.list(), nil)
	if p.emptyList(items) {
		return nothing(p.since(start))
	}
	return plan.Known(&plan.In{Span: p.since(start), X: x, Items: items, CI: ci})
}

func (p *parser) hasList(start int, x plan.Expr, op string) plan.Truth {
	fn := plan.FnHasAny
	if op == "has_all" {
		fn = plan.FnHasAll
	}
	inner := p.group()
	inner.search = false
	items, literal := inner.literalTable()
	if !literal && op == "has_any" {
		if sub := inner.termTable(); sub != nil {
			return plan.Known(&plan.InQuery{Span: p.since(start), X: x, Sub: sub, CI: true, Kind: plan.Term})
		}
	}
	// A table beside other values is asked for its terms as one alone is.
	tables := map[string]*plan.Pipeline{}
	if !literal && op == "has_any" && !inner.subquery() {
		for _, part := range inner.split(inner.pos, inner.end, ",") {
			item := inner.sub(part[0], part[1])
			if item.boundTable() {
				name := item.peek().text
				if sub := item.termTable(); sub != nil {
					tables[name] = sub
				}
			}
		}
	}
	if literal {
		// The rows of a literal table are the list.
	} else if inner.subquery() {
		sub := inner.nested()
		items = []plan.Expr{&plan.Scalar{Span: sub.Span, Sub: sub}}
	} else {
		items = values(inner.list(), nil)
	}
	if p.emptyList(items) {
		if op != "has_any" {
			// What has_all says of no terms is not written down here.
			p.r.failed = whatEmptyList
			p.notMapped()
		}
		return nothing(p.since(start))
	}
	span := p.since(start)
	truths := make([]plan.Truth, len(items))
	for i, item := range items {
		if f, ok := item.(*plan.Field); ok && tables[f.Name] != nil {
			truths[i] = plan.Known(&plan.InQuery{Span: span, X: x, Sub: tables[f.Name], CI: true, Kind: plan.Term})
		} else if _, ok := item.(*plan.Lit); ok {
			truths[i] = plan.Known(&plan.Match{Span: span, Kind: plan.Term, X: subject(x), Pattern: item, CI: true})
		} else {
			truths[i] = plan.Known(&plan.Call{Span: span, Fn: fn, Native: op, Lang: plan.KQL, Args: []plan.Expr{x, item}})
		}
	}
	if fn == plan.FnHasAll {
		return plan.TAnd(truths...)
	}
	return plan.TOr(truths...)
}

// timeValued reports whether e is certainly a point in time.
func timeValued(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.Lit:
		return x.Kind == plan.Time
	case *plan.Call:
		switch x.Fn {
		case plan.FnAgo, plan.FnNow, plan.FnStartOfDay, plan.FnStartOfHour, plan.FnStartOfWeek, plan.FnStartOfMon, plan.FnStartOfYear, plan.FnToTime:
			return true
		}
	}
	return false
}

func isSpan(e plan.Expr) bool {
	lit, ok := e.(*plan.Lit)
	return ok && lit.Kind == plan.Duration
}

// timeSuffixes end the names of columns that hold a point in time.
var timeSuffixes = []string{"time", "timestamp", "timegenerated"}

// dateTime reports whether e is a point in time, by what computes it or by the
// name of its column.
func (p *parser) dateTime(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.Field:
		if let := p.r.lets[x.Name]; let != nil && let.Value != nil {
			return timeValued(let.Value)
		}
		name := strings.ToLower(x.Name)
		for _, suffix := range timeSuffixes {
			if strings.HasSuffix(name, suffix) {
				return true
			}
		}
		return false
	case *plan.Arith:
		return isSpan(x.R) && p.dateTime(x.L)
	}
	return timeValued(e)
}

// between reads "(low .. high)". A time span as the upper bound of a time is
// counted from the lower bound.
func (p *parser) between(start int, x plan.Expr) plan.Truth {
	inner := p.group()
	low := inner.additive().value()
	inner.expect("..")
	high := inner.additive().value()
	if !inner.done() {
		inner.fail()
	}
	// Only a time takes a span as its upper bound: a span between two spans
	// stays one.
	if lit, ok := high.(*plan.Lit); ok && lit.Kind == plan.Duration && !isSpan(low) && (p.dateTime(low) || p.dateTime(x)) {
		high = &plan.Arith{Span: lit.Span, Op: "+", L: low, R: high}
	}
	span := p.since(start)
	return plan.TAnd(
		plan.Strict(&plan.Cmp{Span: span, Op: plan.Ge, L: x, R: low}),
		plan.Strict(&plan.Cmp{Span: span, Op: plan.Le, L: x, R: high}))
}

func isStar(e plan.Expr) bool {
	_, ok := e.(*plan.Star)
	return ok
}

func (p *parser) additive() node {
	return p.arithmetic(p.multiplicative, "+", "-")
}

func (p *parser) multiplicative() node {
	return p.arithmetic(p.unary, "*", "/", "%")
}

func (p *parser) arithmetic(operand func() node, ops ...string) node {
	start := p.pos
	left := operand()
	for steps := 0; ; steps++ {
		t := p.peek()
		found := false
		for _, op := range ops {
			found = found || t.kind == tOp && t.text == op
		}
		if !found {
			return left
		}
		if steps > maxDepth {
			p.notMapped()
		}
		p.pos++
		right := operand()
		if isStar(left.v) || isStar(right.v) {
			p.fail()
		}
		left = value(&plan.Arith{Span: p.since(start), Op: t.text, L: left.value(), R: right.value()})
	}
}

func (p *parser) unary() node {
	start := p.pos
	switch {
	case p.accept("-"):
		p.enter()
		defer p.leave()
		x := p.unary().value()
		if lit, ok := x.(*plan.Lit); ok && (lit.Kind == plan.Int || lit.Kind == plan.Float || lit.Kind == plan.Duration) && !strings.HasPrefix(lit.Text, "-") {
			return value(&plan.Lit{Span: p.since(start), Kind: lit.Kind, Text: "-" + lit.Text})
		}
		return value(&plan.Neg{Span: p.since(start), X: x})
	case p.accept("+"):
		p.enter()
		defer p.leave()
		return p.unary()
	}
	return p.postfix()
}

// postfix reads member access and indexing.
func (p *parser) postfix() node {
	start := p.pos
	out := p.primary()
	for steps := 0; ; steps++ {
		var key plan.Expr
		switch {
		case p.accept("."):
			if p.is("[") {
				continue // x.[0] is x[0]
			}
			at := p.pos
			if p.peek().kind != tIdent && p.peek().kind != tSpan && p.peek().kind != tNumber && p.peek().text != "[" {
				// A trailing dot after a field, as in "matches regex re.".
				p.r.q.Notes = append(p.r.q.Notes, plan.Notef(p.since(start), "repaired-input", "A trailing dot after a field was ignored."))
				continue
			}
			name := p.name()
			if f, ok := out.v.(*plan.Field); ok && !p.r.isMade(f.Name) && !strings.Contains(name, ".") {
				out = value(&plan.Field{Span: p.since(start), Name: f.Name + "." + name})
				continue
			}
			key = &plan.Lit{Span: p.since(at), Kind: plan.String, Text: name}
		case p.is("["):
			inner := p.group()
			if named, ok := p.namedTime(out.v, inner, start); ok {
				out = value(named)
				continue
			}
			key = inner.expr().value()
			if !inner.done() {
				inner.fail()
			}
			// d["k"] is the path d.k when the key can be part of one.
			if f, ok := out.v.(*plan.Field); ok && !p.r.isMade(f.Name) {
				if lit, ok := key.(*plan.Lit); ok && lit.Kind == plan.String && lit.Text != "" && !strings.ContainsAny(lit.Text, ". ") {
					out = value(&plan.Field{Span: p.since(start), Name: f.Name + "." + lit.Text})
					continue
				}
			}
		default:
			return out
		}
		if steps > maxDepth {
			p.notMapped()
		}
		if part, ok := onlyPart(out.value(), key); ok {
			out = value(&plan.Index{Span: p.since(start), X: part.X, Key: part.Key})
			continue
		}
		out = value(&plan.Index{Span: p.since(start), X: out.value(), Key: key})
	}
}

// namedTime reads the name of the weekday or the month of a time, taken out of
// the list that timeName writes: that is strftime's "%a", "%A", "%b" or "%B".
func (p *parser) namedTime(list plan.Expr, index *parser, start int) (plan.Expr, bool) {
	call, ok := list.(*plan.Call)
	if !ok || call.Fn != plan.FnArray {
		return nil, false
	}
	items := make([]string, len(call.Args))
	for i, arg := range call.Args {
		lit, ok := arg.(*plan.Lit)
		if !ok || lit.Kind != plan.String {
			return nil, false
		}
		items[i] = lit.Text
	}
	for _, letter := range []byte("aAbB") {
		if !slices.Equal(items, names(letter)) {
			continue
		}
		// The tokens around the time: "toint(dayofweek(" t ") / 1d)" or
		// "monthofyear(" t ") - 1".
		before, after := []string{"toint", "(", "dayofweek", "("}, []string{")", "/", "1d", ")"}
		if letter == 'b' || letter == 'B' {
			before, after = []string{"monthofyear", "("}, []string{")", "-", "1"}
		}
		from, to := index.pos+len(before), index.end-len(after)
		if to <= from {
			return nil, false
		}
		for i, text := range before {
			if index.toks[index.pos+i].text != text {
				return nil, false
			}
		}
		for i, text := range after {
			if index.toks[to+i].text != text {
				return nil, false
			}
		}
		of := index.sub(from, to)
		t := of.expr().value()
		if !of.done() {
			return nil, false
		}
		return &plan.Call{Span: p.since(start), Fn: plan.FnFormatTime, Native: "strcat", Lang: plan.KQL, Args: []plan.Expr{t, plan.Str("%" + string(letter))}}, true
	}
	return nil, false
}

// Time span units of KQL by the unit the plan uses.
var spanUnits = map[string]string{
	"d": "d", "day": "d", "days": "d",
	"h": "h", "hr": "h", "hrs": "h", "hour": "h", "hours": "h",
	"m": "m", "min": "m", "minute": "m", "minutes": "m",
	"s": "s", "sec": "s", "second": "s", "seconds": "s",
	"ms": "ms", "milli": "ms", "millis": "ms", "millisec": "ms", "millisecond": "ms", "milliseconds": "ms",
}

// duration reads "1h" or "30min"; ok is false for a unit the plan lacks.
func duration(text string) (string, bool) {
	i := 0
	for i < len(text) && (isDigit(text[i]) || text[i] == '.') {
		i++
	}
	unit, ok := spanUnits[text[i:]]
	if i == 0 || !ok {
		return "", false
	}
	return text[:i] + unit, true
}

// clockUnits are the units a clock timespan is given in, largest first.
var clockUnits = []struct {
	seconds int
	unit    string
}{{86400, "d"}, {3600, "h"}, {60, "m"}, {1, "s"}}

var clockPattern = regexp.MustCompile(`^(?:(\d{1,5})\.)?(\d{1,2}):([0-5]\d)(?::([0-5]\d))?$`)

// clockSpan reads a timespan written as [days.]hours:minutes[:seconds].
func clockSpan(text string) (string, bool) {
	m := clockPattern.FindStringSubmatch(text)
	if m == nil {
		return "", false
	}
	total := 0
	for i, each := range []int{86400, 3600, 60, 1} {
		n, _ := strconv.Atoi(m[i+1]) // an absent part is zero
		total += n * each
	}
	for _, u := range clockUnits {
		if total != 0 && total%u.seconds == 0 {
			return strconv.Itoa(total/u.seconds) + u.unit, true
		}
	}
	return "0s", true
}

func number(span plan.Span, text string) *plan.Lit {
	kind := plan.Int
	if !strings.HasPrefix(text, "0x") && !strings.HasPrefix(text, "0X") && strings.ContainsAny(text, ".eE") {
		kind = plan.Float
	}
	if kind == plan.Int {
		text = plainInteger(text)
	}
	return &plan.Lit{Span: span, Kind: kind, Text: text}
}

// plainInteger writes an integer without zeros in front: Kusto's integers are
// decimal, or hexadecimal with 0x, so they say nothing, and other languages may
// read them otherwise.
func plainInteger(text string) string {
	digits, negative := strings.CutPrefix(text, "-")
	if len(digits) < 2 || digits[0] != '0' || strings.Trim(digits, "0123456789") != "" {
		return text
	}
	switch digits = strings.TrimLeft(digits, "0"); {
	case digits == "":
		return "0"
	case negative:
		return "-" + digits
	}
	return digits
}

func (p *parser) primary() node {
	start := p.pos
	t := p.peek()
	switch t.kind {
	case tString:
		p.pos++
		text := t.text
		if p.peek().kind == tString {
			// Adjacent literals are one string.
			var b strings.Builder
			b.WriteString(text)
			for p.peek().kind == tString {
				b.WriteString(p.next().text)
			}
			text = b.String()
		}
		return value(&plan.Lit{Span: p.since(start), Kind: plan.String, Text: text})
	case tNumber:
		p.pos++
		if _, err := strconv.ParseFloat(t.text, 64); err != nil {
			if _, err := strconv.ParseUint(t.text, 0, 64); err != nil {
				p.fail()
			}
		}
		return value(number(p.since(start), t.text))
	case tSpan:
		p.pos++
		text, ok := duration(t.text)
		if !ok {
			return value(&plan.OpaqueExpr{Span: p.since(start), Lang: plan.KQL, Text: t.text, Reason: plan.NotMapped, What: "timespan"})
		}
		return value(&plan.Lit{Span: p.since(start), Kind: plan.Duration, Text: text})
	case tIdent:
		if p.peekAt(1).text == "(" && p.peekAt(1).kind == tOp {
			return p.call()
		}
		if p.peekAt(1).kind == tRaw {
			return p.rawLiteral()
		}
		p.pos++
		switch t.text {
		case "true", "false":
			return value(&plan.Lit{Span: p.since(start), Kind: plan.Bool, Text: t.text})
		}
		if strings.HasPrefix(t.text, "!") {
			p.fail()
		}
		if t.text == "null" && !p.typedNull(start) {
			p.r.q.Notes = append(p.r.q.Notes, plan.Notef(p.since(start), "assumed-definition", bareNull))
		}
		return value(&plan.Field{Span: p.since(start), Name: t.text})
	case tOp:
		switch t.text {
		case "(":
			inner := p.group()
			if inner.subquery() {
				p.notMapped() // a table where a value stands
			}
			n := inner.expr()
			if !inner.done() {
				inner.fail()
			}
			return n
		case "[":
			if p.peekAt(1).kind == tString && p.peekAt(2).text == "]" {
				name := p.name()
				return value(&plan.Field{Span: p.since(start), Name: name})
			}
			// A list of values: ["a", "b"]. A single quoted name is a column.
			inner := p.group()
			items := inner.list()
			vals := make([]plan.Expr, len(items))
			for i, item := range items {
				vals[i] = item.value()
			}
			return value(&plan.Call{Span: p.since(start), Fn: plan.FnArray, Native: "array", Lang: plan.KQL, Args: vals})
		case "*":
			p.pos++
			return value(&plan.Star{Span: p.since(start)})
		}
	}
	p.fail()
	return node{}
}

// typedNull reports whether the "null" at start is that of T(null).
func (p *parser) typedNull(start int) bool {
	if start < 2 || p.toks[start-1].text != "(" || p.pos >= len(p.toks) || p.toks[p.pos].text != ")" {
		return false
	}
	_, typed := typedLiterals[p.toks[start-2].text]
	return typed
}

// rawLiteral reads datetime(...), time(...) and guid(...).
func (p *parser) rawLiteral() node {
	start := p.pos
	name := p.next().text
	raw := p.next().text
	if n := len(raw); n >= 2 && (raw[0] == '"' || raw[0] == '\'') && raw[n-1] == raw[0] {
		raw = raw[1 : n-1]
	}
	span := p.since(start)
	lit := &plan.Lit{Span: span, Text: raw}
	switch {
	case raw == "null":
		lit.Kind, lit.Text = plan.Null, ""
	case name == "datetime" || name == "date":
		lit.Kind = plan.Time
	case name == "guid":
		lit.Kind = plan.String
	default:
		text, ok := duration(raw)
		if !ok {
			text, ok = clockSpan(raw)
		}
		if !ok {
			return value(&plan.OpaqueExpr{Span: span, Lang: plan.KQL, Text: p.src[span.Start:span.End], Reason: plan.NotMapped, What: "timespan"})
		}
		lit.Kind, lit.Text = plan.Duration, text
	}
	return value(lit)
}
