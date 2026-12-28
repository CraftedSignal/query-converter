package spl

import (
	"errors"
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

var (
	errSyntax  = errors.New("syntax")
	errForeign = errors.New("foreign comment")
)

type nodeKind int

const (
	nLeaf nodeKind = iota
	nAnd
	nOr
	nNot
	nMacro
	nAll // matches every event: *
)

// searchNode is a search expression with what the data-source split needs.
type searchNode struct {
	kind       nodeKind
	start, end int
	kids       []*searchNode
	expr       plan.Expr
	field      string // leaf: field of a = or IN test
	value      string // leaf: the value as written, without quotes
	macro      string
	// modifier is set on a time modifier: what it is kept as where no page
	// says what it means.
	modifier plan.Expr
}

// timed reports a time modifier in the expression.
func (n *searchNode) timed() bool {
	return n.modifier != nil || slices.ContainsFunc(n.kids, (*searchNode).timed)
}

// keepModifiers carries the time modifiers whose meaning no page gives: under
// NOT, and under an OR of which not every side has a time range. The page on
// time modifiers joins two time ranges with OR and says "This search
// specifies two time ranges".
func (n *searchNode) keepModifiers(unshown bool) {
	if n.modifier != nil && unshown {
		n.expr = n.modifier
	}
	switch n.kind {
	case nNot:
		unshown = true
	case nOr:
		unshown = unshown || n.timed() && slices.ContainsFunc(n.kids, func(kid *searchNode) bool { return !kid.timed() })
	}
	for _, kid := range n.kids {
		kid.keepModifiers(unshown)
	}
}

// tested reports time ranges under an OR of which a side has another test too.
// The page joins two ranges that stand alone.
func (n *searchNode) tested() bool {
	if n.kind == nOr && !slices.ContainsFunc(n.kids, func(kid *searchNode) bool { return !kid.timed() }) && slices.ContainsFunc(n.kids, (*searchNode).untimed) {
		return true
	}
	return slices.ContainsFunc(n.kids, (*searchNode).tested)
}

// untimed reports a test that is no time modifier.
func (n *searchNode) untimed() bool {
	if len(n.kids) == 0 {
		return n.modifier == nil
	}
	return slices.ContainsFunc(n.kids, (*searchNode).untimed)
}

func (n *searchNode) span() plan.Span { return plan.Span{Start: n.start, End: n.end} }

type searchParser struct {
	r     *reader
	toks  []token
	i     int
	depth int
}

func (p *searchParser) peek(ahead int) token {
	if p.i+ahead < len(p.toks) {
		return p.toks[p.i+ahead]
	}
	return token{}
}

func (p *searchParser) next() token {
	t := p.peek(0)
	p.i++
	return t
}

// parseSearch reads the whole token list as one search expression.
func (r *reader) parseSearch(toks []token) (*searchNode, error) {
	p := &searchParser{r: r, toks: toks}
	n, err := p.and()
	if err == nil && p.i < len(p.toks) {
		err = errSyntax
	}
	if err == nil {
		n.keepModifiers(false)
		r.tellApart(n)
		if n.tested() {
			r.assume(n.span(), "Each side of this OR has a time range and another test; it is read as that of its own side, which no page states.")
		}
	}
	return n, err
}

// tellApart keeps the placeholders of subsearches that are alike but for them:
// tests that read alike are taken as one, and these read different data.
func (r *reader) tellApart(n *searchNode) {
	alike := map[string][]*plan.InQuery{}
	var collect func(n *searchNode)
	collect = func(n *searchNode) {
		if x, ok := n.expr.(*plan.InQuery); ok && x.Sub != nil && x.Sub.Source != nil && x.Sub.Source.Kind == plan.SourceNone {
			text := plan.DumpExpr(x)
			alike[text] = append(alike[text], x)
		}
		for _, kid := range n.kids {
			collect(kid)
		}
	}
	collect(n)
	for _, tests := range alike {
		names := make([]string, len(tests))
		for i, x := range tests {
			names[i] = numberedPlaceholder(r.masked, x.Sub)
		}
		if slices.Contains(names, "") || len(slices.Compact(slices.Sorted(slices.Values(names)))) == 1 {
			continue
		}
		for i, x := range tests {
			from := *x.Sub.Source
			from.Kind, from.Origin = plan.SourceNamed, &plan.Opaque{Span: from.Span, Lang: plan.SPL, Text: names[i], Reason: plan.DataSource}
			x.Sub.Source = &from
		}
	}
}

// and: in a search, AND (written or implied) binds weaker than OR.
func (p *searchParser) and() (*searchNode, error) {
	var items []*searchNode
	for {
		t := p.peek(0)
		if t.kind == tEOF || t.op(")") {
			break
		}
		if t.op(",") {
			p.i++
			continue
		}
		if t.is(tWord, "AND") {
			if len(items) == 0 {
				return nil, errSyntax
			}
			p.i++
		}
		n, err := p.or()
		if err != nil {
			return nil, err
		}
		items = append(items, n)
	}
	if len(items) == 0 {
		return nil, errSyntax
	}
	if len(items) == 1 {
		return items[0], nil
	}
	return &searchNode{kind: nAnd, start: items[0].start, end: items[len(items)-1].end, kids: items}, nil
}

func (p *searchParser) or() (*searchNode, error) {
	first, err := p.unary()
	if err != nil {
		return nil, err
	}
	items := []*searchNode{first}
	for p.peek(0).is(tWord, "OR") {
		p.i++
		n, err := p.unary()
		if err != nil {
			return nil, err
		}
		items = append(items, n)
	}
	if len(items) == 1 {
		return first, nil
	}
	return &searchNode{kind: nOr, start: first.start, end: items[len(items)-1].end, kids: items}, nil
}

func (p *searchParser) unary() (*searchNode, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxDepth {
		return nil, errSyntax
	}
	t := p.peek(0)
	if t.is(tWord, "NOT") {
		p.i++
		x, err := p.unary()
		if err != nil {
			return nil, err
		}
		return &searchNode{kind: nNot, start: t.start, end: x.end, kids: []*searchNode{x}}, nil
	}
	return p.primary()
}

func leaf(start, end int, expr plan.Expr) *searchNode {
	return &searchNode{kind: nLeaf, start: start, end: end, expr: expr}
}

func (p *searchParser) primary() (*searchNode, error) {
	t := p.next()
	switch {
	case t.op("("):
		n, err := p.and()
		if err != nil {
			return nil, err
		}
		c := p.next()
		if !c.op(")") {
			return nil, errSyntax
		}
		wrapped := *n
		wrapped.start, wrapped.end = t.start, c.end
		return &wrapped, nil
	case t.kind == tSub:
		return leaf(t.start, t.end, p.r.subsearch(t)), nil
	case t.kind == tMacro:
		name := macroName(t.inner())
		return &searchNode{kind: nMacro, start: t.start, end: t.end, macro: name, expr: macroExpr(t, name)}, nil
	case t.kind == tString || t.kind == tWord:
	default:
		return nil, errSyntax
	}
	if t.kind == tWord {
		if t.text == "OR" || t.text == "AND" {
			return nil, errSyntax
		}
		// Such a mark inside a line cannot be told from the search terms.
		if strings.HasPrefix(t.text, "#") || strings.HasPrefix(t.text, "//") || strings.HasPrefix(t.text, "/*") {
			return nil, errForeign
		}
	}
	span := plan.Span{Start: t.start, End: t.end}
	next := p.peek(0)
	switch {
	case next.kind == tOp && isComparison(next.text):
		p.i++
		return p.comparison(t, next.text)
	case next.is(tWord, "IN") && p.peek(1).op("("):
		p.i++
		return p.list(t)
	case t.kind == tWord && (t.text == "TERM" || t.text == "CASE") && next.op("(") && next.start == t.end:
		p.i++
		v := p.next()
		c := p.next()
		if (v.kind != tWord && v.kind != tString) || !c.op(")") {
			return nil, errSyntax
		}
		span.End = c.end
		e := termTest(unquote(v), p.r.text[t.start:c.end], span)
		if m, ok := e.(*plan.Match); ok && t.text == "CASE" {
			m.CI = false
		}
		return leaf(t.start, c.end, e), nil
	}
	if t.kind == tWord {
		if field, value, ok := strings.Cut(t.text, "::"); ok && field != "" && value != "" {
			n := leaf(t.start, t.end, valueTest(&plan.Field{Span: span, Name: field}, value, false, span, span))
			return n, nil
		}
	}
	e := termTest(unquote(t), t.text, span)
	if e == nil {
		return &searchNode{kind: nAll, start: t.start, end: t.end}, nil
	}
	if m, ok := e.(*plan.Match); ok && m.Kind == plan.Glob {
		if _, any := m.X.(*plan.AnyField); any {
			p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "term-match", "SPL matches a term of the event text; the glob matches the whole text."))
		}
	}
	return leaf(t.start, t.end, e), nil
}

// unquote returns the raw value of a word or string: escapes stay, so that
// pattern can tell a literal asterisk from a wildcard.
func unquote(t token) string {
	if t.kind == tString {
		return t.inner()
	}
	return t.text
}

// value reads the operand of a comparison, also CASE() and TERM().
func (p *searchParser) value() (v token, exact bool, end int, err error) {
	v = p.next()
	if v.kind == tWord && (v.text == "CASE" || v.text == "TERM") && p.peek(0).op("(") && p.peek(0).start == v.end {
		p.i++
		exact = v.text == "CASE"
		v = p.next()
		c := p.next()
		if (v.kind != tWord && v.kind != tString) || !c.op(")") {
			return v, false, 0, errSyntax
		}
		return v, exact, c.end, nil
	}
	if v.kind != tWord && v.kind != tString {
		return v, false, 0, errSyntax
	}
	return v, false, v.end, nil
}

var orderOps = map[string]plan.CmpOp{"<": plan.Lt, "<=": plan.Le, ">": plan.Gt, ">=": plan.Ge}

func (p *searchParser) comparison(f token, op string) (*searchNode, error) {
	if p.peek(0).kind == tMacro {
		m := p.next()
		span := plan.Span{Start: f.start, End: m.end}
		return leaf(f.start, m.end, &plan.OpaqueExpr{Span: span, Lang: plan.SPL, Text: p.r.text[f.start:m.end], Reason: plan.External, What: "macro:" + macroName(m.inner())}), nil
	}
	if p.peek(0).kind == tSub {
		s := p.next()
		span := plan.Span{Start: f.start, End: s.end}
		return leaf(f.start, s.end, &plan.OpaqueExpr{Span: span, Lang: plan.SPL, Text: p.r.text[f.start:s.end], Reason: plan.NotMapped, What: "subsearch"}), nil
	}
	v, exact, end, err := p.value()
	if err != nil {
		return nil, err
	}
	span := plan.Span{Start: f.start, End: end}
	at := plan.Span{Start: v.start, End: v.end}
	name := f.name()
	kept := func(what string) *searchNode {
		return leaf(f.start, end, &plan.OpaqueExpr{Span: span, Lang: plan.SPL, Text: p.r.text[f.start:end], Reason: plan.NotMapped, What: what})
	}
	switch name {
	case "earliest", "latest", "starttime", "endtime", "_index_earliest", "_index_latest",
		"daysago", "hoursago", "minutesago", "startdaysago", "enddaysago":
		cmp := plan.Ge
		switch name {
		case "latest", "endtime":
			cmp = plan.Lt
		case "earliest", "starttime":
		default:
			return kept("time-modifier"), nil
		}
		raw := unquote(v)
		if raw == "now" && p.peek(0).op("(") && p.peek(1).op(")") {
			end = p.peek(1).end
			span.End, at.End = end, end
			p.i += 2
		}
		value, ok := timeValue(raw, at)
		// The pages also write latest< and earliest>=, which say what = says.
		if !ok || op != "=" && !(cmp == plan.Ge && op == ">=") && !(cmp == plan.Lt && op == "<") {
			return kept("time-modifier"), nil
		}
		n := leaf(f.start, end, &plan.Cmp{Span: span, Op: cmp, L: &plan.EventTime{Span: plan.Span{Start: f.start, End: f.end}}, R: value})
		n.modifier = kept("time-modifier").expr
		return n, nil
	}
	field := &plan.Field{Span: plan.Span{Start: f.start, End: f.end}, Name: name}
	raw, quoted := unquote(v), v.kind == tString
	if order, ok := orderOps[op]; ok {
		toks := pattern(raw)
		kind, text := shape(toks)
		if kind != "" {
			return kept("wildcard-order"), nil
		}
		l := literal(text, quoted, at)
		return leaf(f.start, end, &plan.Cmp{Span: span, Op: order, L: field, R: l, CI: false}), nil
	}
	e := valueTest(field, raw, quoted, at, span)
	if exact {
		switch x := e.(type) {
		case *plan.Cmp:
			x.CI = false
		case *plan.Match:
			x.CI = false
		}
	}
	if op == "!=" {
		return leaf(f.start, end, &plan.Not{Span: span, X: e, Strict: true}), nil
	}
	n := leaf(f.start, end, e)
	n.field, n.value = name, raw
	return n, nil
}

// list reads field IN (a, b, ...).
func (p *searchParser) list(f token) (*searchNode, error) {
	p.i++ // (
	var values []token
	for {
		t := p.next()
		switch {
		case t.op(")"):
			span := plan.Span{Start: f.start, End: t.end}
			field := &plan.Field{Span: plan.Span{Start: f.start, End: f.end}, Name: f.name()}
			n := leaf(f.start, t.end, listTest(field, values, span))
			n.field = f.name()
			return n, nil
		case t.op(","):
		case t.kind == tWord || t.kind == tString:
			values = append(values, t)
		case t.kind == tMacro:
			span := plan.Span{Start: f.start, End: t.end}
			for c := p.next(); !c.op(")"); c = p.next() {
				if c.kind == tEOF {
					return nil, errSyntax
				}
				span.End = c.end
			}
			span.End = p.toks[p.i-1].end
			return leaf(span.Start, span.End, &plan.OpaqueExpr{Span: span, Lang: plan.SPL, Text: p.r.text[span.Start:span.End], Reason: plan.External, What: "macro:" + macroName(t.inner())}), nil
		default:
			return nil, errSyntax
		}
	}
}

// listTest is In for plain values and an Or of the tests when a value holds a
// wildcard or names a network.
func listTest(field plan.Expr, values []token, span plan.Span) plan.Expr {
	var tests []plan.Expr
	var lits []plan.Expr
	plain, ci := true, false
	for _, v := range values {
		at := plan.Span{Start: v.start, End: v.end}
		test := valueTest(field, unquote(v), v.kind == tString, at, at)
		tests = append(tests, test)
		if c, ok := test.(*plan.Cmp); ok {
			lits = append(lits, c.R)
			ci = ci || c.CI
		} else {
			plain = false
		}
	}
	switch {
	case len(tests) == 0:
		return &plan.Lit{Span: span, Kind: plan.Bool, Text: "false"}
	case plain:
		return &plan.In{Span: span, X: field, Items: lits, CI: ci}
	case len(tests) == 1:
		return tests[0]
	}
	return &plan.Or{Span: span, Items: tests}
}

// expr turns a node into its condition. nil means every event.
func (n *searchNode) condition() plan.Expr {
	switch n.kind {
	case nAll:
		return nil
	case nAnd:
		var items []plan.Expr
		for _, k := range n.kids {
			if e := k.condition(); e != nil {
				items = append(items, e)
			}
		}
		out := plan.AndOf(items...)
		if a, ok := out.(*plan.And); ok {
			a.Span = n.span()
		}
		return out
	case nOr:
		var items []plan.Expr
		for _, k := range n.kids {
			e := k.condition()
			if e == nil {
				e = &plan.Lit{Span: k.span(), Kind: plan.Bool, Text: "true"}
			}
			items = append(items, e)
		}
		out := plan.OrOf(items...)
		if o, ok := out.(*plan.Or); ok {
			o.Span = n.span()
		}
		return out
	case nNot:
		e := n.kids[0].condition()
		if e == nil {
			return &plan.Lit{Span: n.span(), Kind: plan.Bool, Text: "false"}
		}
		out := plan.NotOf(e)
		if not, ok := out.(*plan.Not); ok && not.Span.Empty() {
			not.Span = n.span()
		}
		return out
	}
	return n.expr
}

var selectorFields = map[string]bool{"index": true, "sourcetype": true, "source": true, "host": true, "eventtype": true, "tag": true}

// selector reports whether n only selects data: positive tests of the fields
// that say where events come from.
func (n *searchNode) selector() bool {
	switch n.kind {
	case nLeaf:
		return selectorFields[n.field]
	case nAnd, nOr:
		for _, k := range n.kids {
			if !k.selector() {
				return false
			}
		}
		return true
	}
	return false
}

func (n *searchNode) placeholder() bool {
	return n.kind == nLeaf && n.field == "index" && placeholderIndex(n.value)
}

func placeholderIndex(v string) bool {
	rest, ok := strings.CutPrefix(v, "YOUR_INDEX")
	if !ok {
		return false
	}
	return rest == "" || strings.HasPrefix(rest, "_") && intText.MatchString(rest[1:])
}

// sourceMacro reports whether n is a macro that can stand for the data source.
func (n *searchNode) sourceMacro() bool {
	switch n.kind {
	case nMacro:
		return !strings.HasSuffix(n.macro, "_filter") && !summariesMacro(n.macro)
	case nOr:
		for _, k := range n.kids {
			if !k.sourceMacro() {
				return false
			}
		}
		return true
	}
	return false
}

func conjuncts(n *searchNode, out []*searchNode) []*searchNode {
	if n.kind != nAnd {
		return append(out, n)
	}
	for _, k := range n.kids {
		out = conjuncts(k, out)
	}
	return out
}

// leading splits the first search of a pipeline into the data source and the
// filter. span is the whole command.
func (r *reader) leading(n *searchNode, span plan.Span) (*plan.Source, *plan.Filter) {
	items := conjuncts(n, nil)
	src := &plan.Source{Kind: plan.SourceNone}
	var picked []int // positions of the items the source takes
	var rest []plan.Expr
	macro := items[0].sourceMacro()
	var selectors []*searchNode
	others := 0
	for i, it := range items {
		switch {
		case it.placeholder(): // nothing stated
			picked = append(picked, i)
			selectors = append(selectors, it)
		case macro && i == 0, it.selector():
			picked = append(picked, i)
			selectors = append(selectors, it)
		case it.kind == nAll:
		default:
			others++
			if e := it.condition(); e != nil {
				rest = append(rest, e)
			}
		}
	}
	var texts []string
	for _, s := range selectors {
		if !s.placeholder() {
			texts = append(texts, r.text[s.start:s.end])
		}
	}
	origin := func() *plan.Opaque {
		return &plan.Opaque{Lang: plan.SPL, Text: strings.Join(texts, " "), Reason: plan.DataSource}
	}
	switch {
	case macro:
		src.Kind, src.Origin = plan.SourceOpaque, origin()
		if items[0].kind == nMacro {
			src.Origin.What = "macro:" + items[0].macro
		}
	case len(texts) > 0:
		src.Kind, src.Origin = plan.SourceNamed, origin()
	}
	var filter *plan.Filter
	switch {
	case others == 0:
		src.Span = span
	case len(picked) == 0:
		filter = &plan.Filter{Span: span}
	case picked[len(picked)-1] == len(picked)-1:
		end := selectors[len(selectors)-1].end
		src.Span = plan.Span{Start: span.Start, End: end}
		from, _ := r.trim(end, span.End)
		filter = &plan.Filter{Span: plan.Span{Start: from, End: span.End}}
	default:
		src.Span = plan.Span{Start: selectors[0].start, End: selectors[len(selectors)-1].end}
		filter = &plan.Filter{Span: span}
	}
	if src.Origin != nil {
		src.Origin.Span = src.Span
	}
	// Splunk's index= selects indexes, not a field of the events. Where a test
	// of index stays in the filter, the target is assumed to have that column.
	for _, e := range rest {
		if slices.Contains(plan.Reads(e), "index") {
			r.q.Notes = append(r.q.Notes, plan.Note{Code: "assumed-definition", Span: span,
				Message: "Splunk's index= selects indexes, not a field; here index is tested as a field of the events."})
			break
		}
	}
	if filter != nil {
		cond := plan.AndOf(rest...)
		if cond == nil {
			cond = &plan.Lit{Span: filter.Span, Kind: plan.Bool, Text: "true"}
		}
		filter.Cond = plan.Simplify(cond)
	}
	return src, filter
}

// subsearch reads [ ... ] used as a condition: the values of its one column.
func (r *reader) subsearch(t token) plan.Expr {
	span := plan.Span{Start: t.start, End: t.end}
	kept := &plan.OpaqueExpr{Span: span, Lang: plan.SPL, Text: r.text[t.start:t.end], Reason: plan.NotMapped, What: "subsearch"}
	sub, ok := r.sub(t)
	if !ok {
		return kept
	}
	if m, ok := patterns(sub); ok {
		m.Span = span
		return m
	}
	column, ok := outputColumn(sub)
	if !ok {
		return kept
	}
	if stripped, name, ok := stripOutputRename(sub); ok {
		return &plan.InQuery{Span: span, X: &plan.Field{Span: span, Name: name}, Sub: stripped, CI: true}
	}
	return &plan.InQuery{Span: span, X: &plan.Field{Span: span, Name: column}, Sub: sub, CI: true}
}

// stripOutputRename takes off the rename the writer puts at the end of a
// subsearch to give its column the name of the tested field: the plan keeps
// the tested field and the column the subsearch returns.
func stripOutputRename(sub *plan.Pipeline) (*plan.Pipeline, string, bool) {
	n := len(sub.Stages)
	if n == 0 {
		return nil, "", false
	}
	rn, ok := sub.Stages[n-1].(*plan.Project)
	if !ok || rn.Mode != plan.Rename || len(rn.Cols) != 1 || rn.Cols[0].Glob {
		return nil, "", false
	}
	if _, ok := rn.Cols[0].From.(*plan.Field); !ok {
		return nil, "", false
	}
	out := *sub
	out.Stages = append([]plan.Stage(nil), sub.Stages[:n-1]...)
	return &out, rn.Cols[0].Name, true
}

// patterns reads a subsearch whose one column is a value of its rows between
// wildcards: the tested field matches one of them.
func patterns(sub *plan.Pipeline) (*plan.InQuery, bool) {
	n := len(sub.Stages)
	if n < 2 {
		return nil, false
	}
	keep, ok := sub.Stages[n-1].(*plan.Project)
	if !ok || keep.Mode != plan.Keep || len(keep.Cols) != 1 || keep.Cols[0].From != nil || keep.Cols[0].Glob {
		return nil, false
	}
	set, ok := sub.Stages[n-2].(*plan.Extend)
	if !ok || len(set.Sets) != 1 || set.Sets[0].Name != keep.Cols[0].Name {
		return nil, false
	}
	parts := joined(set.Sets[0].Value, nil)
	star := func(e plan.Expr) bool {
		l, ok := e.(*plan.Lit)
		return ok && l.Kind == plan.String && l.Text == "*"
	}
	before := len(parts) > 0 && star(parts[0])
	if before {
		parts = parts[1:]
	}
	after := len(parts) > 0 && star(parts[len(parts)-1])
	if after {
		parts = parts[:len(parts)-1]
	}
	if len(parts) != 1 || !before && !after {
		return nil, false
	}
	value, ok := parts[0].(*plan.Field)
	if !ok {
		return nil, false
	}
	kind := plan.Contains
	switch {
	case !before:
		kind = plan.Prefix
	case !after:
		kind = plan.Suffix
	}
	out := *sub
	out.Stages = append(append([]plan.Stage(nil), sub.Stages[:n-2]...), &plan.Project{Span: keep.Span, Mode: plan.Keep, Cols: []plan.Col{{Span: value.Span, Name: value.Name}}})
	name := set.Sets[0].Name
	return &plan.InQuery{X: &plan.Field{Name: name}, Sub: &out, CI: true, Kind: kind}, true
}

// joined lists the operands of a chain of concatenations.
func joined(e plan.Expr, into []plan.Expr) []plan.Expr {
	if c, ok := e.(*plan.Call); ok && c.Fn == plan.FnConcat {
		for _, a := range c.Args {
			into = joined(a, into)
		}
		return into
	}
	return append(into, e)
}

// sub reads the pipeline inside a subsearch token. "The first command in a
// subsearch must be a generating command": text that names one starts with it,
// and other text without a pipe in front is read as a search, with a note.
func (r *reader) sub(t token) (*plan.Pipeline, bool) {
	return r.bracket(t, func(from, to int) *plan.Pipeline {
		a, b := r.trim(from, to)
		word := ""
		if fields := strings.Fields(strings.ToLower(r.masked[a:b])); len(fields) > 0 {
			word = fields[0]
		}
		switch {
		case generates(word):
			return r.piped(from, to, false, true, true)
		case word != "search" && a < b && r.masked[a] != '|' && r.masked[a] != '`':
			r.assume(span(t), "A subsearch starts with a generating command; this one names none and is read as a search.")
		}
		return r.pipeline(from, to, false)
	})
}

// bracket reads what stands in brackets.
func (r *reader) bracket(t token, read func(from, to int) *plan.Pipeline) (*plan.Pipeline, bool) {
	if len(t.text) < 2 || !strings.HasSuffix(t.text, "]") || r.depth >= maxDepth/4 {
		return nil, false
	}
	r.depth++
	defer func() { r.depth-- }()
	return read(t.start+1, t.end-1), true
}

// outputColumn names the only column a pipeline returns, when its last
// reshaping step says so. A pipeline of rows of its own with no reshaping step
// returns the column its rows are declared with.
func outputColumn(sub *plan.Pipeline) (string, bool) {
	stages := sub.Stages
	renames, dropped := map[string]string{}, map[string]bool{}
	for i := len(stages) - 1; i >= 0; i-- {
		var names []string
		switch s := stages[i].(type) {
		case *plan.Sort, *plan.Limit, *plan.Top, *plan.Dedup, *plan.Filter:
			continue
		case *plan.Project:
			switch s.Mode {
			case plan.Keep:
				for _, c := range s.Cols {
					if c.Glob {
						return "", false
					}
					names = append(names, c.Name)
				}
			case plan.Rename:
				for _, c := range s.Cols {
					f, ok := c.From.(*plan.Field)
					if !ok || c.Glob {
						return "", false
					}
					to := c.Name
					if later, ok := renames[to]; ok {
						to = later
					}
					renames[f.Name] = to
				}
				continue
			case plan.Drop:
				for _, c := range s.Cols {
					if c.Glob {
						return "", false
					}
					dropped[c.Name] = true
				}
				continue
			default:
				return "", false
			}
		case *plan.Aggregate:
			if s.Scope != plan.PerGroup {
				return "", false
			}
			for _, k := range s.Keys {
				names = append(names, k.Name)
			}
			for _, a := range s.Aggs {
				names = append(names, a.Name)
			}
		default:
			return "", false
		}
		kept := names[:0]
		for _, name := range names {
			if !dropped[name] {
				kept = append(kept, name)
			}
		}
		names = kept
		if len(names) != 1 {
			return "", false
		}
		name := names[0]
		if to, ok := renames[name]; ok {
			name = to
		}
		// Columns called search or query are pasted as search text.
		if name == "search" || name == "query" {
			return "", false
		}
		return name, true
	}
	if sub.Source != nil && sub.Source.Kind == plan.SourceRows && len(sub.Source.Names) == 1 {
		name := sub.Source.Names[0]
		if dropped[name] {
			return "", false
		}
		if to, ok := renames[name]; ok {
			name = to
		}
		if name == "search" || name == "query" {
			return "", false
		}
		return name, true
	}
	return "", false
}
