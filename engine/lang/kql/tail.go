package kql

// The last N events by time are the N latest, put back in time order: Kusto
// has no operator for the end of a table
// (learn.microsoft.com/kusto/query/top-operator).

import (
	"slices"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

const whatTail = "tail"

// eventsOnly reports whether the rows after these stages are still events in
// the order of their time. A step that is kept as text says nothing of that:
// the result without it is partial already.
func eventsOnly(stages []plan.Stage) bool {
	for _, st := range stages {
		switch x := st.(type) {
		case *plan.Filter, *plan.Extend, *plan.Project, *plan.Extract, *plan.Opaque:
		case *plan.Limit:
			if !x.Tail {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// tail writes the last N rows where they are events in time order, as EQL
// returns them. Other sources order their rows in their own way, or the order
// is that of a step before.
func (c *speller) tail(x *plan.Limit) ([]string, *emit.Cannot) {
	refuse := func() ([]string, *emit.Cannot) { return nil, emit.No(plan.NotMapped, whatTail) }
	if lang := c.w.Query().Lang; lang != plan.EQL && lang != plan.KQL {
		return refuse()
	}
	for i, st := range c.w.Query().Root.Stages {
		if st == plan.Stage(x) {
			if !eventsOnly(c.w.Query().Root.Stages[:i]) {
				return refuse()
			}
			at := c.timeName(x.Span)
			return []string{"top " + x.N + " by " + at + " desc", "sort by " + at + " asc"}, nil
		}
	}
	return refuse()
}

// tails reads that text back as the last N events.
func tails(stages []plan.Stage) []plan.Stage {
	var out []plan.Stage
	for i := 0; i < len(stages); i++ {
		if top, ok := stages[i].(*plan.Top); ok && i+1 < len(stages) && byTime(top.Keys, true, plan.NullsLast) && eventsOnly(out) {
			if sorted, ok := stages[i+1].(*plan.Sort); ok && byTime(sorted.Keys, false, plan.NullsFirst) {
				out = append(out, &plan.Limit{Span: plan.Span{Start: top.Start, End: sorted.End}, N: top.N, Tail: true})
				i++
				continue
			}
		}
		out = append(out, stages[i])
	}
	return out
}

// byTime reports whether keys order by the event time alone, in the direction
// given, with rows without a time where Kusto puts them unless told.
func byTime(keys []plan.SortKey, desc bool, nulls plan.NullOrder) bool {
	if len(keys) != 1 || keys[0].Desc != desc || keys[0].Nulls != nulls {
		return false
	}
	switch x := keys[0].Value.(type) {
	case *plan.EventTime:
		return true
	case *plan.Field:
		return slices.Contains(eventTimeNames, x.Name)
	}
	return false
}
