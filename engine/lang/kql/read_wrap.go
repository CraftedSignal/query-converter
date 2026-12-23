package kql

import (
	"sort"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// wrapped reads "name = f(agg(x), 1)": the aggregate under the name, and the
// expression around it as a value computed afterwards. ok is false when the
// item is not such an expression with exactly one aggregate, whose other
// operands are literals or group keys.
func (p *parser) wrapped(keys []plan.Key) (agg plan.Agg, set plan.Assign, ok bool) {
	q := *p
	name, named := q.alias()
	if !named || q.done() {
		return agg, set, false
	}
	n := q.expr()
	if !q.done() {
		return agg, set, false
	}
	whole := n.value()
	var calls []*plan.Call
	group := map[string]bool{}
	for _, key := range keys {
		group[key.Name] = true
	}
	plain := true
	var visit func(e plan.Expr)
	visit = func(e plan.Expr) {
		switch x := e.(type) {
		case *plan.Call:
			if _, known := aggregateNames[x.Native]; known && x.Fn == "" && p.r.lets[x.Native] == nil {
				calls = append(calls, x)
				return
			}
		case *plan.Field:
			plain = plain && group[x.Name]
		case *plan.InQuery, *plan.Scalar, *plan.OpaqueExpr, *plan.Star, *plan.AnyField:
			plain = false
		}
		for _, child := range plan.Children(e) {
			visit(child)
		}
	}
	visit(whole)
	if !plain || len(calls) != 1 || plan.Expr(calls[0]) == whole {
		return agg, set, false
	}
	call := calls[0]
	first := sort.Search(q.end, func(i int) bool { return q.toks[i].start >= call.Start })
	last := sort.Search(q.end, func(i int) bool { return q.toks[i].end >= call.End })
	aggs := p.sub(first, last+1).aggregateCall(first, name, true)
	if len(aggs) != 1 {
		return agg, set, false
	}
	value := plan.Map(whole, func(e plan.Expr) plan.Expr {
		if c, isCall := e.(*plan.Call); isCall && c.Span == call.Span && c.Native == call.Native {
			return &plan.Field{Span: c.Span, Name: name}
		}
		return e
	})
	aggs[0].Span = p.span(p.pos, p.end)
	return aggs[0], plan.Assign{Span: aggs[0].Span, Name: name, Value: value}, true
}
