package plan

// Present reports whether every row that reaches stages[i] is known to have
// a value in the named field: an earlier filter requires one, and no step in
// between changes the field or brings in rows the filter did not see.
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
		case *Project:
			if st.Mode == Keep && keeps(st, name) {
				continue
			}
			if !untouched(st, name) {
				return false
			}
		default:
			if !untouched(st, name) {
				return false
			}
		}
	}
	return false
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
