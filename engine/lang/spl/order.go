package spl

// The order of the rows at a place in a pipeline. A search lists events
// latest first, and head, tail, streamstats and others read that order, so what
// they give depends on it. The state says by which columns the rows are
// ordered. Reader and writer ask here.

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

type rowState int

const (
	// inSearchOrder: events as the search gave them, latest first.
	inSearchOrder rowState = iota
	// sorted: rows in an order the query asked for.
	sorted
	// unstated: rows whose order no column states.
	unstated
)

type rowOrder struct {
	state rowState
	// time is the column that holds the time search order is by.
	time string
	// keys are the keys of sorted rows.
	keys []plan.SortKey
	// lost is the first stage behind which the columns no longer say the
	// order, which the rows still have; -1 while they do.
	lost int
	// expanded is the place behind the first expansion of the rows since they
	// got the order, 0 where there is none. The items of one row share every
	// column of the order: from there on no order of a column says which of
	// them stands first or last.
	expanded int
}

// lookupFile starts the commands that read a lookup file.
var lookupFile = regexp.MustCompile(`(?i)^\|?\s*(inputlookup|from\s+(inputlookup|lookup))\b`)

// events reports whether a source gives events in search order: the events of
// an index or a data model. Every other source has an order of its own.
func events(source *plan.Source) bool {
	switch {
	case source == nil || source.Kind == plan.SourceNone:
		return true
	case source.Kind != plan.SourceNamed:
		return false
	}
	return source.Origin == nil || source.Origin.Lang != plan.SPL || !lookupFile.MatchString(source.Origin.Text)
}

// orderOf is the order of the rows after the stages.
func orderOf(source *plan.Source, stages []plan.Stage) rowOrder {
	o := rowOrder{state: inSearchOrder, time: plan.TimeName, lost: -1}
	if !events(source) {
		o = rowOrder{state: unstated, lost: -1}
	}
	for i, st := range stages {
		switch x := st.(type) {
		case *plan.Filter, *plan.Limit, *plan.Dedup:
		case *plan.Extend:
			for _, set := range x.Sets {
				o.written(set.Name, i)
			}
		case *plan.Extract:
			for _, name := range x.Names {
				o.written(name, i)
			}
		case *plan.Lookup:
			for _, col := range x.Out {
				o.written(col.Name, i)
			}
		case *plan.Expand:
			if o.expanded == 0 {
				o.expanded = i + 1
			}
			o.written(x.Field, i)
		case *plan.Aggregate:
			// eventstats and streamstats keep the rows and their order.
			if x.Scope == plan.PerGroup {
				if _, one := oneRow(x); one {
					// Written with dedup, which keeps the order.
					continue
				}
				if o.picked(x, i) {
					continue
				}
				o = rowOrder{state: unstated, lost: -1}
				continue
			}
			for _, agg := range x.Aggs {
				o.written(agg.Name, i)
			}
		case *plan.Project:
			o.projected(x, i)
		case *plan.Sort:
			o = rowOrder{state: sorted, keys: x.Keys, lost: -1}
		case *plan.Top:
			o = rowOrder{state: sorted, keys: x.Keys, lost: -1}
		default:
			o = rowOrder{state: unstated, lost: -1}
		}
	}
	return o
}

// inOrder reports an aggregation that keeps the latest row per key of rows in
// search order: dedup keeps it without a sort. Behind an expansion dedup keeps
// the first item, and the order is stated.
func (o rowOrder) inOrder(a *plan.Aggregate, at int) bool {
	agg := a.Aggs[at]
	by, ok := fieldName(agg.Args[0])
	return ok && agg.Fn == plan.AggArgMax && o.state == inSearchOrder && o.lost < 0 && o.expanded == 0 && colName(by) == o.time && len(a.Keys) > 0 &&
		!slices.ContainsFunc(a.Keys, func(k plan.Key) bool {
			return colName(k.Name) == o.time && k.Value != nil && !sameField(k.Value, k.Name)
		})
}

// picked follows the order through an aggregation that keeps a whole row per
// key, as pickRow writes it: the rows keep the order they have, or take that of
// the sort written in front of dedup. It reports false for another
// aggregation.
func (o *rowOrder) picked(a *plan.Aggregate, i int) bool {
	at, one := picking(a)
	if !one || len(a.Aggs[at].Args) < 2 || a.Aggs[at].Cond != nil {
		return false
	}
	agg := a.Aggs[at]
	by, ok := fieldName(agg.Args[0])
	if !ok {
		return false
	}
	if !o.inOrder(a, at) {
		latest := agg.Fn == plan.AggArgMax
		nulls := plan.NullsFirst
		if latest {
			nulls = plan.NullsLast
		}
		*o = rowOrder{state: sorted, time: o.time, lost: -1,
			keys: []plan.SortKey{{Value: &plan.Field{Span: a.Span, Name: colName(by)}, Desc: latest, Nulls: nulls}}}
	}
	for _, k := range a.Keys {
		if k.Value != nil && !sameField(k.Value, k.Name) {
			o.written(k.Name, i)
		}
	}
	for n, other := range a.Aggs {
		if n != at {
			o.written(other.Name, i)
		}
	}
	// The compared value takes the name of the aggregation; a list of columns
	// then drops the column it came from.
	if _, all := agg.Args[1].(*plan.Star); agg.Name != by && colName(agg.Name) != colName(by) {
		if all {
			o.written(agg.Name, i)
		} else if slices.Contains(o.columns(), colName(by)) {
			o.lost = i
		}
	}
	return true
}

// columns are the columns the order is told by.
func (o *rowOrder) columns() []string {
	switch {
	case o.state == inSearchOrder:
		return []string{o.time}
	case o.state != sorted:
		return nil
	}
	var out []string
	for _, k := range o.keys {
		switch x := k.Value.(type) {
		case *plan.Field:
			out = append(out, colName(x.Name))
		case *plan.EventTime:
			out = append(out, plan.TimeName)
		default:
			out = append(out, plan.Reads(x)...)
		}
	}
	return out
}

// colName gives both names of the event time as one.
func colName(name string) string {
	if name == timeField {
		return plan.TimeName
	}
	return name
}

// written ends the naming of the order when a stage writes one of its columns.
func (o *rowOrder) written(name string, at int) {
	if o.lost < 0 && slices.Contains(o.columns(), colName(name)) {
		o.lost = at
	}
}

// renamed moves a column of the order to its new name. It reports false for a
// key that is computed from the column.
func (o *rowOrder) renamed(from, to string) bool {
	if o.state == inSearchOrder {
		o.time = to
		return true
	}
	keys := slices.Clone(o.keys)
	for i, k := range keys {
		switch x := k.Value.(type) {
		case *plan.Field:
			if colName(x.Name) == from {
				keys[i].Value = &plan.Field{Span: x.Span, Name: to}
			}
		case *plan.EventTime:
			if from == plan.TimeName {
				keys[i].Value = &plan.Field{Span: x.Span, Name: to}
			}
		default:
			if slices.Contains(plan.Reads(x), from) {
				return false
			}
		}
	}
	o.keys = keys
	return true
}

// projected follows the columns of the order through a change of columns.
func (o *rowOrder) projected(x *plan.Project, at int) {
	named := o.columns()
	if o.lost >= 0 || x.Mode == plan.Reorder {
		return
	}
	matches := func(col plan.Col, name string) bool {
		if col.Glob {
			ok, _ := path.Match(col.Name, spelledName(name))
			return ok
		}
		return colName(col.Name) == name
	}
	for _, name := range named {
		to, kept := name, x.Mode != plan.Keep
		for _, col := range x.Cols {
			from, isField := col.From.(*plan.Field)
			moved := isField && colName(from.Name) == name && colName(col.Name) != name
			switch {
			case x.Mode == plan.Drop && matches(col, name):
				kept = false
			case x.Mode == plan.Keep && col.From == nil && matches(col, name):
				to, kept = name, true
			case x.Mode != plan.Drop && moved && (x.Mode == plan.Rename || !kept):
				to, kept = colName(col.Name), true
			case x.Mode == plan.Rename && colName(col.Name) == name && !(isField && colName(from.Name) == name):
				kept = false // another column takes the name
			}
		}
		if !kept || to != name && !o.renamed(name, to) {
			o.lost = at
			return
		}
	}
}

// rowForRow reports whether every stage gives one row for one, in place: a
// limit of the first or last rows changes places with it.
func rowForRow(stages []plan.Stage) bool {
	return !slices.ContainsFunc(stages, func(st plan.Stage) bool {
		switch st.(type) {
		case *plan.Extend, *plan.Project, *plan.Extract, *plan.Lookup:
			return false
		}
		return true
	})
}

// orderKept reports whether the stages leave the rows that stay in their
// order: a sort changes places with them.
func orderKept(stages []plan.Stage) bool {
	return !slices.ContainsFunc(stages, func(st plan.Stage) bool {
		switch x := st.(type) {
		case *plan.Filter, *plan.Extend, *plan.Project, *plan.Extract, *plan.Lookup, *plan.Expand, *plan.Dedup, *plan.Limit:
			return false
		case *plan.Aggregate:
			return grouped(x)
		}
		return true
	})
}

// readsOrder reports whether what a stage gives depends on the order of its
// rows: the functions first, last and list, every running value, and dedup,
// which keeps the first of each value.
func readsOrder(st plan.Stage) bool {
	switch x := st.(type) {
	case *plan.Dedup:
		return true
	case *plan.Aggregate:
		return x.Scope == plan.Running || slices.ContainsFunc(x.Aggs, func(a plan.Agg) bool {
			// Any value of a group is written with first.
			return a.Fn == plan.AggFirst || a.Fn == plan.AggLast || a.Fn == plan.AggList || a.Fn == plan.AggAny || anyRow(a)
		})
	}
	return false
}

// readWritten is readsOrder for the text a stage is written as: a join that
// takes one row per key of its left side has a dedup in front, and an
// aggregation that keeps a whole row per key is written with dedup too.
func readWritten(st plan.Stage) bool {
	join, ok := st.(*plan.Join)
	if ok && join.Kind == plan.JoinInnerUnique {
		return true
	}
	if a, ok := st.(*plan.Aggregate); ok {
		if _, picking := picking(a); picking {
			return true
		}
	}
	return readsOrder(st)
}

// timeKey is the one key of an order by the column that holds the time.
func timeKey(keys []plan.SortKey, time string) (plan.SortKey, bool) {
	if len(keys) != 1 {
		return plan.SortKey{}, false
	}
	switch x := keys[0].Value.(type) {
	case *plan.EventTime:
		return keys[0], time == plan.TimeName
	case *plan.Field:
		return keys[0], colName(x.Name) == time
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

func sameKeys(a, b []plan.SortKey) bool {
	return slices.EqualFunc(a, b, func(x, y plan.SortKey) bool {
		return x.Desc == y.Desc && x.Nulls == y.Nulls && plan.DumpExpr(x.Value) == plan.DumpExpr(y.Value)
	})
}

// byTime is the order of events by the column that holds their time.
func byTime(at plan.Span, time string, latestFirst bool) []plan.SortKey {
	var value plan.Expr = &plan.EventTime{Span: at}
	if time != plan.TimeName && !strings.EqualFold(time, timeField) {
		value = &plan.Field{Span: at, Name: time}
	}
	return []plan.SortKey{{Value: value, Desc: latestFirst, Nulls: plan.NullsLast}}
}

// orderHere is the order of the rows at the stage being written.
func (p *printer) orderHere() rowOrder {
	if p.stages == nil {
		return rowOrder{state: unstated, lost: -1}
	}
	return orderOf(p.from, p.came[:p.at])
}

// restated reports a sort that asks for the order the rows already have, in
// front of a stage that reads it: a reader states it again where it can name
// the time, in front of an expansion of the rows.
// readAtEnd is that a step behind the pipeline reads its order.
func restated(source *plan.Source, stages []plan.Stage, at int, readAtEnd bool) bool {
	sort, ok := stages[at].(*plan.Sort)
	if !ok {
		return false
	}
	reads, expanded := at+1, false
	// A sort in front of a limit picks the rows: it is not stated again, but
	// for a limit on the items of an expansion.
	for reads < len(stages) && !readWritten(stages[reads]) && !isLimit(stages[reads]) && orderKept(stages[reads:reads+1]) {
		_, expands := stages[reads].(*plan.Expand)
		expanded = expanded || expands
		reads++
	}
	if reads >= len(stages) && !readAtEnd || reads < len(stages) && !readWritten(stages[reads]) && !(expanded && takesRows(stages[reads])) {
		return false
	}
	o := orderOf(source, stages[:at])
	if expanded {
		// The reader states it right in front of the expansion or of the step
		// that ends the naming of the time, and a dedup before it has stated it
		// already.
		next := orderOf(source, append(slices.Clone(stages[:at]), stages[at+1]))
		if next.expanded == 0 && next.lost < 0 || slices.ContainsFunc(stages[:at], grouped) {
			return false
		}
	}
	// head and tail are read with an order of their own, which the reader does
	// not state again behind them.
	if slices.ContainsFunc(stages[:at], takesRows) {
		return false
	}
	key, byTheTime := timeKey(sort.Keys, o.time)
	return o.state == inSearchOrder && o.lost < 0 && o.expanded == 0 && byTheTime && key.Desc
}

// grouped reports an aggregation to one row per key, which is written with dedup
// where the rows keep their order.
func grouped(st plan.Stage) bool {
	a, ok := st.(*plan.Aggregate)
	return ok && a.Scope == plan.PerGroup
}

// takesRows reports a limit that reads the order: one of no rows does not.
func takesRows(st plan.Stage) bool {
	limit, ok := st.(*plan.Limit)
	return ok && strings.Trim(limit.N, "0") != ""
}

func isLimit(st plan.Stage) bool {
	_, ok := st.(*plan.Limit)
	return ok
}

// early is where a limit stands that follows stages which changed the columns
// of the order and keep every row: in front of them, where a reader puts it.
// It is -1 for a limit that stays.
func early(source *plan.Source, stages []plan.Stage, at int) int {
	if !takesRows(stages[at]) {
		return -1
	}
	limit := stages[at].(*plan.Limit)
	o := orderOf(source, stages[:at])
	if o.state == unstated || (o.state == sorted || o.expanded > 0) && !limit.Tail || o.lost < 0 || !rowForRow(stages[o.lost:at]) {
		return -1
	}
	return o.lost
}
