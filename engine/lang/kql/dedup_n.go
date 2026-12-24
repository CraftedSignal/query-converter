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
	keys, unsaid := c.order(x)
	if unsaid {
		return nil, emit.No(plan.NotMapped, "dedup")
	}
	ordered := len(keys) > 0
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

// orderBefore gives the keys of the order the rows have when they reach st,
// where the rows can be numbered in it. Their fields need not have the values,
// or still be there, by then.
func orderBefore(stages []plan.Stage, st plan.Stage) []plan.SortKey {
	o := lastSort(stages, st, true, nil)
	if o.blocked {
		return nil
	}
	return o.keys
}

// orderBefore is that of the steps written: where the sort itself is kept as
// text the rows do not have it.
func (c *speller) orderBefore(st plan.Stage) []plan.SortKey {
	keys, _ := c.order(st)
	return keys
}

// order is orderBefore, and whether an order is stated that the rows do not
// have in the text: the step that needs it is then not written.
func (c *speller) order(st plan.Stage) (keys []plan.SortKey, unsaid bool) {
	stages := c.w.Query().Root.Stages
	o := lastSort(stages, st, c.own, c.refused)
	switch {
	case o.keys == nil:
		return nil, false
	case o.blocked || c.refused[stages[o.at]]:
		return nil, true
	}
	return o.keys, false
}

// sortBefore is the order where a sort by the same fields at st gives it: every
// step between leaves those fields as they were.
func sortBefore(stages []plan.Stage, st plan.Stage, own bool, refused map[plan.Stage]bool) []plan.SortKey {
	o := lastSort(stages, st, own, refused)
	if o.keys == nil || o.appended {
		return nil
	}
	for _, key := range o.keys {
		names := plan.Reads(key.Value)
		if isEventTime(key.Value) {
			names = []string{plan.TimeName}
		}
		for _, between := range stages[o.at+1 : slices.Index(stages, st)] {
			if slices.ContainsFunc(names, func(name string) bool { return !leaves(between, name) }) {
				return nil
			}
		}
	}
	return o.keys
}

// leaves reports whether the field of that name is the same after st.
func leaves(st plan.Stage, name string) bool {
	// A column computed or renamed from the field, or a pattern, may touch it.
	from := func(c plan.Col) bool { return c.From != nil && slices.Contains(plan.Reads(c.From), name) }
	named := func(c plan.Col) bool { return c.Glob || c.Name == name || from(c) }
	switch x := st.(type) {
	case *plan.Extend:
		return !slices.ContainsFunc(x.Sets, func(set plan.Assign) bool { return set.Name == name })
	case *plan.Aggregate:
		return !slices.ContainsFunc(x.Aggs, func(agg plan.Agg) bool { return agg.Name == name })
	case *plan.Extract:
		return !slices.Contains(x.Names, name)
	case *plan.Lookup:
		return x.Out != nil && !slices.ContainsFunc(x.Out, named)
	case *plan.Expand:
		return x.Field != name
	case *plan.Project:
		switch x.Mode {
		case plan.Keep:
			return slices.ContainsFunc(x.Cols, func(c plan.Col) bool {
				f, same := c.From.(*plan.Field)
				return c.Name == name && (c.From == nil || same && f.Name == name)
			})
		case plan.Drop, plan.Rename:
			return !slices.ContainsFunc(x.Cols, named)
		}
	}
	return true
}

// rowOrder is the order the rows have when they reach a step.
type rowOrder struct {
	keys []plan.SortKey
	at   int // the step that ordered them
	// blocked: a step since then does not keep the order in KQL; appended: it
	// added rows that come after the others.
	blocked, appended bool
}

// lastSort finds the step that ordered the rows that reach st, in a plan that
// KQL reads (own) or one of another language. Every step keeps the order of its
// rows but a sort, which states another, and an aggregation by group, which
// ends it. Kusto's join and union do not keep a serialized row set serialized
// (learn.microsoft.com/kusto/query/serialize-operator). A step kept as text
// is not in the query and leaves the rows as they are, whether the writer
// refused it or the reader finds its comment; a sort kept as text is found,
// and the order it states is not there.
func lastSort(stages []plan.Stage, st plan.Stage, own bool, refused map[plan.Stage]bool) rowOrder {
	var out rowOrder
	for i := slices.Index(stages, st) - 1; i >= 0; i-- {
		switch stages[i].(type) {
		case *plan.Sort, *plan.Top:
		default:
			if refused[stages[i]] {
				continue
			}
		}
		switch x := stages[i].(type) {
		case *plan.Opaque:
			if x.Lang == plan.KQL {
				return rowOrder{}
			}
		case *plan.Sort:
			out.keys, out.at = x.Keys, i
			return out
		case *plan.Top:
			out.keys, out.at = x.Keys, i
			return out
		case *plan.Filter, *plan.Extend, *plan.Limit, *plan.Project, *plan.Extract, *plan.Lookup, *plan.Expand:
		case *plan.Join:
			out.blocked = true
		case *plan.Union:
			out.blocked, out.appended = true, true
		case *plan.Dedup:
			// The blocks that keep the first rows of each key leave them in
			// the order they had; take_any does not.
			if x.N == "" && own {
				return rowOrder{}
			}
		case *plan.Aggregate:
			if x.Scope != plan.Running && x.Scope != plan.PerRow {
				return rowOrder{}
			}
		default:
			return rowOrder{}
		}
	}
	return rowOrder{}
}
