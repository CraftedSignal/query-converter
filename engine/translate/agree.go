package translate

import (
	"slices"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// Agreement of a translated text with its source (Outcome.Agreement).
const (
	Same    = "same"
	Differs = "differs"
)

// Agree says whether text, a query in language target that was written
// elsewhere, is the same query as query in language source, each as its own
// reader reads it. It is the comparison Translate makes of its own result;
// declared are the codes of the notes (plan.Note...) under which the text was
// written. It returns Same, Differs with the first line in which the two
// differ, or "" when they cannot be compared: one of them is unfinished,
// holds several queries, or has a part its reader does not read.
func Agree(source, query, target, text string, declared ...string) (agreement, difference string) {
	q, back := Read(source, query), Read(target, text)
	if !readWhole(q) || !readWhole(back) {
		return "", ""
	}
	notes := make([]plan.Note, len(declared))
	for i, code := range declared {
		notes[i] = plan.Note{Code: code}
	}
	return compare(sourced(q, target), back, nil, notes)
}

// readWhole says that a reader made a plan of all of one query: nothing in it
// is kept as text for a reason that loses meaning, and no further query
// follows.
func readWhole(q *plan.Query) bool {
	if q.Draft {
		return false
	}
	for _, o := range plan.Opaques(q) {
		if o.Reason.Lossy() || o.What == plan.WhatStatement {
			return false
		}
	}
	return true
}

// differenceRunes bounds each line of Outcome.Difference.
const differenceRunes = 400

// compare says whether back, the translated text as the target's own reader
// reads it, is the same query as q without the parts the result carries. A
// difference that a note declares is left out of the comparison and every
// other one counts. It returns "" when the two cannot be compared: a filter
// of which only some conditions are written is in the text and carried.
// Otherwise it returns Same, or Differs with the first line in which the two
// differ.
//
// Seven things are the same on both sides without a note. A text field of
// KQL is never missing, it is empty: a query from or to KQL cannot keep the
// two apart. A source that does not say where the rows without a sort key go
// leaves every place right, and one that asks for the value of any row of a
// group leaves every row right. An order that a query does not state is not
// part of what it asks for (a reader states the order of its language
// wherever a step reads it: a limit, a dedup, a running value), so the
// result may list in an order the rows that its source lists in none; and
// where the rows of the source's language have no order of their own (KQL,
// unordered), it may also say which rows a step takes that the source lets
// take any (plan.CanonBoth). And the field one side reads as the time of
// the event is that field on the other side too: a language without a field
// of its own for it is written with the source's name (Query.TimeField),
// which its reader takes for any other field. And a join of Kusto returns
// "All columns from both tables, including the matching keys", the key of
// the other side under its name with a 1 behind it: a query of another
// language that states a copy of a key under that name, which no step names,
// lists the column that the Kusto query lists by itself
// (plan.Loose.KeyCopies, the lens of the query that is not Kusto's). A fresh
// direct copy of a unique unconditional argumentless group count is that same
// count under its second name, where the output schema is known
// (plan.NormalizeCountCopies).
func compare(q, back *plan.Query, carried []plan.Carried, notes []plan.Note) (agreement, difference string) {
	source, result := without(q, carried), native(back)
	kusto := q.Lang == plan.KQL || back.Lang == plan.KQL
	loose := plan.Loose{Empty: kusto, KeyCopies: q.Lang == plan.KQL && back.Lang != plan.KQL, Nulls: !placesNulls(source), AnyRow: takesAnyRow(source), AnyOrder: unordered(q.Lang), Unordered: unordered(q.Lang) && !ordered(source) && limits(source)}
	if back.TimeField != "" {
		plan.Finish(source, back.TimeField)
	}
	if q.TimeField != "" {
		plan.Finish(result, q.TimeField)
	}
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
		case plan.NoteRegexDialect:
			loose.Dialect = true
		case plan.NoteColumnName:
			loose.Names = true
		case plan.NoteTimeFormat:
			loose.Format = true
		case plan.NoteEventText:
			loose.EventText = true
		case plan.NoteFunctionNuance:
			loose.Nuance = true
		case plan.NoteFlatLists:
			loose.Lists = true
		case plan.NoteGroupCount:
			loose.Counted = true
		case plan.NoteListOrder:
			loose.Listed = true
		case plan.NoteGroupLimit:
			loose.GroupLimit = true
		}
	}
	// What the result may add is no leave to drop the same from the source:
	// a count it asks for, the order in which it finds the row with the
	// greatest value. And the copy of a key is left out of the query that
	// is not Kusto's, here the source where the result is Kusto's.
	asked := loose
	asked.Counted = false
	asked.Unordered = false
	asked.KeyCopies = back.Lang == plan.KQL && q.Lang != plan.KQL
	want, got := plan.CanonBoth(source, result, asked, loose)
	if want == got {
		return Same, ""
	}
	return Differs, firstDifference(want, got)
}

// placesNulls reports whether a query says, for one of its sort keys, where
// the rows without that key go. The row with the greatest or the smallest
// value says it too: a row without the value is never the one.
func placesNulls(q *plan.Query) bool {
	for _, p := range plan.Pipelines(q) {
		for _, st := range p.Stages {
			var keys []plan.SortKey
			switch x := st.(type) {
			case *plan.Sort:
				keys = x.Keys
			case *plan.Top:
				keys = x.Keys
			case *plan.Aggregate:
				if findsRow(x) {
					return true
				}
			}
			for _, key := range keys {
				if key.Nulls != plan.NullsDefault {
					return true
				}
			}
		}
	}
	return false
}

// takesAnyRow reports whether a query asks for the value of any row of a
// group.
func takesAnyRow(q *plan.Query) bool {
	for _, p := range plan.Pipelines(q) {
		for _, st := range p.Stages {
			if agg, ok := st.(*plan.Aggregate); ok {
				for _, a := range agg.Aggs {
					if a.Fn == plan.AggAny {
						return true
					}
				}
			}
		}
	}
	return false
}

// unordered reports whether the rows of a query in a language come in no
// order until the query sorts them, so that a limit keeps any rows. KQL says
// so of take: "There is no guarantee which records are returned, unless the
// source data is sorted." The other languages list events in an order of
// their own (SPL the latest first, EQL the earliest), and a limit there
// keeps the first of that order.
func unordered(lang string) bool { return lang == plan.KQL }

// ordered reports whether a query states an order of rows anywhere: it
// sorts, keeps the first rows of a sort or keeps the last rows, or it finds
// the row with the greatest or the smallest value of all rows, which is the
// first row of an order (the canonical form writes it so).
func ordered(q *plan.Query) bool {
	for _, p := range plan.Pipelines(q) {
		for _, st := range p.Stages {
			switch x := st.(type) {
			case *plan.Sort, *plan.Top:
				return true
			case *plan.Limit:
				if x.Tail {
					return true
				}
			case *plan.Aggregate:
				if len(x.Keys) == 0 && findsRow(x) {
					return true
				}
			}
		}
	}
	return false
}

// findsRow reports whether an aggregation asks for the row with the greatest
// or the smallest value.
func findsRow(agg *plan.Aggregate) bool {
	return slices.ContainsFunc(agg.Aggs, func(a plan.Agg) bool { return a.Fn == plan.AggArgMax || a.Fn == plan.AggArgMin })
}

// limits reports whether a query keeps only so many rows somewhere.
func limits(q *plan.Query) bool {
	for _, p := range plan.Pipelines(q) {
		for _, st := range p.Stages {
			if _, ok := st.(*plan.Limit); ok {
				return true
			}
		}
	}
	return false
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

// without returns a copy of q without the parts that are carried as text: a
// binding nothing could put in place (and with it the data of a query that
// starts from it), a step, one condition of a filter, a data source the model
// does not describe.
func without(q *plan.Query, carried []plan.Carried) *plan.Query {
	// A binding kept as text is not the steps of a query that has them in
	// place: a language without bindings gets them written where they are
	// read (plan.InlineLets, as every writer does), and each step there is
	// written or carried by itself.
	bound := map[plan.Span]bool{}
	for _, let := range q.Lets {
		bound[let.Span] = true
	}
	// A carried data source, comment or metadata block takes no step with it:
	// the source of an SPL tstats has the place of the whole step.
	at := func(span plan.Span, source, binding bool) bool {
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
			if bound[c.Span] && !binding {
				continue
			}
			if c.Span == span || c.Holds(span) {
				return true
			}
		}
		return false
	}
	held := func(span plan.Span) bool { return at(span, false, false) }
	out := plan.Copy(plan.InlineLets(q).Query)
	var lets []*plan.Let
	gone := map[string]bool{}
	for _, let := range out.Lets {
		if at(let.Span, false, true) {
			gone[let.Name] = true
		} else {
			lets = append(lets, let)
		}
	}
	out.Lets = lets
	for _, p := range plan.Pipelines(out) {
		// A source that is kept as text is the result's placeholder, with
		// everything it starts from: the rows of other queries too.
		if s := p.Source; s != nil && (s.Origin != nil && at(s.Origin.Span, true, false) || at(s.Span, true, false)) {
			p.Source = &plan.Source{Kind: plan.SourceNone}
		}
		// A binding that is carried is data the result does not describe:
		// the query that reads it starts from the result's placeholder.
		if s := p.Source; s != nil && s.Kind == plan.SourceLet && len(s.Names) == 1 && gone[s.Names[0]] {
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
	out := plan.Copy(q)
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
