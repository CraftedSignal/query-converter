package kql

import (
	"sort"
	"strconv"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// wrapped reads an item that computes with aggregates: "name = f(agg(x), 1)"
// or "name = max(t) - min(t)". The other operands are literals, scalar lets or
// group keys. Allocation waits until every item's authored outputs are known.
// It returns nil when the item is not such an expression.
func (p *parser) wrapped(keys []plan.Key, columns *int) *wrappedAggregate {
	// A tuple of names is read with its aggregate.
	if p.is("(") && p.match[p.pos]+1 < p.end && p.toks[p.match[p.pos]+1].text == "=" {
		return nil
	}
	q := *p
	name, named := q.alias()
	if q.done() {
		return nil
	}
	q.aggregateExpression = true
	n := q.expr()
	if !q.done() {
		return nil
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
		return nil
	}
	span := p.span(p.pos, p.end)
	if !named {
		if len(calls) == 0 {
			return nil
		}
		*columns++
		name = "Column" + strconv.Itoa(*columns)
		p.r.q.Notes = append(p.r.q.Notes, plan.Notef(span, "assumed-definition", "An expression without a name is a column Kusto calls %s.", name))
	}
	out := &wrappedAggregate{span: span, name: name, value: whole, calls: calls}
	for _, call := range calls {
		first := sort.Search(q.end, func(i int) bool { return q.toks[i].start >= call.Start })
		last := sort.Search(q.end, func(i int) bool { return q.toks[i].end >= call.End })
		one := p.sub(first, last+1).aggregateCall(first, name, true)
		if len(one) != 1 {
			return nil
		}
		one[0].Span = span
		out.aggs = append(out.aggs, one[0])
	}
	return out
}

type wrappedAggregate struct {
	span  plan.Span
	name  string
	value plan.Expr
	calls []*plan.Call
	aggs  []plan.Agg
}

// lower gives only the internal results fresh names; the item's final name
// remains authored. Each call's own span identifies its replacement exactly.
func (w *wrappedAggregate) lower(used map[string]bool) (aggs []plan.Agg, set plan.Assign, temps []string) {
	names := map[*plan.Call]string{}
	for i, call := range w.calls {
		own := w.name
		if len(w.calls) > 1 {
			own = aggregateHelper("_"+w.name+"_"+strconv.Itoa(i+1), used)
			temps = append(temps, own)
		}
		a := w.aggs[i]
		a.Name = own
		aggs = append(aggs, a)
		names[call] = own
	}
	value := plan.Map(w.value, func(e plan.Expr) plan.Expr {
		if c, isCall := e.(*plan.Call); isCall {
			for call, own := range names {
				if c.Span == call.Span && c.Native == call.Native {
					return &plan.Field{Span: c.Span, Name: own}
				}
			}
		}
		return e
	})
	return aggs, plan.Assign{Span: w.span, Name: w.name, Value: value}, temps
}

func aggregateHelper(base string, used map[string]bool) string {
	name := base
	for n := 2; used[name]; n++ {
		name = base + "_" + strconv.Itoa(n)
	}
	used[name] = true
	return name
}

// A row selector with * may return a column of any name. No finite list of
// reserved names can prove that a new helper will leave all those columns.
func wildcardAggregate(a plan.Agg) bool {
	switch a.Native {
	case "arg_max", "arg_min", "argmax", "argmin", "take_any", "take_anyif", "any", "anyif":
		for _, arg := range a.Args {
			if _, all := arg.(*plan.Star); all {
				return true
			}
		}
	}
	return false
}
