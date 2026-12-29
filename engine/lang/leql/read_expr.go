package leql

import (
	"errors"
	"regexp"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// The canonical operator names the predicate builder works with. A negated
// spelling (!=, !==, !~, !>, NOT) is the operator plus a three-valued negation.
const (
	opEq       = "eq"
	opKeyEq    = "keyeq"
	opRegex    = "regex"
	opContains = "contains"
	opStarts   = "starts-with"
	opEnds     = "ends-with"
	opIn       = "in"

	wrapNocase = "nocase"
	wrapIP     = "ip"
	wrapLoose  = "loose"

	whatVariable = "variable"
	whatWildcard = "wildcard"
	whatKeyGlob  = "wildcard-field"
	whatFlag     = "regex-flag"
	whatUnit     = "unit-value"
	whatCIDR     = "cidr"

	maxDepth = 200
)

var (
	errSyntax = errors.New("leql: unreadable expression")
	numberRe  = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)
	integerRe = regexp.MustCompile(`^[+-]?[0-9]+$`)
	// padRe finds the zeros before the first digit that counts.
	padRe     = regexp.MustCompile(`^([+-]?)0+([0-9])`)
	negatable = regexp.MustCompile(`^-[^0-9]|^-\d+\.\d+\.\d+\.\d+`)
)

var symbolOps = map[string]struct {
	op      string
	negated bool
}{
	"=": {opEq, false}, "!=": {opEq, true}, "==": {opKeyEq, false}, "!==": {opKeyEq, true},
	"=~": {opRegex, false}, "!~": {opRegex, true},
	"<": {string(plan.Lt), false}, "<=": {string(plan.Le), false}, ">": {string(plan.Gt), false}, ">=": {string(plan.Ge), false},
}

type wordOp struct {
	op string
	ci bool
	// list is "" for a single value, "any" or "all" for a list of substrings.
	list string
}

var wordOps = func() map[string]wordOp {
	out := map[string]wordOp{"in": {op: opIn}, "iin": {op: opIn, ci: true}}
	for _, base := range []string{opContains, opStarts, opEnds} {
		for _, ci := range []string{"", "i"} {
			out[ci+base] = wordOp{op: base, ci: ci != ""}
			out[ci+base+"-any"] = wordOp{op: base, ci: ci != "", list: "any"}
		}
	}
	out["contains-all"] = wordOp{op: opContains, list: "all"}
	out["icontains-all"] = wordOp{op: opContains, ci: true, list: "all"}
	return out
}()

var matchKinds = map[string]plan.MatchKind{opContains: plan.Contains, opStarts: plan.Prefix, opEnds: plan.Suffix}

// value is one right-hand operand as written.
type value struct {
	token   token
	wrapper string
	list    []value
	isList  bool
	span    plan.Span
}

type parser struct {
	text  string
	toks  []token
	pos   int
	depth int
}

func (p *parser) peek(n int) token {
	if p.pos+n < len(p.toks) {
		return p.toks[p.pos+n]
	}
	return token{kind: -1}
}

func (p *parser) next() token {
	t := p.peek(0)
	p.pos++
	return t
}

func (p *parser) expect(punct string) error {
	if !p.next().is(punct) {
		return errSyntax
	}
	return nil
}

func (p *parser) lastEnd() int { return p.toks[p.pos-1].end }

func (p *parser) spanFrom(start int) plan.Span { return plan.Span{Start: start, End: p.lastEnd()} }

// expression parses a whole token slice as one condition.
func expression(text string, toks []token) (plan.Expr, error) {
	p := &parser{text: text, toks: toks}
	truth, err := p.or()
	if err != nil || p.pos != len(p.toks) || len(toks) == 0 {
		return nil, errSyntax
	}
	return plan.Map(anyText(plan.Simplify(truth.T)), itemByPosition), nil
}

// itemByPosition reads a numbered segment of a key as the array item at that
// position: key.0 is the first item of key (Rapid7 components page).
func itemByPosition(e plan.Expr) plan.Expr {
	f, ok := e.(*plan.Field)
	if !ok {
		return e
	}
	parts := strings.Split(f.Name, ".")
	var out plan.Expr
	from := 0
	for i := 1; i < len(parts); i++ {
		if !integerRe.MatchString(parts[i]) || parts[i][0] == '-' || parts[i][0] == '+' {
			continue
		}
		out = underKey(out, f, strings.Join(parts[from:i], "."))
		out = &plan.Index{Span: f.Span, X: out, Key: &plan.Lit{Span: f.Span, Kind: plan.Int, Text: parts[i]}}
		from = i + 1
	}
	if out == nil {
		return f
	}
	if from < len(parts) {
		out = underKey(out, f, strings.Join(parts[from:], "."))
	}
	return out
}

// readKey is what the key of a condition, a grouping, a calculation or a
// selected column names: a field, or an item of one.
func readKey(span plan.Span, name string) plan.Expr {
	return itemByPosition(&plan.Field{Span: span, Name: name})
}

// keyValue is readKey where it is more than the field of that name, or nil.
func keyValue(span plan.Span, name string) plan.Expr {
	if x, ok := readKey(span, name).(*plan.Index); ok {
		return x
	}
	return nil
}

// underKey is the field named name, or the member of that name of an item.
func underKey(of plan.Expr, f *plan.Field, name string) plan.Expr {
	if of == nil {
		return &plan.Field{Span: f.Span, Name: name, Optional: f.Optional}
	}
	if name == "" {
		return of
	}
	return &plan.Index{Span: f.Span, X: of, Key: &plan.Lit{Span: f.Span, Kind: plan.String, Text: name}}
}

func (p *parser) or() (plan.Truth, error) {
	var items []plan.Truth
	for {
		t, err := p.and()
		if err != nil {
			return t, err
		}
		items = append(items, t)
		if !p.peek(0).word("or") {
			break
		}
		p.pos++
	}
	return combine(items, plan.TOr), nil
}

// and reads explicit and implicit conjunctions. Implicit AND binds below AND
// and above OR; both are conjunctions, so they flatten into one list.
func (p *parser) and() (plan.Truth, error) {
	var items []plan.Truth
	for {
		t, err := p.unary()
		if err != nil {
			return t, err
		}
		items = append(items, t)
		n := p.peek(0)
		if n.word("and") {
			p.pos++
			continue
		}
		if p.pos >= len(p.toks) || n.word("or") || n.is(")") {
			break
		}
		// Adjacent operands need white space or a bracket between them.
		if !n.space && !n.is("(") && !p.toks[p.pos-1].is(")") {
			return t, errSyntax
		}
	}
	return combine(items, plan.TAnd), nil
}

// anyText rewrites "no key, or a text that is not empty" as what it says:
// every value but the empty text.
func anyText(e plan.Expr) plan.Expr {
	switch x := e.(type) {
	case *plan.And:
		for i := range x.Items {
			x.Items[i] = anyText(x.Items[i])
		}
		x.Items = joinHalves(x.Items, true)
		if len(x.Items) == 1 {
			return x.Items[0]
		}
	case *plan.Not:
		x.X = anyText(x.X)
	case *plan.Or:
		for i := range x.Items {
			x.Items[i] = anyText(x.Items[i])
		}
		x.Items = joinHalves(x.Items, false)
		items := make([]plan.Expr, 0, len(x.Items))
		for i := 0; i < len(x.Items); i++ {
			if i+1 < len(x.Items) {
				if test, ok := nonEmpty(x.Items[i], x.Items[i+1]); ok {
					items = append(items, test)
					i++
					continue
				}
			}
			items = append(items, x.Items[i])
		}
		if len(items) == 1 {
			return items[0]
		}
		x.Items = items
	}
	return e
}

// joinHalves reads "in one of the two halves of the address space" as the
// block with no bits, and "in neither" (negated) as outside it.
func joinHalves(items []plan.Expr, negated bool) []plan.Expr {
	half := func(e plan.Expr) *plan.Match {
		if negated {
			not, ok := e.(*plan.Not)
			if !ok || !not.Strict {
				return nil
			}
			e = not.X
		}
		m, ok := e.(*plan.Match)
		if !ok || m.Kind != plan.CIDR {
			return nil
		}
		return m
	}
	out := make([]plan.Expr, 0, len(items))
	for i := 0; i < len(items); i++ {
		if i+1 < len(items) {
			a, b := half(items[i]), half(items[i+1])
			if a != nil && b != nil && plan.DumpExpr(a.X) == plan.DumpExpr(b.X) && cidrText(a) == halves[0] && cidrText(b) == halves[1] {
				whole, pattern := *a, *a.Pattern.(*plan.Lit)
				pattern.Text = "0.0.0.0/0"
				whole.Pattern = &pattern
				var test plan.Expr = &whole
				if negated {
					test = &plan.Not{Span: a.Span, X: test, Strict: true}
				}
				out = append(out, test)
				i++
				continue
			}
		}
		out = append(out, items[i])
	}
	return out
}

func cidrText(m *plan.Match) string {
	if lit, ok := m.Pattern.(*plan.Lit); ok {
		return lit.Text
	}
	return ""
}

// nonEmpty reads the two tests "no key" and "a text that is not empty".
func nonEmpty(missing, text plan.Expr) (plan.Expr, bool) {
	null, a := missing.(*plan.IsNull)
	not, b := text.(*plan.Not)
	if !a || !b {
		return nil, false
	}
	empty, ok := not.X.(*plan.IsEmpty)
	if !ok {
		return nil, false
	}
	f, ok := null.X.(*plan.Field)
	if !ok || plan.DumpExpr(f) != plan.DumpExpr(empty.X) {
		return nil, false
	}
	return &plan.Not{Span: not.Span, X: &plan.Cmp{Span: not.Span, Op: plan.Eq, L: empty.X, R: &plan.Lit{Span: not.Span, Kind: plan.String}}}, true
}

func combine(items []plan.Truth, join func(...plan.Truth) plan.Truth) plan.Truth {
	if len(items) == 1 {
		return items[0]
	}
	return join(items...)
}

func (p *parser) unary() (plan.Truth, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxDepth {
		return plan.Truth{}, errSyntax
	}
	t := p.peek(0)
	start := t.start
	switch {
	case t.word("not"):
		p.pos++
	case t.kind == tWord && t.text == "-":
		p.pos++
	case t.kind == tWord && negatable.MatchString(t.text):
		// A leading hyphen negates; the rest is read again as the operand.
		// The token is restored: the same tokens can be parsed again.
		at, whole := p.pos, t
		t.text, t.start = t.text[1:], t.start+1
		p.toks[at] = t
		defer func() { p.toks[at] = whole }()
	default:
		return p.primary()
	}
	inner, err := p.unary()
	if err != nil {
		return inner, err
	}
	// Negating kept text would need its rule for missing values, which the
	// text does not give: keep the whole negation.
	if kept := firstOpaque(inner.T); kept != nil {
		return p.opaque(p.spanFrom(start), kept.Reason, kept.What), nil
	}
	return plan.TNot(inner), nil
}

func firstOpaque(e plan.Expr) (found *plan.OpaqueExpr) {
	plan.Walk(e, func(x plan.Expr) {
		if o, ok := x.(*plan.OpaqueExpr); ok && found == nil {
			found = o
		}
	})
	return found
}

func (p *parser) opaque(span plan.Span, reason plan.Reason, what string) plan.Truth {
	return plan.Known(&plan.OpaqueExpr{Span: span, Lang: plan.LEQL, Text: p.text[span.Start:span.End], Reason: reason, What: what})
}

func (p *parser) primary() (plan.Truth, error) {
	t := p.peek(0)
	if t.is("(") || t.word("where") && p.peek(1).is("(") {
		if !t.is("(") {
			p.pos++
		}
		p.pos++
		inner, err := p.or()
		if err != nil {
			return inner, err
		}
		return inner, p.expect(")")
	}
	if t.word("and") || t.word("or") {
		return plan.Truth{}, errSyntax
	}
	if t.word("all") && p.peek(1).is("(") {
		return p.condition(true)
	}
	switch t.kind {
	case tRegex:
		p.pos++
		return p.regex(&plan.AnyField{Span: plan.Span{Start: t.start, End: t.end}}, t, false, plan.Span{Start: t.start, End: t.end}), nil
	case tVar:
		p.pos++
		return p.opaque(plan.Span{Start: t.start, End: t.end}, plan.External, whatVariable), nil
	case tExists:
		p.pos++
		span := plan.Span{Start: t.start, End: t.end}
		if strings.Contains(t.text, "*") {
			return p.opaque(span, plan.NotMapped, whatKeyGlob), nil
		}
		field := &plan.Field{Span: span, Name: t.text}
		return plan.Known(&plan.Not{Span: span, X: &plan.IsNull{Span: span, X: field}}), nil
	case tWord, tString, tTriple:
		if next := p.peek(1); next.is(",") || p.operatorAt(1) {
			return p.condition(false)
		} else if t.kind == tWord && next.kind == tRegex && !next.space {
			// key/pattern/
			p.pos += 2
			span := plan.Span{Start: t.start, End: next.end}
			return p.regex(&plan.Field{Span: plan.Span{Start: t.start, End: t.end}, Name: t.text}, next, false, span), nil
		}
		p.pos++
		span := plan.Span{Start: t.start, End: t.end}
		if t.kind == tWord && strings.Contains(t.text, "*") {
			return p.opaque(span, plan.NotMapped, whatWildcard), nil
		}
		return plan.Known(&plan.Match{Span: span, Kind: plan.Term, X: &plan.AnyField{Span: span}, Pattern: &plan.Lit{Span: span, Kind: plan.String, Text: t.text}}), nil
	}
	return plan.Truth{}, errSyntax
}

// operatorAt reports whether a comparison operator starts n tokens ahead.
func (p *parser) operatorAt(n int) bool {
	t := p.peek(n)
	if t.word("not") {
		t = p.peek(n + 1)
	}
	if t.kind == tWord {
		_, ok := wordOps[strings.ToLower(t.text)]
		return ok
	}
	return t.kind == tOp
}

func (p *parser) operator() (op wordOp, negated bool, err error) {
	t := p.next()
	if t.word("not") {
		negated, t = true, p.next()
	}
	switch {
	case t.kind == tWord:
		found, ok := wordOps[strings.ToLower(t.text)]
		if !ok {
			return op, false, errSyntax
		}
		return found, negated, nil
	case t.kind == tOp && t.text == "!": // !> !>= !< !<=
		n := p.next()
		found, ok := symbolOps[n.text]
		if !ok || n.kind != tOp || n.space || n.text[0] != '<' && n.text[0] != '>' {
			return op, false, errSyntax
		}
		return wordOp{op: found.op}, !negated, nil
	case t.kind == tOp:
		found, ok := symbolOps[t.text]
		if !ok {
			return op, false, errSyntax
		}
		return wordOp{op: found.op}, negated != found.negated, nil
	}
	return op, false, errSyntax
}

func (p *parser) value(inList bool) (value, error) {
	t := p.next()
	v := value{token: t, span: plan.Span{Start: t.start, End: t.end}}
	switch {
	case t.is("[") && !inList:
		v.isList = true
		for {
			item, err := p.value(true)
			if err != nil {
				return v, err
			}
			v.list = append(v.list, item)
			if n := p.next(); n.is("]") {
				break
			} else if !n.is(",") {
				return v, errSyntax
			}
		}
	case p.peek(0).is("(") && (t.word(wrapNocase) || t.word(wrapIP) || t.word(wrapLoose)):
		p.pos++
		inner, err := p.value(true)
		if err != nil || inner.wrapper != "" {
			return v, errSyntax
		}
		if err := p.expect(")"); err != nil {
			return v, err
		}
		v.token, v.wrapper = inner.token, strings.ToLower(t.text)
	case t.kind != tWord && t.kind != tString && t.kind != tTriple && t.kind != tRegex && t.kind != tVar:
		return v, errSyntax
	}
	v.span.End = p.lastEnd()
	return v, nil
}

// condition reads keys, an operator and a value. Comma keys are alternatives;
// ALL(keys) requires each of them.
func (p *parser) condition(all bool) (plan.Truth, error) {
	start := p.peek(0).start
	if all {
		p.pos += 2
	}
	var keys []token
	for {
		t := p.next()
		if t.kind != tWord && t.kind != tString {
			return plan.Truth{}, errSyntax
		}
		keys = append(keys, t)
		if !p.peek(0).is(",") {
			break
		}
		p.pos++
	}
	if all {
		if err := p.expect(")"); err != nil {
			return plan.Truth{}, err
		}
	}
	op, negated, err := p.operator()
	if err != nil {
		return plan.Truth{}, err
	}
	val, err := p.value(false)
	if err != nil {
		return plan.Truth{}, err
	}
	needsList := op.op == opIn || op.list != ""
	// != also takes a list.
	if val.isList != needsList && !(val.isList && op.op == opEq && negated) {
		return plan.Truth{}, errSyntax
	}
	span := p.spanFrom(start)
	items := make([]plan.Truth, 0, len(keys))
	for _, key := range keys {
		if key.kind == tWord && strings.Contains(key.text, "*") {
			return p.opaque(span, plan.NotMapped, whatKeyGlob), nil
		}
		field := &plan.Field{Span: plan.Span{Start: key.start, End: key.end}, Name: key.text}
		truth, reason, what := p.predicate(field, op, val, span)
		if what != "" {
			return p.opaque(span, reason, what), nil
		}
		if negated {
			truth = plan.TNot(truth)
		}
		items = append(items, truth)
	}
	if all {
		return combine(items, plan.TAnd), nil
	}
	return combine(items, plan.TOr), nil
}

// kept says why a single value cannot be read, or "" when it can.
func kept(v value) (plan.Reason, string) {
	switch {
	case v.token.kind == tVar:
		return plan.External, whatVariable
	case v.wrapper == wrapLoose:
		return plan.NotMapped, wrapLoose
	case v.token.kind == tWord && strings.Contains(v.token.text, "*"):
		return plan.NotMapped, whatWildcard
	case v.token.kind == tRegex && strings.Contains(v.token.flags, "x"):
		return plan.NotMapped, whatFlag
	}
	return "", ""
}

func literal(v value) *plan.Lit {
	lit := &plan.Lit{Span: v.span, Kind: plan.String, Text: v.token.text}
	// A value written with a leading zero (a service or event code) is text,
	// so that no writer drops the zero. Rapid7 names the number formats and
	// says "Otherwise, the value will be treated as a string"; it says nothing
	// about leading zeros.
	if v.token.kind == tWord && numberRe.MatchString(v.token.text) && !padRe.MatchString(v.token.text) {
		lit.Kind = plan.Float
		if integerRe.MatchString(v.token.text) {
			lit.Kind = plan.Int
		}
	}
	return lit
}

// numeric is a value where only a number is compared: without the zeros
// before it, which change nothing there.
func numeric(v value) value {
	if v.token.kind == tWord && numberRe.MatchString(v.token.text) {
		v.token.text = padRe.ReplaceAllString(v.token.text, "$1$2")
	}
	return v
}

// predicate builds the positive test of one key. A test on a key is unknown
// when the entry lacks it (the first tier's scalar rule), so it is Strict.
func (p *parser) predicate(field *plan.Field, op wordOp, v value, span plan.Span) (plan.Truth, plan.Reason, string) {
	fail := func(reason plan.Reason, what string) (plan.Truth, plan.Reason, string) {
		return plan.Truth{}, reason, what
	}
	if v.isList {
		var items []plan.Truth
		var lits []plan.Expr
		for _, item := range v.list {
			if reason, what := kept(item); what != "" {
				return fail(reason, what)
			}
			if op.list != "" {
				if item.wrapper == wrapIP || item.token.kind == tRegex {
					return fail(plan.NotMapped, "list-item")
				}
				truth, reason, what := p.predicate(field, wordOp{op: op.op, ci: op.ci}, item, span)
				if what != "" {
					return fail(reason, what)
				}
				items = append(items, truth)
				continue
			}
			single := wordOp{op: opEq, ci: op.ci}
			truth, reason, what := p.predicate(field, single, item, span)
			if what != "" {
				return fail(reason, what)
			}
			items = append(items, truth)
			if item.token.kind != tRegex && item.wrapper == "" {
				lits = append(lits, literal(item))
			}
		}
		switch {
		case op.list == "all":
			return combine(items, plan.TAnd), "", ""
		case op.list == "" && len(lits) == len(v.list):
			return plan.Strict(&plan.In{Span: span, X: field, Items: lits, CI: op.ci}), "", ""
		}
		return combine(items, plan.TOr), "", ""
	}
	if reason, what := kept(v); what != "" {
		return fail(reason, what)
	}
	ci := op.ci || v.wrapper == wrapNocase
	switch op.op {
	case opEq, opRegex:
		switch {
		case v.wrapper == wrapIP:
			if op.op != opEq || !strings.Contains(v.token.text, "/") {
				return fail(plan.NotMapped, wrapIP)
			}
			return plan.Strict(&plan.Match{Span: span, Kind: plan.CIDR, X: field, Pattern: &plan.Lit{Span: v.span, Kind: plan.String, Text: v.token.text}}), "", ""
		case v.token.kind == tRegex:
			return p.regex(field, v.token, v.wrapper == wrapNocase, span), "", ""
		case op.op == opRegex:
			return p.regex(field, token{text: v.token.text, start: v.span.Start, end: v.span.End}, ci, span), "", ""
		case v.wrapper == "" && v.token.kind == tWord && strings.Contains(v.token.text, "/"):
			return fail(plan.NotMapped, whatCIDR)
		}
		return plan.Strict(&plan.Cmp{Span: span, Op: plan.Eq, L: field, R: literal(v), CI: ci}), "", ""
	case opKeyEq:
		if v.wrapper != "" || v.token.kind != tWord && v.token.kind != tString {
			return fail(plan.NotMapped, "key-comparison")
		}
		return plan.Strict(&plan.Cmp{Span: span, Op: plan.Eq, L: field, R: &plan.Field{Span: v.span, Name: v.token.text}}), "", ""
	case opContains, opStarts, opEnds:
		if v.wrapper == wrapIP || v.token.kind == tRegex {
			return fail(plan.NotMapped, op.op)
		}
		return plan.Strict(&plan.Match{Span: span, Kind: matchKinds[op.op], X: field, Pattern: &plan.Lit{Span: v.span, Kind: plan.String, Text: v.token.text}, CI: ci}), "", ""
	case opIn:
		return fail(plan.Unreadable, opIn)
	}
	// Ordering.
	if v.wrapper != "" {
		return fail(plan.NotMapped, v.wrapper)
	}
	if v.token.kind == tRegex {
		return fail(plan.NotMapped, opRegex)
	}
	v = numeric(v)
	var right plan.Expr = literal(v)
	if lit := right.(*plan.Lit); v.token.kind == tWord && lit.Kind == plan.String {
		// A bare word is another key; a digit-led one (10MB) could be either.
		if strings.IndexByte("+-0123456789", v.token.text[0]) >= 0 {
			return fail(plan.NotMapped, whatUnit)
		}
		right = &plan.Field{Span: v.span, Name: v.token.text}
	}
	return plan.Strict(&plan.Cmp{Span: span, Op: plan.CmpOp(op.op), L: field, R: right}), "", ""
}

// regex builds a regular-expression test. A test of the whole entry is never
// unknown.
func (p *parser) regex(x plan.Expr, t token, ci bool, span plan.Span) plan.Truth {
	if strings.Contains(t.flags, "x") {
		return p.opaque(span, plan.NotMapped, whatFlag)
	}
	pattern := t.text
	if inline := strings.ReplaceAll(t.flags, "i", ""); inline != "" {
		pattern = "(?" + inline + ")" + pattern
	}
	m := &plan.Match{
		Span: span, Kind: plan.Regex, X: x, Flavor: plan.LEQL, CI: ci || strings.Contains(t.flags, "i"),
		Pattern: &plan.Lit{Span: plan.Span{Start: t.start, End: t.end}, Kind: plan.String, Text: pattern},
	}
	if length := lengthOf(m); length != nil {
		return plan.Strict(length)
	}
	if _, whole := x.(*plan.AnyField); whole {
		// /text/i of the whole entry only asks whether the text is in it.
		if text, ok := literalText(pattern); ok && m.CI {
			m.Kind, m.Flavor, m.Pattern.(*plan.Lit).Text = plan.Contains, "", text
		}
		return plan.Known(m)
	}
	return plan.Strict(m)
}

var escaped = regexp.MustCompile(`\\([^\p{L}\p{N}])`)

// literalText returns the text a pattern matches, when it matches that text
// and nothing else in the spelling the writer gives it.
func literalText(pattern string) (string, bool) {
	text := escaped.ReplaceAllString(pattern, "$1")
	return text, text != "" && slashed(literalRegex(text)) == "/"+pattern+"/"
}
