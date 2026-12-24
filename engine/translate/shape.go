package translate

import (
	"github.com/craftedsignal/query-converter/engine/plan"
)

// The shape of the result. A step that only lists, names, reorders or
// computes columns, or orders the rows, decides which columns the reader of
// the result sees and in which order. It never decides which events match. A
// target that returns the matching events as they are (plan.ReturnsEvents)
// and has no words for such a step loses no event by leaving it out: the step
// is kept as text with the reason Display, and the note NoteResultShape says
// so.
//
// A computed column is shape only when it comes from the fields of its own
// row by functions the plan knows (plan.Derived): the target returns those
// fields, so the value can be had from the result. A random number or a
// function of the source language is a value the result does not hold.
//
// A step is shape only when no step after it hangs on it:
//
//   - A step that sets or computes columns: every step after it that is not
//     shape kept as text is a test, an order, a limit or a list of columns
//     that reads only fields the step left as they were (plan.Untouched): no
//     column it makes, and none it removes. Any other step (an aggregation,
//     a join, a search of every column) may read them or the set of columns.
//   - A step that orders the rows: nothing after it but shape. An order
//     before a limit decides which rows come out.
//
// The steps of a sub-query are never shape: its columns are what the outer
// query reads.

// What a result says whose shaping steps are kept as text, by what they set.
var shapeNotes = map[string]string{
	shapeColumns:  "The target language returns the matching events with all their fields: the step that sets the columns of the result is kept as text.",
	shapeOrder:    "The target language does not order its results: the step that sorts them is kept as text.",
	shapeComputed: "The target language returns the matching events with all their fields: the step that computes columns from those fields is kept as text.",
}

// shapeSeveral is the note for steps of more than one kind.
const shapeSeveral = "The target language returns the matching events as they are: the steps that set, compute or order the columns of the result are kept as text."

// Names of the kinds of shape, as the What of the kept step.
const (
	shapeColumns  = "columns"
	shapeOrder    = "order"
	shapeComputed = "computed"
)

// shapeAtEnd returns q with the result-shaping steps that the target could
// not write kept as text, and the note that says so, at the place of the
// first of them. carried is what the target's writer carried of q: only a
// step it carried for a lossy reason, alone, is taken. ok is false when there
// is none, and for a target that shapes its results itself
// (plan.ReturnsEvents).
func shapeAtEnd(q *plan.Query, target string, carried []plan.Carried) (shaped *plan.Query, note plan.Note, ok bool) {
	if q == nil || q.Root == nil || !plan.ReturnsEvents(target) {
		return q, plan.Note{}, false
	}
	var at plan.Span
	kept := map[string]bool{}
	groups := plan.Groups(q.Root.Stages)
	// after holds the steps behind the one looked at that are not shape kept
	// as text: the steps the target writes and the ones that are lost. tail
	// says that all of them only shape the result.
	var after [][]plan.Stage
	tail := true
	for i := len(groups) - 1; i >= 0; i-- {
		if keptAsText(groups[i]) {
			continue
		}
		what, shapes := shapeOf(groups[i])
		span := groups[i][0].Pos()
		lost := !span.Empty() && span.End <= len(q.Text) && lostAlone(carried, span)
		if shapes && lost && (what == shapeOrder && tail || what != shapeOrder && free(groups[i], after)) {
			groups[i] = []plan.Stage{&plan.Opaque{Span: span, Lang: q.Lang, Text: q.Text[span.Start:span.End], Reason: plan.Display, What: what}}
			at = span
			kept[what] = true
			continue
		}
		after = append(after, groups[i])
		tail = tail && shapes
	}
	if len(kept) == 0 {
		return q, plan.Note{}, false
	}
	said := shapeSeveral
	if len(kept) == 1 {
		for what := range kept {
			said = shapeNotes[what]
		}
	}
	root := *q.Root
	root.Stages = nil
	for _, group := range groups {
		root.Stages = append(root.Stages, group...)
	}
	out := *q
	out.Root = &root
	return &out, plan.Notef(at, plan.NoteResultShape, "%s", said), true
}

// shapeOf reports whether the stages of one source step only shape the
// result, and names the kind: a list of columns, columns computed from the
// row's own fields, or an order of the rows.
func shapeOf(group []plan.Stage) (what string, ok bool) {
	kinds := map[string]bool{}
	for _, st := range group {
		switch x := st.(type) {
		case *plan.Project:
			kinds[shapeColumns] = true
			for _, col := range x.Cols {
				kinds[shapeComputed] = kinds[shapeComputed] || computed(col.From)
			}
		case *plan.Extend:
			for _, set := range x.Sets {
				kinds[valueKind(set.Value)] = true
			}
		case *plan.Sort:
			kinds[shapeOrder] = true
		default:
			return "", false
		}
		if kinds[shapeComputed] && !plan.Derived(st) {
			return "", false
		}
	}
	for _, what := range []string{shapeComputed, shapeColumns, shapeOrder} {
		if kinds[what] {
			return what, true
		}
	}
	return "", false
}

// computed reports whether the value of a column is more than a field: nil is
// the field of the column's own name.
func computed(value plan.Expr) bool {
	switch value.(type) {
	case nil, *plan.Field, *plan.EventTime:
		return false
	}
	return true
}

// valueKind is the kind of shape of a step that sets a column to value.
func valueKind(value plan.Expr) string {
	if computed(value) {
		return shapeComputed
	}
	return shapeColumns
}

// free reports whether no step in after hangs on what group does to the
// columns: each is a test, an order, a limit or a list of columns that reads
// only fields the steps of group left as they were.
func free(group []plan.Stage, after [][]plan.Stage) bool {
	for _, later := range after {
		for _, st := range later {
			switch st.(type) {
			case *plan.Filter, *plan.Sort, *plan.Limit, *plan.Project:
			default:
				return false
			}
			if !plan.Untouched(group, st) {
				return false
			}
		}
	}
	return true
}

// keptAsText reports whether a step is text that is kept for a reason that
// loses nothing (a comment, a chart): it changes no row either.
func keptAsText(group []plan.Stage) bool {
	if len(group) != 1 {
		return false
	}
	o, ok := group[0].(*plan.Opaque)
	return ok && !o.Reason.Lossy()
}

// lostAlone reports whether the writer carried exactly the step at span, for
// a lossy reason.
func lostAlone(carried []plan.Carried, span plan.Span) bool {
	for _, c := range carried {
		if c.Span == span && c.Reason.Lossy() {
			return true
		}
	}
	return false
}
