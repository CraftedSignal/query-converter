package plan

import "slices"

// Present reports whether every row that reaches stages[i] is known to have
// a value in the named field: an earlier filter requires one, and no step in
// between changes the field or brings in rows the filter did not see. The
// time of the event (TimeName) has a value from the start, and so has a count
// after the aggregation that computes it. A key of an aggregation has one in
// every row of the result when the aggregation leaves out the rows without it.
// After a union the rows it adds must have the value too.
//
// Writers use it where languages differ on rows without a value: a group-by
// key that is Present needs no guard, whatever the two languages do with a
// missing key.
func Present(stages []Stage, i int, name string) bool {
	return presentFrom(nil, stages, i, name)
}

// presentAtEnd is Present for the rows a whole pipeline gives.
func presentAtEnd(p *Pipeline, name string) bool {
	return p != nil && presentFrom(p.Source, p.Stages, len(p.Stages), name)
}

// atStart reports whether every row a source gives has a value in the field.
// Events have their time; a union has what all of its parts have. Rows
// written in the query, a binding and a source nobody read are not known to
// have anything. Without a source the rows are events.
func atStart(from *Source, name string) bool {
	if from == nil {
		return name == TimeName
	}
	switch from.Kind {
	case SourceNone, SourceNamed:
		return name == TimeName
	case SourceUnion:
		for _, sub := range from.Sub {
			if !presentAtEnd(sub, name) {
				return false
			}
		}
		return len(from.Sub) > 0
	}
	return false
}

// oneOf lists the aggregates that give one of the values of their group.
var oneOf = map[string]bool{AggMin: true, AggMax: true, AggFirst: true, AggLast: true, AggAny: true}

// presentFrom is Present for the stages of a pipeline that reads from a
// source.
func presentFrom(from *Source, stages []Stage, i int, name string) bool {
	for j := min(i, len(stages)) - 1; j >= 0; j-- {
		switch st := stages[j].(type) {
		case *Filter:
			if requires(st.Cond, name) {
				return true
			}
		case *Sort, *Limit, *Top, *Dedup:
			// These only drop or reorder rows.
		case *Opaque:
			// A step that changes nothing by its definition changes no
			// column and adds no row. Any other text may do either.
			if st.Reason != NoEffect {
				return false
			}
		case *Extend:
			for k := len(st.Sets) - 1; k >= 0; k-- {
				if st.Sets[k].Name == name {
					// With an order, an earlier assignment of the same step
					// could change what the value reads.
					return !st.Sequential && valueFrom(from, stages, j, st.Sets[k].Value)
				}
				if Under(name, st.Sets[k].Name) {
					return false // a member of a column the step makes
				}
			}
		case *Project:
			if st.Mode == Keep && keeps(st, name) {
				continue
			}
			if !untouched(st, name) {
				return false
			}
		case *Aggregate:
			for _, a := range st.Aggs {
				if a.Name == name || slices.Contains(a.Names, name) {
					// A count is a number for every row of the result. Every
					// group has a row: one value of a value that every row
					// had is there too.
					return a.Fn == AggCount || a.Fn == AggDCount ||
						oneOf[a.Fn] && a.Cond == nil && len(a.Args) == 1 && valueFrom(from, stages, j, a.Args[0])
				}
			}
			if st.Scope != PerGroup {
				// The rows stay, each with its own fields.
				continue
			}
			key := -1
			for k := range st.Keys {
				if st.Keys[k].Name == name {
					key = k
				}
			}
			switch {
			case key < 0:
				// Of the rows only the keys and the results are left.
				return false
			case !st.KeepMissing:
				return true
			case st.Keys[key].Value != nil:
				return valueFrom(from, stages, j, st.Keys[key].Value)
			}
			// The key is the field as it was before.
		case *Join:
			switch st.Kind {
			case JoinInner, JoinInnerUnique, JoinLeftOuter, JoinLeftSemi, JoinLeftAnti:
				// Every row is a row of the left side with its own fields.
				continue
			}
			return false
		case *Union:
			// The rows before the union are among its rows, with the rows
			// of every branch.
			for _, branch := range st.Branches {
				if !presentAtEnd(branch, name) {
					return false
				}
			}
		default:
			if !untouched(st, name) {
				return false
			}
		}
	}
	return atStart(from, name)
}

// valuePresent reports whether a computed value is known for every row that
// reaches stages[i]: a field or the event time that is Present, or a bucket
// of one (rounding keeps a value a value).
func valuePresent(stages []Stage, i int, value Expr) bool {
	return valueFrom(nil, stages, i, value)
}

// valueFrom is valuePresent for the stages of a pipeline that reads from a
// source.
func valueFrom(from *Source, stages []Stage, i int, value Expr) bool {
	switch x := value.(type) {
	case *EventTime:
		return presentFrom(from, stages, i, TimeName)
	case *Field:
		return presentFrom(from, stages, i, x.Name)
	case *Call:
		return x.Fn == FnBin && len(x.Args) > 0 && valueFrom(from, stages, i, x.Args[0])
	}
	return false
}

// KeysPresent reports whether every key of the aggregation at stages[i] is
// known to have a value in every row that reaches it. Then the languages'
// different rules for rows without a key give the same groups.
func KeysPresent(stages []Stage, i int) bool {
	agg, ok := stages[i].(*Aggregate)
	if !ok {
		return false
	}
	for _, key := range agg.Keys {
		if key.Value == nil && !Present(stages, i, key.Name) {
			return false
		}
		if key.Value != nil && !valuePresent(stages, i, key.Value) {
			return false
		}
	}
	return true
}

// keeps reports whether a keep list passes the field through unchanged.
func keeps(p *Project, name string) bool {
	for _, col := range p.Cols {
		if col.Name == name && col.From == nil && !col.Glob {
			return true
		}
	}
	return false
}

// untouched reports whether a stage leaves the field and the set of rows as
// a filter before it saw them, up to dropping rows.
func untouched(st Stage, name string) bool {
	names, all := Defines(st)
	if all {
		return false
	}
	for _, defined := range names {
		if Under(name, defined) {
			return false
		}
	}
	return true
}

// requires reports whether cond can only be true for a row in which the
// field has a value.
func requires(cond Expr, name string) bool {
	reads := func(test Expr) bool {
		fields, _ := plainOperands(test)
		for _, f := range fields {
			if f == name {
				return true
			}
		}
		return false
	}
	switch x := cond.(type) {
	case *And:
		for _, item := range x.Items {
			if requires(item, name) {
				return true
			}
		}
		return false
	case *Or:
		for _, item := range x.Items {
			if !requires(item, name) {
				return false
			}
		}
		return len(x.Items) > 0
	case *Not:
		switch inner := x.X.(type) {
		case *IsNull:
			f, ok := inner.X.(*Field)
			return ok && f.Name == name
		case *IsEmpty:
			f, ok := inner.X.(*Field)
			return ok && f.Name == name
		}
		// A strict negation needs every field it reads; a plain one holds
		// on a missing field.
		return x.Strict && reads(x.X)
	case *Cmp, *Match, *In:
		// A positive test is false on a missing operand.
		return reads(cond)
	}
	return false
}
