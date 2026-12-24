package spl

// The order of the rows at a place in a pipeline. A search lists events
// latest first; head and tail take from that order, so what they keep depends
// on it. Reader and writer ask here.

import (
	"slices"

	"github.com/craftedsignal/query-converter/engine/plan"
)

type rowState int

const (
	// inSearchOrder: events as the search gave them, by their time.
	inSearchOrder rowState = iota
	// sorted: rows in an order the query asked for.
	sorted
	// unstated: rows whose order no page states.
	unstated
)

type rowOrder struct {
	state rowState
	// latestFirst is the direction of events in search order.
	latestFirst bool
	// keys are the keys of sorted rows.
	keys []plan.SortKey
	// timeDropped: the rows are in search order, but no column says so.
	timeDropped bool
}

// orderOf is the order of the rows after the stages.
func orderOf(source *plan.Source, stages []plan.Stage) rowOrder {
	o := rowOrder{state: inSearchOrder, latestFirst: true}
	if source != nil && source.Kind != plan.SourceNamed && source.Kind != plan.SourceNone {
		o = rowOrder{state: unstated}
	}
	for _, st := range stages {
		switch x := st.(type) {
		case *plan.Filter, *plan.Extend, *plan.Extract, *plan.Expand, *plan.Lookup, *plan.Dedup:
		case *plan.Limit:
		case *plan.Aggregate:
			// eventstats and streamstats keep the rows and their order.
			if x.Scope == plan.PerGroup {
				o = rowOrder{state: unstated}
			}
		case *plan.Project:
			// A table of other columns is a result of its own.
			if x.Mode == plan.Keep && o.state == inSearchOrder && !keepsTime(x) {
				o = rowOrder{state: unstated, timeDropped: true}
			}
		case *plan.Sort:
			o = rowOrder{state: sorted, keys: x.Keys}
		case *plan.Top:
			if key, ok := timeKey(x.Keys); ok && o.state == inSearchOrder {
				o.latestFirst = key.Desc
				continue
			}
			o = rowOrder{state: sorted, keys: x.Keys}
		default:
			o = rowOrder{state: unstated}
		}
	}
	return o
}

func keepsTime(x *plan.Project) bool {
	for _, col := range x.Cols {
		if col.From == nil && (col.Name == plan.TimeName || col.Name == "_time") {
			return true
		}
	}
	return false
}

// timeKey is the one key of an order by the time of the event.
func timeKey(keys []plan.SortKey) (plan.SortKey, bool) {
	if len(keys) != 1 {
		return plan.SortKey{}, false
	}
	switch x := keys[0].Value.(type) {
	case *plan.EventTime:
		return keys[0], true
	case *plan.Field:
		return keys[0], x.Name == "_time" || x.Name == plan.TimeName
	}
	return plan.SortKey{}, false
}

// reversed is the order of the keys turned around.
func reversed(keys []plan.SortKey) []plan.SortKey {
	out := append([]plan.SortKey(nil), keys...)
	for i := range out {
		out[i].Desc = !out[i].Desc
		switch out[i].Nulls {
		case plan.NullsFirst:
			out[i].Nulls = plan.NullsLast
		case plan.NullsLast:
			out[i].Nulls = plan.NullsFirst
		}
	}
	return out
}

// byTime is the order of events by their time.
func byTime(at plan.Span, latestFirst bool) []plan.SortKey {
	return []plan.SortKey{{Value: &plan.EventTime{Span: at}, Desc: latestFirst, Nulls: plan.NullsLast}}
}

func sameKeys(a, b []plan.SortKey) bool {
	return slices.EqualFunc(a, b, func(x, y plan.SortKey) bool {
		return x.Desc == y.Desc && x.Nulls == y.Nulls && plan.DumpExpr(x.Value) == plan.DumpExpr(y.Value)
	})
}
