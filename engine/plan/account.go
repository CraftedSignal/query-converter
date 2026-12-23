package plan

import (
	"fmt"
	"sort"
	"strings"
)

// separators are the characters between accounting units that belong to no
// unit: the pipe between steps and the semicolon after a statement.
var separators = map[string]string{KQL: "|;", SPL: "|", EQL: "|", LEQL: "", FQL: "|", Sigma: ""}

// Units returns the spans of the accounting units of q: every block, every
// skipped header, every let, the data source and every top-level stage. Stages of one source step
// share a span and count once.
func Units(q *Query) []Span {
	var out []Span
	add := func(s Span) {
		if s.Empty() {
			return
		}
		for _, have := range out {
			if have == s {
				return
			}
		}
		out = append(out, s)
	}
	for _, block := range q.Blocks {
		add(block.Span)
	}
	for _, span := range q.Skipped {
		add(span)
	}
	for _, let := range q.Lets {
		add(let.Span)
	}
	if q.Root != nil {
		if q.Root.Source != nil {
			add(q.Root.Source.Span)
			if q.Root.Source.Origin != nil {
				add(q.Root.Source.Origin.Span)
			}
		}
		for _, st := range q.Root.Stages {
			add(st.Pos())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

// Coverage checks the reader's side of "nothing lost": every unit span lies
// inside the text, and every byte outside all units is white space or a step
// separator of the language. It returns nil when the query accounts for its
// whole text.
func Coverage(q *Query) error {
	if q.Root == nil {
		return fmt.Errorf("plan has no root pipeline")
	}
	owned := make([]bool, len(q.Text))
	for _, unit := range Units(q) {
		if unit.Start < 0 || unit.End > len(q.Text) {
			return fmt.Errorf("unit span %d:%d is outside the text (%d bytes)", unit.Start, unit.End, len(q.Text))
		}
		for i := unit.Start; i < unit.End; i++ {
			owned[i] = true
		}
	}
	seps := separators[q.Lang]
	for i := 0; i < len(q.Text); i++ {
		if owned[i] {
			continue
		}
		c := q.Text[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == 0xA0 || c == 0xC2 || strings.IndexByte(seps, c) >= 0 {
			continue
		}
		end := i + 24
		if end > len(q.Text) {
			end = len(q.Text)
		}
		return fmt.Errorf("byte %d is owned by no part of the plan: %q", i, q.Text[i:end])
	}
	return nil
}

// Opaques returns every opaque node of q that a writer must account for:
// blocks, unread lets, the source origin and opaque stages of the root
// pipeline, in source order.
func Opaques(q *Query) []*Opaque {
	var out []*Opaque
	out = append(out, q.Blocks...)
	for _, let := range q.Lets {
		if let.Opaque != nil {
			out = append(out, let.Opaque)
		}
	}
	if q.Root != nil {
		if q.Root.Source != nil && q.Root.Source.Origin != nil {
			out = append(out, q.Root.Source.Origin)
		}
		for _, st := range q.Root.Stages {
			if o, ok := st.(*Opaque); ok {
				out = append(out, o)
			}
		}
	}
	return out
}
