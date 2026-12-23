package spl

import (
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
	return plan.Simplify(plan.Map(cond, func(e plan.Expr) plan.Expr {
		c, ok := e.(*plan.Call)
		if !ok || len(c.Args) != 1 {
			return e
		}
		networks := privateNetworks
		switch {
		case c.Fn == plan.FnIsPrivateIP:
		case c.Fn == "" && c.Lang == plan.KQL && strings.EqualFold(c.Native, "ipv4_is_private"):
			networks = kqlPrivateNetworks
		default:
			return e
		}
		tests := make([]plan.Expr, len(networks))
		for i, network := range networks {
			tests[i] = &plan.Match{Span: c.Span, X: c.Args[0], Kind: plan.CIDR, Pattern: plan.Str(network)}
		}
		return plan.OrOf(tests...)
	}))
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

// filter writes a filter that does not stand on the first search line.
func (p *printer) filter(cond plan.Expr) (string, *emit.Cannot) {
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
