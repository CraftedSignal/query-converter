package translate

import "github.com/craftedsignal/query-converter/engine/plan"

// The shape of the result. A step at the end of a query that only lists,
// renames or reorders columns, or orders the rows, decides which columns the
// reader of the result sees and in which order. It never decides which events
// match. A target that returns the matching events as they are and has no
// words for such a step loses no event and no value by leaving it out: the
// step is kept as text with the reason Display, and the note NoteResultShape
// says so.
//
// A column that is computed is a value, not shape. So is every step before
// one that changes the rows (an order before a limit, a list before a test),
// and every step of a sub-query: its columns are what the outer query reads.

// What a result says whose shaping steps are kept as text, by what they set.
var shapeNotes = map[string]string{
	shapeColumns:                    "The target language returns the matching events with all their fields: the step that sets the columns of the result is kept as text.",
	shapeOrder:                      "The target language does not order its results: the step that sorts them is kept as text.",
	shapeColumns + "+" + shapeOrder: "The target language returns the matching events as they are: the steps that set the columns and the order of the result are kept as text.",
}

// shapeAtEnd returns q with the result-shaping steps at its end that the
// target could not write kept as text, and the note that says so, at the
// place of the first of them. carried is what the target's writer carried of
// q: only a step it carried for a lossy reason, alone, is taken. ok is false
// when there is none.
func shapeAtEnd(q *plan.Query, carried []plan.Carried) (shaped *plan.Query, note plan.Note, ok bool) {
	if q == nil || q.Root == nil {
		return q, plan.Note{}, false
	}
	var at plan.Span
	kept := map[string]bool{}
	groups := plan.Groups(q.Root.Stages)
	first := len(groups)
	// written: a step after this one is written in the target. It reads the
	// columns under the names they have before it, so a step that gives a
	// column another name cannot be left out before it.
	written := false
	for i := len(groups) - 1; i >= 0; i-- {
		if keptAsText(groups[i]) {
			continue
		}
		what, shapes := shapeOf(groups[i])
		if !shapes {
			break
		}
		span := groups[i][0].Pos()
		if span.Empty() || span.End > len(q.Text) || !lostAlone(carried, span) {
			written = true
			continue
		}
		if written && renames(groups[i]) {
			break
		}
		groups[i] = []plan.Stage{&plan.Opaque{Span: span, Lang: q.Lang, Text: q.Text[span.Start:span.End], Reason: plan.Display, What: what}}
		first, at = i, span
		kept[what] = true
	}
	if first == len(groups) {
		return q, plan.Note{}, false
	}
	said := shapeColumns + "+" + shapeOrder
	switch {
	case !kept[shapeOrder]:
		said = shapeColumns
	case !kept[shapeColumns]:
		said = shapeOrder
	}
	root := *q.Root
	root.Stages = nil
	for _, group := range groups {
		root.Stages = append(root.Stages, group...)
	}
	out := *q
	out.Root = &root
	return &out, plan.Notef(at, plan.NoteResultShape, "%s", shapeNotes[said]), true
}

// Names of the two kinds of shape, as the What of the kept step.
const (
	shapeColumns = "columns"
	shapeOrder   = "order"
)

// shapeOf reports whether the stages of one source step only shape the
// result, and names the kind: a column list without a computed column, or an
// order of the rows.
func shapeOf(group []plan.Stage) (what string, ok bool) {
	for _, st := range group {
		switch x := st.(type) {
		case *plan.Project:
			for _, col := range x.Cols {
				switch col.From.(type) {
				case nil, *plan.Field, *plan.EventTime: // the field, or another name for one
				default:
					return "", false
				}
			}
			if what == "" {
				what = shapeColumns
			}
		case *plan.Sort:
			if what == "" {
				what = shapeOrder
			}
		default:
			return "", false
		}
	}
	return what, what != ""
}

// renames reports whether a column list gives a column another name.
func renames(group []plan.Stage) bool {
	for _, st := range group {
		x, ok := st.(*plan.Project)
		if !ok {
			continue
		}
		for _, col := range x.Cols {
			if from, isField := col.From.(*plan.Field); x.Mode == plan.Rename || col.From != nil && (!isField || from.Name != col.Name) {
				return true
			}
		}
	}
	return false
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
