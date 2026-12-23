package kql

import (
	"sort"
	"strconv"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// wrapped reads an item that computes with aggregates: "name = f(agg(x), 1)"
// or "name = max(t) - min(t)". The other operands are literals, scalar lets or
// group keys. One aggregate takes the item's name, several take names of their
// own that temps reports; set computes the item afterwards. ok is false when
// the item is not such an expression.
func (p *parser) wrapped(keys []plan.Key, columns *int) (aggs []plan.Agg, set plan.Assign, temps []string, ok bool) {
	// A tuple of names is read with its aggregate.
	if p.is("(") && p.match[p.pos]+1 < p.end && p.toks[p.match[p.pos]+1].text == "=" {
		return nil, set, nil, false
	}
	q := *p
	name, named := q.alias()
	if q.done() {
		return nil, set, nil, false
	}
	n := q.expr()
	if !q.done() {
		return nil, set, nil, false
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
			let := p.r.lets[x.Name]
			plain = plain && (group[x.Name] || let != nil && let.Value != nil)
		case *plan.InQuery, *plan.Scalar, *plan.OpaqueExpr, *plan.Star, *plan.AnyField:
			plain = false
		}
		for _, child := range plan.Children(e) {
			visit(child)
		}
	}
	visit(whole)
	// An aggregate alone is read as such.
	if !plain || len(calls) == 1 && plan.Expr(calls[0]) == whole {
		return nil, set, nil, false
	}
	span := p.span(p.pos, p.end)
	if !named {
		if len(calls) == 0 {
			return nil, set, nil, false
		}
		*columns++
		name = "Column" + strconv.Itoa(*columns)
		p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "assumed-definition", "An expression without a name is a column Kusto calls %s.", name))
	}
	names := map[*plan.Call]string{}
	for i, call := range calls {
		own := name
		if len(calls) > 1 {
			own = "_" + name + "_" + strconv.Itoa(i+1)
			temps = append(temps, own)
		}
		first := sort.Search(q.end, func(i int) bool { return q.toks[i].start >= call.Start })
		last := sort.Search(q.end, func(i int) bool { return q.toks[i].end >= call.End })
		one := p.sub(first, last+1).aggregateCall(first, own, true)
		if len(one) != 1 {
			return nil, set, nil, false
		}
		one[0].Span = span
		aggs = append(aggs, one[0])
		names[call] = own
	}
	value := plan.Map(whole, func(e plan.Expr) plan.Expr {
		if c, isCall := e.(*plan.Call); isCall {
			for call, own := range names {
				if c.Span == call.Span && c.Native == call.Native {
					return &plan.Field{Span: c.Span, Name: own}
				}
			}
		}
		return e
	})
	return aggs, plan.Assign{Span: span, Name: name, Value: value}, temps, true
}
