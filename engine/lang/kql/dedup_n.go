package kql

// Several rows of each key are kept by partition
// (learn.microsoft.com/kusto/query/partition-operator), which takes one
// column: several keys are packed into one.

import (
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// dedupKey is the column that holds several keys as one value.
const dedupKey = "_dedupkey"

// lookRow numbers the rows in the order they have: _row<step>.
const lookRow = "_row"

// firstOfEach writes the x.N first rows of each combination of keys of the
// order the rows have, or any x.N of them where no sort orders them. The order
// is kept in a number of its own, not read from the fields of the sort, which
// a step between may have given new values; partition does not keep the rows
// in order, so the number restores it.
func (c *speller) firstOfEach(x *plan.Dedup, names []string) ([]string, *emit.Cannot) {
	var lines, drop []string
	key := names[0]
	ordered := len(c.orderBefore(x)) > 0
	rows := "take " + x.N
	row := lookRow + strconv.Itoa(c.dedupNumber(x))
	if ordered {
		if c.takesLookName() {
			return nil, emit.No(plan.NotMapped, "dedup")
		}
		lines = append(lines, "extend "+row+" = row_number()")
		rows = "sort by " + row + " asc | " + rows
		drop = append(drop, row)
	} else {
		c.w.Note(x.Span, "row-order", "KQL keeps any %s rows of each combination of keys, not the first ones.", x.N)
	}
	if len(names) > 1 {
		key = dedupKey
		lines = append(lines, "extend "+dedupKey+" = tostring(pack_array("+strings.Join(names, ", ")+"))")
		drop = append(drop, dedupKey)
	}
	lines = append(lines, "partition hint.strategy=native by "+key+" ("+rows+")")
	if ordered {
		lines = append(lines, "sort by "+row+" asc")
	}
	if len(drop) > 0 {
		lines = append(lines, "project-away "+strings.Join(drop, ", "))
	}
	return lines, nil
}

// orderBefore gives the keys of the order the rows have when they reach st:
// only steps that keep the order stand between. Their fields need not have
// the values the rows were sorted by.
func orderBefore(stages []plan.Stage, st plan.Stage) []plan.SortKey {
	keys, _ := lastSort(stages, st, true)
	return keys
}

// orderBefore is that of the steps written: one kept as text ends the order
// that is known, as it does for who reads the result.
func (c *speller) orderBefore(st plan.Stage) []plan.SortKey {
	stages := c.w.Query().Root.Stages
	keys, at := lastSort(stages, st, c.own)
	if keys == nil || slices.ContainsFunc(stages[at:slices.Index(stages, st)], func(between plan.Stage) bool { return c.refused[between] }) {
		return nil
	}
	return keys
}

// sortBefore is orderBefore where a sort by the same fields at st gives that
// order: no step between has given one of them new values.
func sortBefore(stages []plan.Stage, st plan.Stage, own bool) []plan.SortKey {
	keys, at := lastSort(stages, st, own)
	if keys == nil {
		return nil
	}
	var made []string
	for _, between := range stages[at+1 : slices.Index(stages, st)] {
		switch x := between.(type) {
		case *plan.Extend:
			for _, set := range x.Sets {
				made = append(made, set.Name)
			}
		case *plan.Aggregate:
			for _, agg := range x.Aggs {
				made = append(made, agg.Name)
			}
		}
	}
	for _, key := range keys {
		if slices.ContainsFunc(plan.Reads(key.Value), func(name string) bool { return slices.Contains(made, name) }) {
			return nil
		}
	}
	return keys
}

// lastSort finds the step that ordered the rows that reach st, in a plan that
// KQL reads (own) or one of another language.
func lastSort(stages []plan.Stage, st plan.Stage, own bool) ([]plan.SortKey, int) {
	for i := slices.Index(stages, st) - 1; i >= 0; i-- {
		switch x := stages[i].(type) {
		case *plan.Sort:
			return x.Keys, i
		case *plan.Top:
			return x.Keys, i
		case *plan.Filter, *plan.Extend, *plan.Limit:
		case *plan.Dedup:
			// The blocks that keep the first rows of each key leave them in
			// the order they had; take_any does not.
			if x.N == "" && own {
				return nil, 0
			}
		case *plan.Aggregate:
			// A running aggregation adds columns to the rows as they are.
			if x.Scope != plan.Running {
				return nil, 0
			}
		default:
			return nil, 0
		}
	}
	return nil, 0
}
