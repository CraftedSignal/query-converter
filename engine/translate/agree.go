package translate

import (
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// Agreement of a translated text with its source (Outcome.Agreement).
const (
	Same    = "same"
	Differs = "differs"
)

// differenceRunes bounds each line of Outcome.Difference.
const differenceRunes = 400

// compare says whether back, the translated text as the target's own reader
// reads it, is the same query as q without the parts the result carries. A
// difference that a note declares is left out of the comparison and every
// other one counts. It returns "" when the two cannot be compared: a filter
// of which only some conditions are written is in the text and carried.
// Otherwise it returns Same, or Differs with the first line in which the two
// differ.
func compare(q, back *plan.Query, carried []plan.Carried, notes []plan.Note) (agreement, difference string) {
	// A text field of KQL is never missing, it is empty: a query from or to
	// KQL cannot keep the two apart.
	loose := plan.Loose{Empty: q.Lang == plan.KQL || back.Lang == plan.KQL}
	for _, note := range notes {
		switch note.Code {
		case plan.NoteMissingCondition:
			return "", ""
		case plan.NoteTermMatch:
			loose.Terms = true
		case plan.NoteCaseSensitivity:
			loose.Case = true
		case plan.NoteMissingValues:
			loose.Missing = true
		case plan.NoteRowOrder, plan.NoteAssignmentOrder:
			loose.Order = true
		}
	}
	want := plan.Canon(without(q, carried), loose)
	got := plan.Canon(native(back), loose)
	if want == got {
		return Same, ""
	}
	return Differs, firstDifference(want, got)
}

// firstDifference shows the first line in which two texts differ.
func firstDifference(want, got string) string {
	a, b := strings.Split(want, "\n"), strings.Split(got, "\n")
	line := func(lines []string, i int) string {
		if i >= len(lines) || lines[i] == "" {
			return "(nothing)"
		}
		if runes := []rune(lines[i]); len(runes) > differenceRunes {
			return string(runes[:differenceRunes]) + "…"
		}
		return lines[i]
	}
	for i := 0; i < len(a) || i < len(b); i++ {
		if i >= len(a) || i >= len(b) || a[i] != b[i] {
			return "source: " + line(a, i) + "\nresult: " + line(b, i)
		}
	}
	return ""
}

// copied returns a deep copy of q: its bindings and every pipeline in it.
func copied(q *plan.Query) *plan.Query {
	same := func(e plan.Expr) plan.Expr { return e }
	out := *q
	out.Root = plan.MapPipeline(q.Root, same)
	out.Lets = make([]*plan.Let, len(q.Lets))
	for i, let := range q.Lets {
		l := *let
		l.Value = plan.Map(let.Value, same)
		l.Table = plan.MapPipeline(let.Table, same)
		out.Lets[i] = &l
	}
	return &out
}

// without returns a copy of q without the parts that are carried as text: a
// binding, a step, one condition of a filter, a data source the model does
// not describe.
func without(q *plan.Query, carried []plan.Carried) *plan.Query {
	// A carried data source, comment or metadata block takes no step with it:
	// the source of an SPL tstats has the place of the whole step.
	at := func(span plan.Span, source bool) bool {
		if span.Empty() {
			return false
		}
		for _, c := range carried {
			switch c.Reason {
			case plan.Comment, plan.Metadata:
				continue
			case plan.DataSource:
				if !source {
					continue
				}
			}
			if c.Span == span || c.Holds(span) {
				return true
			}
		}
		return false
	}
	held := func(span plan.Span) bool { return at(span, false) }
	out := copied(q)
	var lets []*plan.Let
	for _, let := range out.Lets {
		if !held(let.Span) {
			lets = append(lets, let)
		}
	}
	out.Lets = lets
	for _, p := range plan.Pipelines(out) {
		if s := p.Source; s != nil && s.Origin != nil && (at(s.Origin.Span, true) || at(s.Span, true)) {
			p.Source = &plan.Source{Kind: plan.SourceNone}
		}
		var stages []plan.Stage
		for _, st := range p.Stages {
			if held(st.Pos()) {
				continue
			}
			if f, ok := st.(*plan.Filter); ok {
				var items []plan.Expr
				for _, item := range conditions(f.Cond) {
					if !held(item.Pos()) {
						items = append(items, item)
					}
				}
				if len(items) == 0 {
					continue
				}
				f.Cond = plan.AndOf(items...)
			}
			stages = append(stages, st)
		}
		p.Stages = stages
	}
	return out
}

// conditions returns the tests a condition joins with "and".
func conditions(e plan.Expr) []plan.Expr {
	and, ok := e.(*plan.And)
	if !ok {
		return []plan.Expr{e}
	}
	var out []plan.Expr
	for _, item := range and.Items {
		out = append(out, conditions(item)...)
	}
	return out
}

// native returns a copy of q, a plan read from translated text, without the
// carried parts its reader decoded.
func native(q *plan.Query) *plan.Query {
	out := copied(q)
	var lets []*plan.Let
	for _, let := range out.Lets {
		if let.Opaque == nil || !let.Opaque.Carrier {
			lets = append(lets, let)
		}
	}
	out.Lets = lets
	for _, p := range plan.Pipelines(out) {
		if s := p.Source; s != nil && s.Origin != nil && s.Origin.Carrier {
			p.Source = &plan.Source{Kind: plan.SourceNone}
		}
		var stages []plan.Stage
		for _, st := range p.Stages {
			if o, ok := st.(*plan.Opaque); ok && o.Carrier {
				continue
			}
			stages = append(stages, st)
		}
		p.Stages = stages
	}
	return out
}
