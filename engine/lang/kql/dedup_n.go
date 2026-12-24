package kql

// Several rows of each key are kept by partition
// (learn.microsoft.com/kusto/query/partition-operator), which takes one
// column: several keys are packed into one.

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// dedupKey is the column that holds several keys as one value.
const dedupKey = "_dedupkey"

// firstOfEach writes the x.N first rows of each combination of keys in the
// order of the sort before, or any x.N of them where no sort orders them.
func (c *speller) firstOfEach(x *plan.Dedup, names []string) []string {
	var lines []string
	key := names[0]
	if len(names) > 1 {
		key = dedupKey
		lines = append(lines, "extend "+dedupKey+" = tostring(pack_array("+strings.Join(names, ", ")+"))")
	}
	rows := "take " + x.N
	if sorted := sortBefore(c.w.Query().Root.Stages, x); sorted != nil {
		rows = "sort by " + c.sortKeys(sorted) + " | " + rows
	} else {
		c.w.Note(x.Span, "row-order", "KQL keeps any %s rows of each combination of keys, not the first ones.", x.N)
	}
	lines = append(lines, "partition hint.strategy=native by "+key+" ("+rows+")")
	if len(names) > 1 {
		lines = append(lines, "project-away "+dedupKey)
	}
	return lines
}

// sortBefore gives the keys of the order the rows have when they reach st:
// only steps that keep the order stand between.
func sortBefore(stages []plan.Stage, st plan.Stage) []plan.SortKey {
	for i := slices.Index(stages, st) - 1; i >= 0; i-- {
		switch x := stages[i].(type) {
		case *plan.Sort:
			return x.Keys
		case *plan.Top:
			return x.Keys
		case *plan.Filter, *plan.Extend, *plan.Limit:
		case *plan.Aggregate:
			// A running aggregation adds columns to the rows as they are.
			if x.Scope != plan.Running {
				return nil
			}
		default:
			return nil
		}
	}
	return nil
}
