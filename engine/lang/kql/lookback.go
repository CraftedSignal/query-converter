package kql

// The value of a row before, for each key apart, is looked up by a number of
// the row (learn.microsoft.com/kusto/query/lookup-operator): the column keeps
// its type, and a row without one has none. The number counts, for each key,
// the rows before that have the value (row_cumsum), the rows of the key
// (row_number restarting with it), or all rows (row_number).

import (
	"maps"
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
	if len(c.orderBefore(x)) == 0 || c.takesLookName() {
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
	c.keylessNote(x)
	step := c.lookNumber(x)
	name := lookStream + step
	seq := func(n int) string { return lookSeq + step + "_" + strconv.Itoa(n+1) }

	// The rows are numbered in the order they have: the block restores it by
	// that number, not by the fields of the sort before, which an output may
	// take the name of. The rows of a key stand together.
	position := lookSeq + step + "_0"
	lines := []string{"extend " + position + " = row_number()"}
	if !x.AcrossKeys {
		lines = append(lines, "sort by "+strings.Join(keys, " asc, ")+" asc, "+position+" asc")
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
	c.noteKeptValue(x)
	drop := append([]string{position}, append(seqs, looks...)...)
	return append(lines, "extend "+strings.Join(sets, ", "), "sort by "+position+" asc", "project-away "+strings.Join(drop, ", ")), nil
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

// noteKeptValue says what is not known of a value of another language's
// "rows before": what a column that had a value holds where no row is before.
func (c *speller) noteKeptValue(x *plan.Aggregate) {
	if c.own {
		return
	}
	var kept []string
	for _, a := range x.Aggs {
		if existing(c.w.Query().Root, x)[a.Name] {
			kept = append(kept, a.Name)
		}
	}
	if len(kept) > 0 {
		c.w.Note(x.Span, "assumed-definition", "Where no row before gives a value, %s is left empty; whether streamstats current=f then keeps the value the field already had is not said by its documentation.", strings.Join(kept, ", "))
	}
}

// existing are the columns known to be in the rows that reach the step st of
// p (nil: at its end): those a step before made or named. A step that
// replaces the columns leaves only those it lists.
func existing(p *plan.Pipeline, st plan.Stage) map[string]bool {
	out := map[string]bool{}
	if p == nil {
		return out
	}
	add := func(other map[string]bool) { maps.Copy(out, other) }
	if p.Source != nil {
		for _, sub := range p.Source.Sub {
			add(existing(sub, nil))
		}
	}
	for _, have := range p.Stages {
		// A column that a step reads or sorts by is in the rows.
		for _, name := range plan.StageReads(have) {
			out[name] = true
		}
		if have == st {
			break
		}
		switch x := have.(type) {
		case *plan.Extend:
			for _, set := range x.Sets {
				out[set.Name] = true
			}
		case *plan.Extract:
			for _, name := range x.Names {
				out[name] = true
			}
		case *plan.Expand:
			out[x.Field] = true
		case *plan.Project:
			switch x.Mode {
			case plan.Keep:
				kept := map[string]bool{}
				for _, col := range x.Cols {
					if col.Glob {
						maps.Copy(kept, out)
					} else {
						kept[col.Name] = true
					}
				}
				out = kept
			case plan.Drop, plan.Rename:
				for _, col := range x.Cols {
					if from, ok := col.From.(*plan.Field); ok {
						delete(out, from.Name)
						out[col.Name] = true
					} else if x.Mode == plan.Drop {
						delete(out, col.Name)
					}
				}
			}
		case *plan.Aggregate:
			if x.Scope == plan.PerGroup {
				out = map[string]bool{}
				for _, key := range x.Keys {
					out[key.Name] = true
				}
			}
			for _, agg := range x.Aggs {
				out[agg.Name] = true
			}
		case *plan.Join:
			add(existing(x.Right, nil))
		case *plan.Union:
			for _, branch := range x.Branches {
				add(existing(branch, nil))
			}
		case *plan.Lookup:
			for _, col := range x.Out {
				out[col.Name] = true
			}
		}
	}
	return out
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
