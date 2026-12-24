package kql

import (
	"slices"

	"github.com/craftedsignal/query-converter/engine/plan"
)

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
	p.r.define(out)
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
		stages := seg.step()
		p.r.define(stages)
		for _, st := range stages {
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

// partition reads "partition by k (top 1 by m)", the row of each key with the
// greatest m or the smallest, and "partition by k (take N)", N rows of each
// key, after "sort by ..." the first N of that order.
func (p *parser) partition(span plan.Span) plan.Stage {
	for p.peek().text == "hint" {
		p.hints(p.options(), span)
	}
	p.expect("by")
	name := p.name()
	inner := p.group()
	if !p.done() || inner.done() {
		p.notMapped()
	}
	p.pos = p.end
	parts := inner.split(inner.pos, inner.end, "|")
	last := inner.sub(parts[len(parts)-1][0], parts[len(parts)-1][1])
	switch last.next().text {
	case "top":
		if len(parts) == 1 {
			return p.greatest(span, name, last)
		}
	case "take":
		n := last.count()
		if !last.done() || len(parts) > 2 {
			break
		}
		out := &plan.Dedup{Span: span, N: n, Keys: []plan.Expr{plan.F(name)}}
		if len(parts) == 2 {
			sorted := inner.sub(parts[0][0], parts[0][1])
			sorted.words("sort by")
			p.r.order[out] = sorted.sortKeys()
		}
		return out
	}
	p.notMapped()
	return nil
}

func (p *parser) greatest(span plan.Span, name string, inner *parser) plan.Stage {
	if inner.count() != "1" {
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
	return &plan.Aggregate{Span: span, KeepMissing: true, Keys: []plan.Key{{Span: span, Name: name}},
		Aggs: []plan.Agg{{Span: span, Name: by.Name, Fn: fn, Native: native, Args: []plan.Expr{by, &plan.Star{Span: span}}}}}
}

// partitioned completes the dedups read from partition: their order is that of
// the sort before them, and several keys stand packed in one column.
func (p *parser) partitioned(stages []plan.Stage) []plan.Stage {
	var out []plan.Stage
	for i := 0; i < len(stages); i++ {
		if agg, ok := stages[i].(*plan.Aggregate); ok && p.r.placed[agg] && orderBefore(append(slices.Clone(out), agg), agg, p.endsOrder) == nil {
			out = append(out, p.origin(agg.Span, plan.NotMapped, "extend"))
			continue
		}
		dedup, ok := stages[i].(*plan.Dedup)
		if ok && p.r.placed[dedup] {
			// The block numbers the rows of the order a sort before gave.
			all := append(slices.Clone(out), dedup)
			if orderBefore(all, dedup, p.endsOrder) == nil || !allPresent(all, len(out), dedup.Keys) {
				out = append(out, p.origin(dedup.Span, plan.NotMapped, "partition"))
				continue
			}
		}
		if !ok || dedup.N == "" || p.r.placed[dedup] || p.r.first[dedup] {
			out = append(out, stages[i])
			continue
		}
		if keys, ok := packedKeys(out, dedup); ok && i+1 < len(stages) && drops(stages[i+1], dedupKey) {
			dedup.Span = plan.Span{Start: out[len(out)-1].Pos().Start, End: stages[i+1].Pos().End}
			out = out[:len(out)-1]
			dedup.Keys = keys
			i++
		}
		// partition takes rows of the group without a key too; a dedup drops
		// them, so the keys must be known to have a value.
		if !allPresent(append(slices.Clone(out), dedup), len(out), dedup.Keys) {
			out = append(out, p.origin(dedup.Span, plan.NotMapped, "partition"))
			continue
		}
		if order := p.r.order[dedup]; order != nil {
			sorted := sortBefore(append(out, dedup), dedup, p.endsOrder, nil)
			if sorted == nil || plan.DumpStage(&plan.Sort{Keys: sorted}) != plan.DumpStage(&plan.Sort{Keys: order}) {
				out = append(out, p.origin(dedup.Span, plan.NotMapped, "partition"))
				continue
			}
		} else {
			p.r.q.Notes = append(p.r.q.Notes, plan.Notef(dedup.Span, "row-order", "Which rows of each key are kept is not fixed by the query."))
		}
		out = append(out, dedup)
	}
	return out
}

// allPresent reports whether every key has a value in the rows that reach
// stages[i].
func allPresent(stages []plan.Stage, i int, keys []plan.Expr) bool {
	// "serialize" and the like change no row and no column: what is known
	// before one holds behind it.
	idle := func(st plan.Stage) bool {
		x, ok := st.(*plan.Opaque)
		return ok && x.Reason == plan.NoEffect
	}
	for _, st := range stages[:i] {
		if idle(st) {
			i--
		}
	}
	stages = slices.DeleteFunc(slices.Clone(stages), idle)
	for _, key := range keys {
		f, ok := key.(*plan.Field)
		if !ok || !plan.Present(stages, i, f.Name) {
			return false
		}
	}
	return true
}

// packedKeys returns the keys that the step before packs into the key of the
// dedup.
func packedKeys(before []plan.Stage, x *plan.Dedup) ([]plan.Expr, bool) {
	f, ok := x.Keys[0].(*plan.Field)
	if !ok || f.Name != dedupKey || len(before) == 0 {
		return nil, false
	}
	set, ok := before[len(before)-1].(*plan.Extend)
	if !ok || len(set.Sets) != 1 || set.Sets[0].Name != dedupKey {
		return nil, false
	}
	call, ok := set.Sets[0].Value.(*plan.Call)
	if !ok || call.Fn != plan.FnToString || len(call.Args) != 1 {
		return nil, false
	}
	array, ok := call.Args[0].(*plan.Call)
	if !ok || array.Fn != plan.FnArray {
		return nil, false
	}
	return array.Args, true
}

// drops reports whether st removes the column name alone.
func drops(st plan.Stage, name string) bool {
	x, ok := st.(*plan.Project)
	return ok && x.Mode == plan.Drop && len(x.Cols) == 1 && x.Cols[0].Name == name
}
