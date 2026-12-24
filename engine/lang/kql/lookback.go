package kql

// The value of a row before, for each key apart, is looked up by a number of
// the row (learn.microsoft.com/kusto/query/lookup-operator): the column keeps
// its type, and a row without one has none. The number counts, for each key,
// the rows before that have the value (row_cumsum), the rows of the key
// (row_number restarting with it), or all rows (row_number).

import (
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

const (
	lookSeq    = "_seq"    // the number of the row: _seq<step>_<n>
	lookLook   = "_look"   // the column looked up: _look<step>_<n>
	lookStream = "_stream" // the rows that are looked up in: _stream<step>
)

// lookBack writes "the last value of the rows before" (of all of them, or of
// the one row) for each key.
func (c *speller) lookBack(x *plan.Aggregate) ([]string, *emit.Cannot) {
	refuse := func() ([]string, *emit.Cannot) { return nil, emit.No(plan.NotMapped, whatStreamKeys) }
	if !x.SkipCurrent || x.Window != "" && x.Window != rowBefore || x.Window == "" && x.AcrossKeys || len(x.Aggs) == 0 {
		return refuse()
	}
	order := sortBefore(c.w.Query().Root.Stages, x)
	if len(order) == 0 || c.takesLookName() {
		// Which row is before which is not said.
		return refuse()
	}
	keys := make([]string, len(x.Keys))
	restart := make([]string, len(x.Keys))
	var guards []string
	for i, key := range x.Keys {
		if key.Value != nil {
			return refuse()
		}
		keys[i] = c.column(key.Name, x.Span)
		restart[i] = keys[i] + " != prev(" + keys[i] + ")"
		guards = append(guards, "isnotempty("+keys[i]+")")
	}
	step := c.lookNumber(x)
	name := lookStream + step
	seq := func(n int) string { return lookSeq + step + "_" + strconv.Itoa(n+1) }

	// The rows of a key stand together, in the order they had.
	var lines []string
	sorted := "sort by " + c.sortKeys(order)
	contiguous := x.AcrossKeys || leadsWith(order, x.Keys)
	if !contiguous {
		lines = append(lines, "sort by "+strings.Join(keys, " asc, ")+" asc, "+c.sortKeys(order))
	}

	// The values go into columns of the block's own and then into their
	// names: a lookup renames a column of the right side whose name the left
	// side has, and whether it has one is not known here.
	var numbers, seqs, lookups, looks, sets []string
	for i, a := range x.Aggs {
		// Whether one aggregation of a command reads what another writes is
		// not said by the source: such a value is not written.
		if a.Fn != plan.AggLast || a.Cond != nil || len(a.Args) != 1 || slices.ContainsFunc(x.Keys, func(k plan.Key) bool { return k.Name == a.Name }) ||
			slices.ContainsFunc(x.Aggs, func(other plan.Agg) bool { return slices.Contains(plan.Reads(a.Args[0]), other.Name) }) {
			return refuse()
		}
		value := c.value(a.Args[0])
		look := lookLook + step + "_" + strconv.Itoa(i+1)
		out := look + " = " + value
		looks = append(looks, look)
		sets = append(sets, c.column(a.Name, x.Span)+" = "+look)
		if x.Window == "" {
			has := "toint(isnotempty(" + value + "))"
			numbers = append(numbers, seq(i)+" = row_cumsum("+has+", "+strings.Join(restart, " or ")+") - "+has)
			seqs = append(seqs, seq(i))
			lookups = append(lookups, c.lookup1(name, keys, seq(i), append(slices.Clone(guards), "isnotempty("+value+")"), []string{out}))
			continue
		}
		if i == 0 {
			number := "row_number()"
			if !x.AcrossKeys {
				number = "row_number(1, " + strings.Join(restart, " or ") + ")"
			}
			numbers = append(numbers, seq(0)+" = "+number)
			seqs = append(seqs, seq(0))
		}
		lookups = append(lookups, out)
	}
	if x.Window == rowBefore {
		lookups = []string{c.lookup1(name, keys, seq(0), guards, lookups)}
	}
	// Without the hint a name is computed again for each use (as operator),
	// and two numberings of tied rows may differ. The cache it is held in
	// has a size limit of 5 GB for each node (materialize function).
	lines = append(lines, "extend "+strings.Join(numbers, ", "), "as hint.materialized=true "+name)
	lines = append(lines, lookups...)
	return append(lines, "extend "+strings.Join(sets, ", "), "project-away "+strings.Join(append(seqs, looks...), ", "), sorted), nil
}

// lookup1 looks up, for a row numbered n, the columns of the row numbered
// n - 1 that has the same keys.
func (c *speller) lookup1(rows string, keys []string, seq string, guards, outs []string) string {
	return "lookup kind=leftouter (" + rows + " | where " + strings.Join(guards, " and ") +
		" | project " + strings.Join(keys, ", ") + ", " + seq + " = " + seq + " + 1, " + strings.Join(outs, ", ") +
		") on " + strings.Join(keys, ", ") + ", " + seq
}

// takesLookName reports whether the query has a column with a name of the
// kind the block makes.
func (c *speller) takesLookName() bool {
	taken := false
	c.walkStages(func(_ []plan.Stage, _ int, st plan.Stage) {
		reads := plan.StageReads(st)
		for _, e := range plan.StageExprs(st) {
			reads = append(reads, plan.Reads(e)...)
		}
		defines, _ := plan.Defines(st)
		taken = taken || slices.ContainsFunc(append(reads, defines...), numbered.MatchString)
	})
	return taken
}

// lookNumber counts the running aggregations with keys up to x.
func (c *speller) lookNumber(x *plan.Aggregate) string {
	n, found := 0, 0
	c.walkStages(func(_ []plan.Stage, _ int, st plan.Stage) {
		if agg, ok := st.(*plan.Aggregate); ok && agg.Scope == plan.Running && len(agg.Keys) > 0 {
			if n++; agg == x {
				found = n
			}
		}
	})
	return strconv.Itoa(found)
}

// leadsWith reports whether the order starts with the keys, so that the rows
// of one key stand together.
func leadsWith(order []plan.SortKey, keys []plan.Key) bool {
	if len(order) < len(keys) {
		return false
	}
	for _, key := range keys {
		if !slices.ContainsFunc(order[:len(keys)], func(s plan.SortKey) bool {
			f, ok := s.Value.(*plan.Field)
			return ok && f.Name == key.Name
		}) {
			return false
		}
	}
	return true
}
