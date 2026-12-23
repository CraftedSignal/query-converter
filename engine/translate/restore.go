package translate

import (
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Frame is a query in a language that holds one test and nothing else: the
// text of the test goes between Before and After, and reading the whole gives
// a placeholder source and one filter.
type Frame struct{ Before, After string }

// sourced puts a carried data source back when the target is the language it
// was written in. It does so only where nothing has to be guessed: the query
// reads one placeholder and nothing else, and one data source is carried,
// without the name of a placeholder. Otherwise q is returned as it is.
func sourced(q *plan.Query, target string) *plan.Query {
	at := -1
	for i, block := range q.Blocks {
		if !block.Carrier || block.Reason != plan.DataSource {
			continue
		}
		if at >= 0 {
			return q
		}
		at = i
	}
	if at < 0 || q.Blocks[at].Lang != target || q.Blocks[at].What != "" {
		return q
	}
	sources := 0
	for _, p := range plan.Pipelines(q) {
		if p.Source != nil {
			sources++
		}
	}
	old := q.Root.Source
	if sources != 1 || old.Kind != plan.SourceNone || old.Origin != nil {
		return q
	}
	block := q.Blocks[at]
	work, root := *q, *q.Root
	root.Source = &plan.Source{Span: old.Span, Kind: plan.SourceNamed,
		Origin: &plan.Opaque{Span: block.Span, Lang: block.Lang, Text: block.Text, Reason: plan.DataSource}}
	work.Root = &root
	work.Blocks = append(append([]*plan.Opaque(nil), q.Blocks[:at]...), q.Blocks[at+1:]...)
	return &work
}

// timeTest reads a carried time range in its own language. It returns nil
// unless the text reads, alone, as tests that limit the time of the event and
// nothing else; name is the field the text uses for that time.
func timeTest(o *plan.Opaque) (f *plan.Filter, name string) {
	for _, frame := range languages[o.Lang].Frames {
		mini := Read(o.Lang, frame.Before+o.Text+frame.After)
		if mini.Draft || len(mini.Lets) > 0 || len(mini.Blocks) > 0 || len(mini.Notes) > 0 || len(mini.Root.Stages) != 1 {
			continue
		}
		if s := mini.Root.Source; s.Kind != plan.SourceNone || s.Origin != nil {
			continue
		}
		test, ok := mini.Root.Stages[0].(*plan.Filter)
		if !ok || !plan.TimeBound(test.Cond) {
			continue
		}
		return &plan.Filter{Span: o.Span, Cond: plan.At(test.Cond, o.Span)}, mini.TimeField
	}
	return nil, ""
}

// revived turns the carried time ranges of q back into filters, for a target
// that has words for a time range. A filter goes to the start of the query
// when it keeps the same rows there, as a time range of the search does; a
// carried part that cannot be read alone stays as it is. It also returns the
// places of the parts it read.
func revived(q *plan.Query, target string) (*plan.Query, []plan.Span) {
	if plan.TimeBeside(target) {
		return q, nil
	}
	var places []plan.Span
	var first, rest []plan.Stage
	field := q.TimeField
	for _, st := range q.Root.Stages {
		o, ok := st.(*plan.Opaque)
		if !ok || !o.Carrier || o.Reason != plan.TimeRange || o.Span.Empty() {
			rest = append(rest, st)
			continue
		}
		f, name := timeTest(o)
		if f == nil {
			rest = append(rest, st)
			continue
		}
		places = append(places, o.Span)
		if field == "" {
			field = name
		}
		if plan.Commutes(f, rest) {
			first = append(first, f)
		} else {
			rest = append(rest, f)
		}
	}
	if len(places) == 0 {
		return q, nil
	}
	work, root := *q, *q.Root
	root.Stages = append(first, rest...)
	work.Root, work.TimeField = &root, field
	return &work, places
}

// lands reports whether a part that is lost holds one of the places.
func lands(carried []plan.Carried, places []plan.Span) bool {
	for _, c := range carried {
		if !c.Reason.Lossy() {
			continue
		}
		for _, place := range places {
			if c.Span == place || c.Holds(place) {
				return true
			}
		}
	}
	return false
}

// once drops a note that says the same about the same place as an earlier one.
func once(notes []plan.Note) []plan.Note {
	seen := map[plan.Note]bool{}
	var out []plan.Note
	for _, note := range notes {
		if !seen[note] {
			seen[note] = true
			out = append(out, note)
		}
	}
	return out
}
