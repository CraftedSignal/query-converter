package kql

import "github.com/craftedsignal/query-converter/engine/plan"

// apply reads "mv-apply items on (steps)" where the steps go row by row
// (where, extend): the sub-query sees the items of one row, so it is mv-expand
// with the steps after it. Anything that looks at the items together, a second
// column or a row limit is not.
func (p *parser) apply(span plan.Span) []plan.Stage {
	on := p.find(p.pos, p.end, "on")
	if on >= p.end || on == p.pos || p.find(p.pos, on, "with_itemindex") < on {
		p.notMapped()
	}
	out := p.sub(p.pos, on).expand(span)
	p.pos = on + 1
	inner := p.group()
	if inner.done() || !p.done() {
		p.notMapped()
	}
	for _, part := range inner.split(inner.pos, inner.end, "|") {
		seg := inner.sub(part[0], part[1])
		if seg.done() {
			p.notMapped()
		}
		for _, st := range seg.step() {
			switch st.(type) {
			case *plan.Filter, *plan.Extend:
				out = append(out, st)
			default:
				p.notMapped()
			}
		}
	}
	return out
}

// partition reads "partition by k (top 1 by m)": the row of each key with the
// greatest m, or the smallest.
func (p *parser) partition(span plan.Span) plan.Stage {
	for p.peek().text == "hint" {
		p.hints(p.options(), span)
	}
	p.expect("by")
	name := p.name()
	inner := p.group()
	if !p.done() || inner.done() || inner.next().text != "top" || inner.count() != "1" {
		p.notMapped()
	}
	inner.expect("by")
	keys := inner.sortKeys()
	// Rows without a value must come last: argmax and argmin pass over them,
	// while top takes them first where they sort first.
	if !inner.done() || len(keys) != 1 || keys[0].Nulls != plan.NullsLast {
		p.notMapped()
	}
	by, ok := keys[0].Value.(*plan.Field)
	if !ok {
		p.notMapped()
	}
	fn, native := plan.AggArgMax, "arg_max"
	if !keys[0].Desc {
		fn, native = plan.AggArgMin, "arg_min"
	}
	p.pos = p.end
	return &plan.Aggregate{Span: span, KeepMissing: true, Keys: []plan.Key{{Span: span, Name: name}},
		Aggs: []plan.Agg{{Span: span, Name: by.Name, Fn: fn, Native: native, Args: []plan.Expr{by, &plan.Star{Span: span}}}}}
}
