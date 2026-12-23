package kql

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// The parts of a running aggregation that Kusto's window functions cannot
// say, as the reason names them.
const (
	whatStreamWindow = "streamstats-window" // which rows it reads
	whatStreamKeys   = "streamstats-by"     // the rows of each key apart
)

func hasRunning(group []plan.Stage) bool {
	for _, st := range group {
		if agg, ok := st.(*plan.Aggregate); ok && agg.Scope == plan.Running {
			return true
		}
	}
	return false
}

// running writes a running aggregation over all rows with Kusto's window
// functions: prev for the row before, row_number and row_cumsum for every row
// so far. Keys are refused: prev(k) == k needs a missing value of the type of
// the column for the other rows, which a plan does not have, and only reads
// the rows of a key that stand next to each other.
func (c *speller) running(x *plan.Aggregate) ([]string, *emit.Cannot) {
	refuse := func(what string) ([]string, *emit.Cannot) { return nil, emit.No(plan.NotMapped, what) }
	if len(x.Keys) > 0 {
		return refuse(whatStreamKeys)
	}
	items := make([]string, len(x.Aggs))
	for i, a := range x.Aggs {
		var call string
		switch {
		case a.Cond != nil:
			return refuse(whatStreamWindow)
		case x.Window == rowBefore && x.SkipCurrent && a.Fn == plan.AggLast && len(a.Args) == 1:
			call = "prev(" + c.value(a.Args[0]) + ")"
		// Every row before this one: the last value is that of the row
		// before, where every row has one.
		case x.Window == "" && x.SkipCurrent && a.Fn == plan.AggLast && len(a.Args) == 1 && c.alwaysThere(x, a.Args[0]):
			call = "prev(" + c.value(a.Args[0]) + ")"
		case x.Window == "" && !x.SkipCurrent && a.Fn == plan.AggCount && len(a.Args) == 0:
			call = "row_number()"
		case x.Window == "" && !x.SkipCurrent && a.Fn == plan.AggSum && len(a.Args) == 1:
			call = "row_cumsum(" + c.value(a.Args[0]) + ")"
		default:
			return refuse(whatStreamWindow)
		}
		items[i] = c.column(a.Name, x.Span) + " = " + call
	}
	if len(items) == 0 {
		return refuse(whatStreamWindow)
	}
	var lines []string
	if !c.serialized(x) {
		lines = append(lines, "serialize")
	}
	return append(lines, "extend "+strings.Join(items, ", ")), nil
}

// alwaysThere reports whether every row has the value e reads.
func (c *speller) alwaysThere(st plan.Stage, e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.EventTime:
		return true
	case *plan.Field:
		return c.presentAt(st, x.Name)
	}
	return false
}

// serialized reports whether the rows that reach st have an order that Kusto
// lets a window function read: sorted, with only steps after that keep it.
func (c *speller) serialized(st plan.Stage) bool {
	ordered := false
	for _, have := range c.w.Query().Root.Stages {
		if have == st {
			return ordered
		}
		switch x := have.(type) {
		case *plan.Sort, *plan.Top:
			ordered = true
		case *plan.Filter, *plan.Extend, *plan.Project, *plan.Extract:
		case *plan.Aggregate:
			ordered = ordered && x.Scope == plan.Running
		default:
			ordered = false
		}
	}
	return false
}
