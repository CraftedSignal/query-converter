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

// Opaques returns every part of q that is kept as text and that a writer
// must account for: blocks, unread bindings, and in every pipeline at any
// depth (the root, the tables of bindings, join sides, union branches,
// sub-queries) the source origin, the opaque stages and the opaque parts of
// expressions (as Opaque values with the same span and text).
//
// The origin of a source that names a binding of the query is not one: the
// binding itself is the part.
func Opaques(q *Query) []*Opaque {
	var out []*Opaque
	out = append(out, q.Blocks...)
	var consumed map[*Let]struct{}
	for _, let := range q.Lets {
		if let.Expanded {
			consumed = InlineLets(q).consumed
			break
		}
	}
	lets := LetNames(q)
	var pipeline func(p *Pipeline)
	expr := func(e Expr) {
		Walk(e, func(n Expr) {
			if x, ok := n.(*OpaqueExpr); ok {
				out = append(out, &Opaque{Span: x.Span, Lang: x.Lang, Text: x.Text, Reason: x.Reason, What: x.What})
			}
		})
		for _, sub := range exprPipelines(e) {
			pipeline(sub)
		}
	}
	pipeline = func(p *Pipeline) {
		if p == nil {
			return
		}
		if s := p.Source; s != nil {
			binding := s.Kind == SourceLet && len(s.Names) > 0 && lets[s.Names[0]]
			if s.Origin != nil && !binding {
				out = append(out, s.Origin)
			}
			for _, arg := range s.Args {
				expr(arg)
			}
			for _, sub := range s.Sub {
				pipeline(sub)
			}
		}
		for _, st := range p.Stages {
			if o, ok := st.(*Opaque); ok {
				out = append(out, o)
				continue
			}
			for _, e := range StageExprs(st) {
				expr(e)
			}
			switch x := st.(type) {
			case *Join:
				pipeline(x.Right)
			case *Union:
				for _, branch := range x.Branches {
					pipeline(branch)
				}
			case *Lookup:
				pipeline(x.Right)
			case *MvApply:
				pipeline(x.Sub)
			}
		}
	}
	for _, let := range q.Lets {
		if _, ok := consumed[let]; ok {
			continue
		}
		switch {
		case let.Opaque != nil:
			out = append(out, let.Opaque)
		case let.Table != nil:
			pipeline(let.Table)
		default:
			expr(let.Value)
		}
	}
	pipeline(q.Root)
	return out
}

// Pipelines returns every pipeline of q at any depth: the root, the tables of
// bindings, join sides, union branches and sub-queries.
func Pipelines(q *Query) []*Pipeline {
	var out []*Pipeline
	var add func(p *Pipeline)
	add = func(p *Pipeline) {
		if p == nil {
			return
		}
		out = append(out, p)
		if s := p.Source; s != nil {
			for _, arg := range s.Args {
				for _, sub := range exprPipelines(arg) {
					add(sub)
				}
			}
			for _, sub := range s.Sub {
				add(sub)
			}
		}
		for _, st := range p.Stages {
			for _, sub := range SubPipelines(st) {
				add(sub)
			}
		}
	}
	for _, let := range q.Lets {
		add(let.Table)
		for _, sub := range exprPipelines(let.Value) {
			add(sub)
		}
	}
	add(q.Root)
	return out
}
