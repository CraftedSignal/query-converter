package plan

// Present reports whether every row that reaches stages[i] is known to have
// a value in the named field: an earlier filter requires one, and no step in
// between changes the field or brings in rows the filter did not see. The
// time of the event (TimeName) has a value from the start, and so has a count
// after the aggregation that computes it.
//
// Writers use it where languages differ on rows without a value: a group-by
// key that is Present needs no guard, whatever the two languages do with a
// missing key.
func Present(stages []Stage, i int, name string) bool {
	for j := min(i, len(stages)) - 1; j >= 0; j-- {
		switch st := stages[j].(type) {
		case *Filter:
			if requires(st.Cond, name) {
				return true
			}
		case *Sort, *Limit, *Top, *Dedup:
			// These only drop or reorder rows.
		case *Extend:
			for k := len(st.Sets) - 1; k >= 0; k-- {
				if st.Sets[k].Name == name {
					// With an order, an earlier assignment of the same step
					// could change what the value reads.
					return !st.Sequential && valuePresent(stages, j, st.Sets[k].Value)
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
				if a.Name == name {
					// A count is a number for every row of the result.
					return a.Fn == AggCount || a.Fn == AggDCount
				}
			}
			return false
		default:
			if !untouched(st, name) {
				return false
			}
		}
	}
	return name == TimeName
}

// valuePresent reports whether a computed value is known for every row that
// reaches stages[i]: a field or the event time that is Present, or a bucket
// of one (rounding keeps a value a value).
func valuePresent(stages []Stage, i int, value Expr) bool {
	switch x := value.(type) {
	case *EventTime:
		return Present(stages, i, TimeName)
	case *Field:
		return Present(stages, i, x.Name)
	case *Call:
		return x.Fn == FnBin && len(x.Args) > 0 && valuePresent(stages, i, x.Args[0])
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
		if defined == name {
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
