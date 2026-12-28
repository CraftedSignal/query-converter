package spl

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// placed is one top-level condition of a filter with the places it can go.
type placed struct {
	expr plan.Expr
	// search is its spelling in search syntax; ok says there is one.
	search term
	ok     bool
	// where: it is also written that way in a where expression by default.
	where bool
}

func (p *printer) place(cond plan.Expr) []placed {
	items := []plan.Expr{cond}
	if and, ok := cond.(*plan.And); ok {
		items = and.Items
	}
	out := make([]placed, len(items))
	for i, item := range items {
		// The notes of a try that is not used are taken back by writing
		// each item once: search here, where only when it is not used.
		t, ok := p.search(plan.Regroup(item))
		out[i] = placed{expr: item, search: t, ok: ok, where: !ok || p.whereNatural(item)}
	}
	return out
}

// whereNatural reports whether a where expression says e as it is, without
// lower() or a guard for missing values.
func (p *printer) whereNatural(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.And:
		return p.allNatural(x.Items)
	case *plan.Or:
		return p.allNatural(x.Items)
	case *plan.Not:
		switch x.X.(type) {
		case *plan.IsNull, *plan.IsEmpty:
			return true
		}
		if !x.Strict {
			_, searchable := p.search(x.X)
			return !searchable
		}
		return p.whereNatural(x.X)
	case *plan.Cmp:
		if _, window := x.L.(*plan.EventTime); window {
			_, searchable := p.window(x)
			return !searchable
		}
		return !x.CI
	case *plan.Match:
		return !x.CI && x.Kind != plan.CIDR
	case *plan.In:
		return !x.CI
	case *plan.InQuery:
		return false
	}
	return true
}

func (p *printer) allNatural(items []plan.Expr) bool {
	for _, item := range items {
		if !p.whereNatural(item) {
			return false
		}
	}
	return true
}

var selectorTests = map[plan.MatchKind]bool{plan.Contains: true, plan.Prefix: true, plan.Suffix: true, plan.Glob: true, plan.CIDR: true}

// selects reports whether a search would read e as part of the data source
// when it stands on the first search line.
func selects(e plan.Expr) bool {
	field := func(x plan.Expr) bool {
		f, ok := x.(*plan.Field)
		return ok && selectorFields[f.Name]
	}
	switch x := e.(type) {
	case *plan.And:
		for _, item := range x.Items {
			if !selects(item) {
				return false
			}
		}
		return true
	case *plan.Or:
		for _, item := range x.Items {
			if !selects(item) {
				return false
			}
		}
		return true
	case *plan.Cmp:
		return x.Op == plan.Eq && field(x.L)
	case *plan.Match:
		return selectorTests[x.Kind] && field(x.X)
	case *plan.In:
		return field(x.X)
	case *plan.Not:
		n, ok := x.X.(*plan.IsNull)
		return ok && field(n.X)
	}
	return false
}

// prepared simplifies a condition and spells tests of private addresses as
// the network tests they are, so that each is placed like any other test.
func prepared(cond plan.Expr) plan.Expr {
	// Mapping copies sub-queries, so it is done only where there is something
	// to change.
	if has(cond, func(e plan.Expr) bool { return preparedTime(e) != e }) {
		cond = plan.Map(cond, preparedTime)
	}
	if has(cond, func(e plan.Expr) bool { return guardedNegation(e) != e }) {
		cond = plan.Map(cond, guardedNegation)
	}
	if has(cond, func(e plan.Expr) bool { _, ok := e.(*plan.Arith); return ok }) && has(cond, isSpan) {
		cond = plan.Map(cond, constantSpans)
	}
	if has(cond, func(e plan.Expr) bool { _, ok := emptyText(e); return ok }) {
		cond = plan.Map(cond, func(e plan.Expr) plan.Expr {
			m, ok := emptyText(e)
			if !ok {
				return e
			}
			return &plan.Not{Span: m.Span, X: &plan.IsNull{Span: m.Span, X: m.X}}
		})
	}
	if !has(cond, func(e plan.Expr) bool { _, ok := networksOf(e); return ok }) {
		return plan.Simplify(cond)
	}
	return plan.Simplify(plan.Map(cond, func(e plan.Expr) plan.Expr {
		networks, ok := networksOf(e)
		if !ok {
			return e
		}
		c := e.(*plan.Call)
		tests := make([]plan.Expr, len(networks))
		for i, network := range networks {
			tests[i] = &plan.Match{Span: c.Span, X: c.Args[0], Kind: plan.CIDR, Pattern: plan.Str(network)}
		}
		return plan.OrOf(tests...)
	}))
}

// preparedTime recognizes known timestamp values and puts literal comparison
// operands on the right, as SPL reads them, before choosing search or where.
func preparedTime(e plan.Expr) plan.Expr {
	if lit, known := literalTime(e); known {
		return lit
	}
	x, ok := e.(*plan.Cmp)
	if !ok {
		return e
	}
	lit, known := x.L.(*plan.Lit)
	_, both := x.R.(*plan.Lit)
	op, ordered := mirrored[x.Op]
	if !known || lit.Kind != plan.Time || both || !ordered {
		return e
	}
	c := *x
	c.L, c.R, c.Op = x.R, x.L, op
	return &c
}

// guardedNegation writes a strict negation of a test that eval has no value
// for as the guards and the plain negation, which is how it reads back.
func guardedNegation(e plan.Expr) plan.Expr {
	n, ok := e.(*plan.Not)
	if !ok || !n.Strict || allTotal(operands(n.X)) {
		return e
	}
	switch n.X.(type) {
	case *plan.And, *plan.Or:
		return e
	}
	var items []plan.Expr
	for _, name := range plan.Reads(n.X) {
		items = append(items, &plan.Not{Span: n.Span, X: &plan.IsNull{Span: n.Span, X: &plan.Field{Span: n.Span, Name: name}}})
	}
	return &plan.And{Span: n.Span, Items: append(items, &plan.Not{Span: n.Span, X: n.X})}
}

// emptyText reports a test of a field for empty text as its start, its end or
// a part of it, which every value passes: it says that there is one.
func emptyText(e plan.Expr) (*plan.Match, bool) {
	m, ok := e.(*plan.Match)
	if !ok || m.Kind != plan.Contains && m.Kind != plan.Prefix && m.Kind != plan.Suffix {
		return nil, false
	}
	if _, named := fieldName(m.X); !named {
		return nil, false
	}
	text, ok := stringLit(m.Pattern)
	return m, ok && text == ""
}

func isSpan(e plan.Expr) bool {
	l, ok := e.(*plan.Lit)
	return ok && l.Kind == plan.Duration
}

// networksOf reports a test for a private address and the networks it means.
func networksOf(e plan.Expr) ([]string, bool) {
	c, ok := e.(*plan.Call)
	switch {
	case !ok || len(c.Args) != 1:
	case c.Fn == plan.FnIsPrivateIP:
		return privateNetworks, true
	case c.Fn == "" && c.Lang == plan.KQL && strings.EqualFold(c.Native, "ipv4_is_private"):
		return kqlPrivateNetworks, true
	}
	if ok && c.Fn == "" && c.Lang == plan.KQL && len(c.Args) >= 2 &&
		(strings.EqualFold(c.Native, "ipv4_is_in_any_range") || strings.EqualFold(c.Native, "ipv4_is_match") && len(c.Args) == 2) {
		return rangesOf(c.Args[1:])
	}
	return nil, false
}

// has reports whether is holds for any part of e.
func has(e plan.Expr, is func(plan.Expr) bool) bool {
	found := false
	plan.Walk(e, func(n plan.Expr) { found = found || is(n) })
	return found
}

// searchLine joins search terms as the items of an AND.
func searchLine(items []placed) string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.search.text
		if item.search.or && len(items) > 1 {
			out[i] = "(" + out[i] + ")"
		}
	}
	return strings.Join(out, " ")
}

// whereStep writes items as one where. The rows have passed the terms of
// before, which tells which fields they have.
func (p *printer) whereStep(items, before []placed) (string, *emit.Cannot) {
	exprs := make([]plan.Expr, len(items))
	for i, item := range items {
		exprs[i] = item.expr
	}
	if len(before) > 0 {
		passed := make([]plan.Expr, len(before))
		for i, item := range before {
			passed[i] = item.expr
		}
		stages, at := p.stages, p.at
		defer func() { p.stages, p.at = stages, at }()
		seen := []plan.Stage{}
		if stages != nil {
			seen = append(seen, stages[:at]...)
		}
		p.stages, p.at = append(seen, &plan.Filter{Cond: plan.AndOf(passed...)}, &plan.Filter{}), len(seen)+1
	}
	text, no := p.condition(plan.AndOf(exprs...))
	return "where " + text, no
}

// leadFilter splits the first filter into the terms of the search line and
// the step that has to follow it.
func (p *printer) leadFilter(cond plan.Expr) (terms, rest string, no *emit.Cannot) {
	var search, deferred, where []placed
	if _, steps, no := p.computed(cond); no != nil || len(steps) > 0 {
		// The first search line cannot compute a value.
		return "", "", emit.No(plan.NotMapped, "subsearch")
	}
	for _, item := range p.place(cond) {
		switch {
		case isTrue(item.expr):
		case !item.ok:
			where = append(where, item)
		case selects(item.expr):
			deferred = append(deferred, item)
		default:
			search = append(search, item)
		}
	}
	var lines []string
	if len(deferred) > 0 {
		lines = append(lines, "search "+searchLine(deferred))
	}
	if len(where) > 0 {
		text, no := p.whereStep(where, append(append([]placed(nil), search...), deferred...))
		if no != nil {
			return "", "", no
		}
		lines = append(lines, text)
	}
	return searchLine(search), strings.Join(lines, p.br()), nil
}

// computed replaces a value tested against a subsearch by a field, which the
// returned steps compute: a subsearch can only name fields.
func (p *printer) computed(cond plan.Expr) (plan.Expr, []string, *emit.Cannot) {
	// Mapping copies the sub-queries, which are then no longer found in the
	// query, so it is done only when there is something to change.
	if !has(cond, func(e plan.Expr) bool {
		x, ok := e.(*plan.InQuery)
		if !ok {
			return false
		}
		_, named := fieldName(x.X)
		return !named
	}) {
		return p.flagged(cond, nil)
	}
	var steps []string
	var failed *emit.Cannot
	// The sub-queries stay the ones the query holds.
	held := map[plan.Span]*plan.Pipeline{}
	plan.Walk(cond, func(e plan.Expr) {
		if x, ok := e.(*plan.InQuery); ok {
			held[x.Span] = x.Sub
		}
	})
	out := plan.Map(cond, func(e plan.Expr) plan.Expr {
		x, ok := e.(*plan.InQuery)
		if !ok || failed != nil {
			return e
		}
		if sub := held[x.Span]; sub != nil {
			x.Sub = sub
		}
		if _, named := fieldName(x.X); named {
			return e
		}
		v, no := p.value(x.X)
		if no != nil {
			failed = no
			return e
		}
		name := computedName(len(steps))
		steps = append(steps, "eval "+name+"="+v.text)
		copied := *x
		copied.X = &plan.Field{Name: name}
		return &copied
	})
	if failed != nil {
		return out, steps, failed
	}
	return p.flagged(out, steps)
}

// flagged replaces, beside a subsearch, the tests joined to it by OR that search
// cannot say by a field that the returned steps set to 1 where they hold: only
// search takes a subsearch.
func (p *printer) flagged(cond plan.Expr, steps []string) (plan.Expr, []string, *emit.Cannot) {
	subsearch := func(e plan.Expr) bool { _, ok := e.(*plan.InQuery); return ok }
	if !has(cond, subsearch) {
		return cond, steps, nil
	}
	var failed *emit.Cannot
	var within func(e plan.Expr, joined bool) plan.Expr
	flag := func(tests []plan.Expr) plan.Expr {
		text, no := p.condition(plan.OrOf(tests...))
		if no != nil {
			failed = no
			return tests[0]
		}
		name := computedName(len(steps))
		steps = append(steps, "eval "+name+"=if("+text+", 1, 0)")
		return &plan.Cmp{Span: tests[0].Pos(), Op: plan.Eq, L: &plan.Field{Name: name}, R: &plan.Lit{Kind: plan.Int, Text: "1"}}
	}
	within = func(e plan.Expr, joined bool) plan.Expr {
		var items []plan.Expr
		or, isOr := e.(*plan.Or)
		and, isAnd := e.(*plan.And)
		switch {
		case !has(e, subsearch) || !isOr && !isAnd:
			return e
		case isOr:
			items = or.Items
		default:
			items = and.Items
		}
		var kept, unsaid []plan.Expr
		at := 0
		for _, item := range items {
			if has(item, subsearch) {
				kept = append(kept, within(item, joined || isOr))
				continue
			}
			if joined || isOr {
				if _, ok := p.search(plan.Regroup(item)); !ok {
					if isAnd {
						item = flag([]plan.Expr{item})
					} else {
						if unsaid == nil {
							at = len(kept)
						}
						unsaid = append(unsaid, item)
						continue
					}
				}
			}
			kept = append(kept, item)
		}
		if unsaid != nil && failed == nil {
			kept = slices.Insert(kept, at, flag(unsaid))
		}
		if isAnd {
			return plan.AndOf(kept...)
		}
		return plan.OrOf(kept...)
	}
	out := within(cond, false)
	if failed != nil {
		// Only the subsearch is in the way of the tests around it.
		return cond, steps, nil
	}
	return out, steps, nil
}

func computedName(n int) string {
	if n == 0 {
		return "match_value"
	}
	return "match_value" + itoa(n+1)
}

func computedNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = computedName(i)
	}
	return names
}

// filter writes a filter that does not stand on the first search line.
func (p *printer) filter(cond plan.Expr) (string, *emit.Cannot) {
	if lifted, before, names, no := p.lifted([]plan.Expr{cond}); no != nil {
		return "", no
	} else if len(names) > 0 {
		text, no := p.filter(lifted[0])
		return strings.Join(append(before, text, "fields - "+strings.Join(names, " ")), p.br()), no
	}
	cond, steps, no := p.computed(cond)
	if no != nil {
		return "", no
	}
	text, no := p.tests(cond)
	if no != nil {
		return "", no
	}
	lines := append(steps, text)
	if len(steps) > 0 {
		// The computed values are not part of the query.
		lines = append(lines, "fields - "+strings.Join(computedNames(len(steps)), " "))
	}
	return strings.Join(lines, p.br()), nil
}

func (p *printer) tests(cond plan.Expr) (string, *emit.Cannot) {
	var search, where []placed
	searchOnly := false
	items := p.place(cond)
	for _, item := range items {
		switch {
		case !item.ok:
			where = append(where, item)
		default:
			search = append(search, item)
			searchOnly = searchOnly || !item.where
		}
	}
	if !searchOnly {
		return p.whereStep(items, nil)
	}
	// A network test reads the same in where, so it joins a where step that
	// has to be there anyway.
	if len(where) > 0 {
		kept := search[:0]
		searchOnly = false
		for _, item := range search {
			if networkOnly(item.expr) {
				where = append(where, item)
				continue
			}
			kept = append(kept, item)
			searchOnly = searchOnly || !item.where
		}
		search = kept
		if !searchOnly {
			return p.whereStep(items, nil)
		}
	}
	text := "search " + searchLine(search)
	if len(where) > 0 {
		rest, no := p.whereStep(where, search)
		if no != nil {
			return "", no
		}
		text += p.br() + rest
	}
	return text, nil
}

// networkOnly reports a condition made of network tests alone.
func networkOnly(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.Match:
		return x.Kind == plan.CIDR
	case *plan.Not:
		return networkOnly(x.X)
	case *plan.Or:
		for _, item := range x.Items {
			if !networkOnly(item) {
				return false
			}
		}
		return true
	}
	return false
}

func isTrue(e plan.Expr) bool {
	l, ok := e.(*plan.Lit)
	return ok && l.Kind == plan.Bool && l.Text == "true"
}

// guardedOnce spells out the guards of the strict negations of a conjunction
// and keeps each once, as a reading of the text would.
func guardedOnce(items []plan.Expr) []plan.Expr {
	strict := false
	for _, item := range items {
		strict = strict || guardedNegation(item) != item
	}
	if !strict {
		return items
	}
	var all []plan.Expr
	for _, item := range items {
		if and, ok := guardedNegation(item).(*plan.And); ok && guardedNegation(item) != item {
			all = append(all, and.Items...)
		} else {
			all = append(all, item)
		}
	}
	seen := map[string]bool{}
	for _, item := range all {
		if n, ok := item.(*plan.Not); ok {
			if empty, ok := n.X.(*plan.IsEmpty); ok {
				seen[plan.DumpExpr(empty.X)] = true
			}
		}
	}
	var out []plan.Expr
	for _, item := range all {
		if x, ok := guarded(item); ok {
			if seen[plan.DumpExpr(x)] {
				continue
			}
			seen[plan.DumpExpr(x)] = true
		}
		out = append(out, item)
	}
	return out
}
