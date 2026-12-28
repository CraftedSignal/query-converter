package plan

// AssignmentsConflict reports a later read of a field an earlier assignment
// sets. Such assignments need their original inputs preserved when rendered
// by a language whose assignments execute from left to right.
func AssignmentsConflict(sets []Assign) bool {
	written := map[string]bool{}
	for _, set := range sets {
		for _, name := range Reads(set.Value) {
			if written[name] {
				return true
			}
		}
		written[set.Name] = true
	}
	return false
}

// canonicalColumns composes closed column runs only when their outputs need
// simultaneous input ownership. It is a final semantic form, not a reading
// or writing idiom: temporary input copies do not change output spelling.
func canonicalColumns(stages []Stage) []Stage {
	columnStep := func(st Stage) bool {
		switch x := st.(type) {
		case *Extend:
			return true
		case *Project:
			return x.Mode == Keep
		}
		return false
	}
	var out []Stage
	for start := 0; start < len(stages); {
		end := start
		for end < len(stages) && columnStep(stages[end]) {
			end++
		}
		if end == start {
			out = append(out, stages[start])
			start++
			continue
		}
		if projection, ok := composedProjection(stages[start:end]); ok {
			out = append(out, projection)
		} else {
			out = append(out, stages[start:end]...)
		}
		start = end
	}
	return out
}

func composedProjection(stages []Stage) (*Project, bool) {
	out, ok := ComposeProjection(stages)
	if !ok {
		return nil, false
	}
	var sets []Assign
	for _, col := range out.Cols {
		if col.From != nil {
			sets = append(sets, Assign{Name: col.Name, Value: col.From})
		}
	}
	if !AssignmentsConflict(sets) {
		return nil, false
	}
	return out, true
}

// ComposeProjection expresses a closed run of row-local assignments and plain
// column lists in terms of its original input. Sequential assignments read the
// values set before them; simultaneous assignments retain their input values.
// It rejects unknown computations, patterns, duplicate names and removed reads.
func ComposeProjection(stages []Stage) (*Project, bool) {
	last := -1
	for i, st := range stages {
		// Even a computation later discarded must remain where it was if
		// it can depend on something beyond the input row.
		if !Derived(st) {
			return nil, false
		}
		switch x := st.(type) {
		case *Extend:
		case *Project:
			if x.Mode != Keep {
				return nil, false
			}
		default:
			return nil, false
		}
		if list, ok := st.(*Project); ok {
			seen := map[string]bool{}
			for _, col := range list.Cols {
				if col.Name == "" || col.Glob || col.From != nil || seen[col.Name] {
					return nil, false
				}
				seen[col.Name] = true
			}
			last = i
		}
	}
	if last < 0 {
		return nil, false
	}
	list := stages[last].(*Project)
	kept := map[string]bool{}
	for _, col := range list.Cols {
		if kept[col.Name] {
			return nil, false
		}
		kept[col.Name] = true
	}
	for _, st := range stages[last+1:] {
		for _, set := range st.(*Extend).Sets {
			if !kept[set.Name] {
				return nil, false
			}
		}
	}
	columns := newColumns()
	for _, st := range stages {
		if !columns.apply(st) {
			return nil, false
		}
	}
	out := &Project{Span: list.Span, Mode: Keep}
	for _, col := range list.Cols {
		value, changed, ok := columns.read(col.Name)
		if !ok {
			return nil, false
		}
		if changed && DumpExpr(value) != DumpExpr(named(col.Name)) {
			col.From = value
		}
		out.Cols = append(out.Cols, col)
	}
	return out, true
}
