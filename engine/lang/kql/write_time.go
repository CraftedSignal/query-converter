package kql

import (
	"slices"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// whatTimeName: a pipeline uses both names of the event time as plain fields
// and reads the time too, so no name is left to write it with.
const whatTimeName = "event-time-name"

// plainTimeNames returns, for every step of the query, the names of the event
// time that the step's pipeline uses as a field of its own: the time is not
// written with such a name there, or the two columns would be one.
func plainTimeNames(q *plan.Query) map[plan.Stage]map[string]bool {
	out := map[plan.Stage]map[string]bool{}
	var visit func(p *plan.Pipeline, plain map[string]bool)
	note := func(plain map[string]bool, names ...string) {
		for _, name := range names {
			if slices.Contains(eventTimeNames, name) {
				plain[name] = true
			}
		}
	}
	expr := func(e plan.Expr, plain map[string]bool) {
		plan.Walk(e, func(n plan.Expr) {
			switch x := n.(type) {
			case *plan.Field:
				note(plain, x.Name)
			case *plan.InQuery:
				visit(x.Sub, map[string]bool{})
			case *plan.Scalar:
				visit(x.Sub, map[string]bool{})
			}
		})
	}
	visit = func(p *plan.Pipeline, plain map[string]bool) {
		if p == nil {
			return
		}
		if p.Source != nil {
			for _, sub := range p.Source.Sub {
				visit(sub, map[string]bool{})
			}
		}
		for _, st := range p.Stages {
			out[st] = plain
			for _, e := range plan.StageExprs(st) {
				expr(e, plain)
			}
			note(plain, plan.StageReads(st)...)
			switch x := st.(type) {
			case *plan.Extend:
				for _, set := range x.Sets {
					note(plain, set.Name)
				}
			case *plan.Project:
				for _, col := range x.Cols {
					note(plain, col.Name)
				}
			case *plan.Aggregate:
				for _, key := range x.Keys {
					note(plain, key.Name)
				}
				for _, agg := range x.Aggs {
					note(plain, agg.Name)
				}
			case *plan.Extract:
				note(plain, x.Names...)
			case *plan.Union:
				for _, sub := range x.Branches {
					visit(sub, map[string]bool{})
				}
			case *plan.Join:
				right := map[string]bool{}
				for _, key := range x.Keys {
					note(right, key.Right)
				}
				visit(x.Right, right)
			case *plan.Lookup:
				visit(x.Right, map[string]bool{})
			}
		}
	}
	for _, let := range q.Lets {
		visit(let.Table, map[string]bool{})
		expr(let.Value, map[string]bool{})
	}
	visit(q.Root, map[string]bool{})
	return out
}

// freeTimeName returns name, or the other name of the event time where the
// step's pipeline uses name as a field of its own.
func (c *speller) freeTimeName(name string) string {
	if !c.plain[name] {
		return name
	}
	for _, other := range eventTimeNames {
		if !c.plain[other] {
			return other
		}
	}
	if c.no == nil {
		c.no = emit.No(plan.NotMapped, whatTimeName)
	}
	return name
}
