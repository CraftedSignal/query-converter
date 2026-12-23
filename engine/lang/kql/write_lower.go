package kql

import "github.com/craftedsignal/query-converter/engine/plan"

// The shapes that read_lower.go gives for a Kusto function are written back as
// that function.

// binAt writes bin(v - fixed, size) + fixed as bin_at(v, size, fixed).
func (c *speller) binAt(x *plan.Arith) (frag, bool) {
	bin, ok := x.L.(*plan.Call)
	if !ok || x.Op != "+" || bin.Fn != plan.FnBin || len(bin.Args) != 2 {
		return frag{}, false
	}
	offset, ok := bin.Args[0].(*plan.Arith)
	if !ok || offset.Op != "-" || plan.DumpExpr(offset.R) != plan.DumpExpr(x.R) {
		return frag{}, false
	}
	return invoke("bin_at", c.value(offset.L), c.value(bin.Args[1]), c.value(x.R)), true
}

// weekSpan writes day_of_week(t) * 1d as dayofweek(t).
func (c *speller) weekSpan(x *plan.Arith) (frag, bool) {
	day, ok := x.L.(*plan.Call)
	if !ok || x.Op != "*" || !isSpan1(x.R, spanDay) || day.Fn != plan.FnDayOfWeek || len(day.Args) != 1 {
		return frag{}, false
	}
	return invoke("dayofweek", c.value(day.Args[0])), true
}

// optionalColumn writes coalesce(optional field, default) as column_ifexists.
func (c *speller) optionalColumn(x *plan.Call) (frag, bool) {
	if x.Fn != plan.FnCoalesce || len(x.Args) != 2 {
		return frag{}, false
	}
	field, ok := x.Args[0].(*plan.Field)
	if !ok || !field.Optional {
		return frag{}, false
	}
	return invoke("column_ifexists", quote(field.Name), c.value(x.Args[1])), true
}

// splitPart writes the slice of one position of a split as split(s, d, i).
func (c *speller) splitPart(x *plan.Call) (frag, bool) {
	if x.Fn != plan.FnArraySlice || len(x.Args) != 3 {
		return frag{}, false
	}
	split, ok := x.Args[0].(*plan.Call)
	at, isLit := x.Args[1].(*plan.Lit)
	if !ok || !isLit || at.Kind != plan.Int || split.Fn != plan.FnSplit || len(split.Args) != 2 || plan.DumpExpr(at) != plan.DumpExpr(x.Args[2]) || at.Text[0] == '-' {
		return frag{}, false
	}
	return invoke("split", c.value(split.Args[0]), c.value(split.Args[1]), at.Text), true
}
