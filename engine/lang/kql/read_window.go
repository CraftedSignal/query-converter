package kql

import "github.com/craftedsignal/query-converter/engine/plan"

// A window function that is the whole value of a column is a running
// aggregation: prev(x) takes the last value of the one row before,
// row_number() and row_cumsum(x) count and add the rows so far.

// window is one assignment read as a running aggregation.
type window struct {
	agg    plan.Agg
	width  string
	before bool
	// keys and across: the row before counts only where it has these keys.
	keys   []plan.Key
	across bool
}

const rowBefore = "1"

// running returns the steps of an extend. Every value of an extend reads the
// input row, so the steps are split only where no value reads a column that
// another assignment of the step sets.
func running(span plan.Span, sets []plan.Assign) []plan.Stage {
	plain := []plan.Stage{&plan.Extend{Span: span, Sets: sets}}
	windows := make([]*window, len(sets))
	found := false
	for i, set := range sets {
		windows[i] = windowOf(set)
		found = found || windows[i] != nil
	}
	if !found {
		return plain
	}
	for i, set := range sets {
		for _, name := range plan.Reads(set.Value) {
			for j, other := range sets {
				if i != j && other.Name == name {
					return plain
				}
			}
		}
	}
	var out []plan.Stage
	var last *window
	for i, set := range sets {
		w := windows[i]
		if w == nil {
			if extend, ok := lastStage(out).(*plan.Extend); ok {
				extend.Sets = append(extend.Sets, set)
			} else {
				out = append(out, &plan.Extend{Span: span, Sets: []plan.Assign{set}})
			}
			continue
		}
		if agg, ok := lastStage(out).(*plan.Aggregate); ok && last.same(w) {
			agg.Aggs = append(agg.Aggs, w.agg)
			continue
		}
		out = append(out, &plan.Aggregate{Span: span, Scope: plan.Running, Window: w.width, SkipCurrent: w.before, AcrossKeys: w.across, Keys: w.keys, Aggs: []plan.Agg{w.agg}, KeepMissing: true})
		last = w
	}
	return out
}

func lastStage(stages []plan.Stage) plan.Stage {
	if len(stages) == 0 {
		return nil
	}
	return stages[len(stages)-1]
}

func (w *window) same(other *window) bool {
	if w.width != other.width || w.before != other.before || w.across != other.across || len(w.keys) != len(other.keys) {
		return false
	}
	for i, key := range w.keys {
		if key.Name != other.keys[i].Name {
			return false
		}
	}
	return true
}

// windowOf returns the running aggregation that an assignment is, or nil.
func windowOf(set plan.Assign) *window {
	call, ok := set.Value.(*plan.Call)
	if !ok {
		return nil
	}
	agg := plan.Agg{Span: set.Span, Name: set.Name, Native: call.Native}
	if x, ok := previous(call); ok {
		agg.Fn, agg.Args = plan.AggLast, []plan.Expr{x}
		return &window{agg: agg, width: rowBefore, before: true}
	}
	switch {
	case call.Fn == "" && call.Native == "row_number" && len(call.Args) == 0:
		agg.Fn = plan.AggCount
		return &window{agg: agg}
	case call.Fn == "" && call.Native == "row_cumsum" && len(call.Args) == 1:
		agg.Fn, agg.Args = plan.AggSum, call.Args
		return &window{agg: agg}
	}
	return sameKeyBefore(set, call)
}

// previous returns x of prev(x) and prev(x, 1).
func previous(e plan.Expr) (plan.Expr, bool) {
	call, ok := e.(*plan.Call)
	if !ok || call.Fn != "" || call.Native != "prev" || len(call.Args) == 0 || len(call.Args) > 2 {
		return nil, false
	}
	if len(call.Args) == 2 {
		if lit, ok := call.Args[1].(*plan.Lit); !ok || lit.Kind != plan.Int || lit.Text != rowBefore {
			return nil, false
		}
	}
	return call.Args[0], true
}

// noValue reports whether e is a null or the empty text, which KQL takes for
// no value.
func noValue(e plan.Expr) bool {
	lit, ok := e.(*plan.Lit)
	return ok && (lit.Kind == plan.Null || lit.Kind == plan.String && lit.Text == "")
}

// sameKeyBefore reads iff(prev(k) == k, prev(x), <no value>), and its form
// with != and the values changed over: the value of the row before among the
// rows that have its keys.
func sameKeyBefore(set plan.Assign, call *plan.Call) *window {
	if call.Fn != plan.FnIf || len(call.Args) != 3 {
		return nil
	}
	then, other := call.Args[1], call.Args[2]
	test := call.Args[0]
	if not, ok := test.(*plan.Not); ok {
		test, then, other = not.X, other, then
	}
	x, ok := previous(then)
	if !ok || !noValue(other) {
		return nil
	}
	var keys []plan.Key
	parts := []plan.Expr{test}
	if and, ok := test.(*plan.And); ok {
		parts = and.Items
	}
	for _, part := range parts {
		name, ok := unchanged(part)
		if ok {
			keys = append(keys, plan.Key{Name: name})
			continue
		}
		// The second half that two compared fields carry: one has a value.
		if _, both := part.(*plan.Or); !both {
			return nil
		}
	}
	if len(keys) == 0 {
		return nil
	}
	return &window{
		agg:   plan.Agg{Span: set.Span, Name: set.Name, Native: "prev", Fn: plan.AggLast, Args: []plan.Expr{x}},
		width: rowBefore, before: true, keys: keys, across: true,
	}
}

// unchanged returns k of prev(k) == k.
func unchanged(e plan.Expr) (string, bool) {
	cmp, ok := e.(*plan.Cmp)
	if !ok || cmp.Op != plan.Eq || cmp.CI {
		return "", false
	}
	left, right := cmp.L, cmp.R
	if _, ok := right.(*plan.Call); ok {
		left, right = right, left
	}
	before, ok := previous(left)
	a, isA := before.(*plan.Field)
	b, isB := right.(*plan.Field)
	if !ok || !isA || !isB || a.Name != b.Name {
		return "", false
	}
	return a.Name, true
}
