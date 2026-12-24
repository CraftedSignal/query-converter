package spl

import (
	"regexp"
	"slices"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// transactionSpan is a length of time as transaction takes it.
var transactionSpan = regexp.MustCompile(`^[0-9]+[smhd]$`)

// transaction reads the one form that says an event is followed by another:
// startswith and endswith as tests, with at most a span. Every other
// transaction stays text.
func (c *command) transaction() ([]plan.Stage, error) {
	seq := &plan.Sequence{Span: c.span, Ordered: true}
	var start, end plan.Expr
	for i := 0; i < len(c.toks); i++ {
		t := c.toks[i]
		if t.op(",") {
			continue
		}
		if i+2 >= len(c.toks) || !c.toks[i+1].op("=") {
			if !isName(t) {
				return nil, errNotMapped
			}
			if !slices.Contains(seq.By, t.name()) {
				seq.By = append(seq.By, t.name())
			}
			continue
		}
		switch value := c.toks[i+2]; {
		case t.word("maxspan") && transactionSpan.MatchString(value.text):
			seq.MaxSpan = &plan.Lit{Span: span(value), Kind: plan.Duration, Text: value.text}
			i += 2
		case (t.word("startswith") || t.word("endswith")) && value.word("eval") && i+3 < len(c.toks) && c.toks[i+3].op("("):
			last := closing(c.toks, i+3)
			if last < 0 {
				return nil, errNotMapped
			}
			cond, ok := c.r.condition(c.toks[i+3].end, c.toks[last].start)
			if !ok {
				return nil, errNotMapped
			}
			if t.word("startswith") {
				start = cond
			} else {
				end = cond
			}
			i = last
		default:
			return nil, errNotMapped
		}
	}
	if start == nil || end == nil {
		return nil, errNotMapped
	}
	seq.Steps = []plan.SeqStep{{Cond: start}, {Cond: end}}
	c.r.sequences[seq] = c.opaque(plan.NotMapped, c.name)
	return []plan.Stage{seq}, nil
}

// condition reads the text between two offsets as a test of eval.
func (r *reader) condition(from, to int) (plan.Expr, bool) {
	toks, ok := lexEval(r.masked, from, to)
	if !ok || len(toks) == 0 {
		return nil, false
	}
	n, err := r.parseEval(toks)
	if err != nil {
		return nil, false
	}
	return plan.Simplify(r.truth(n).T), true
}

// sequences joins a transaction with the filters around it that select its
// events. One that a later step reads from stays text: a sequence has none of
// the fields a transaction adds.
func (r *reader) joinedSequences(stages []plan.Stage) []plan.Stage {
	for i := 0; i < len(stages); i++ {
		seq, ok := stages[i].(*plan.Sequence)
		if !ok || r.sequences[seq] == nil {
			continue
		}
		rest, end := stages[i+1:], seq.Span.End
		if len(rest) > 0 && pairsOnly(rest[0]) {
			end, rest = rest[0].Pos().End, rest[1:]
		}
		// The events of a sequence are in the order of their time, which a
		// limit after it counts in.
		if len(rest) > 1 && oldestFirst(rest[0]) {
			end, rest = rest[0].Pos().End, rest[1:]
			rest = lastOnes(rest)
		}
		if slices.ContainsFunc(rest, func(st plan.Stage) bool { _, limit := st.(*plan.Limit); return !limit }) {
			stages[i] = r.sequences[seq]
			continue
		}
		head, at, start := selected(stages[:i], seq)
		// The sequence is read from all the steps it was joined from.
		seq.Span = plan.Span{Start: start, End: end}
		stages = append(append(head, seq), rest...)
		i = at
	}
	return stages
}

// lastOnes puts a tail back that was read behind the oldest-first sort as the
// latest rows by time, which the sequence has no column for.
func lastOnes(stages []plan.Stage) []plan.Stage {
	top, ok := stages[0].(*plan.Top)
	if !ok || len(top.Keys) != 1 || !top.Keys[0].Desc || !theTime(top.Keys[0].Value) {
		return stages
	}
	return append([]plan.Stage{&plan.Limit{Span: top.Span, N: top.N, Tail: true}}, stages[1:]...)
}

// pairsOnly reports the filter that keeps the transactions of two events.
func pairsOnly(st plan.Stage) bool {
	f, ok := st.(*plan.Filter)
	return ok && plan.DumpExpr(f.Cond) == "(gt $eventcount 1)"
}

func oldestFirst(st plan.Stage) bool {
	s, ok := st.(*plan.Sort)
	if !ok || len(s.Keys) != 1 || s.Keys[0].Desc {
		return false
	}
	return theTime(s.Keys[0].Value)
}

func theTime(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.EventTime:
		return true
	case *plan.Field:
		return x.Name == timeField
	}
	return false
}

// selected takes out of the filters that end stages the tests a sequence says
// itself: that an event has the shared fields and fits one of the steps. It
// also tells where the sequence then stands and where its text begins.
func selected(stages []plan.Stage, seq *plan.Sequence) ([]plan.Stage, int, int) {
	start := seq.Span.Start
	either := plan.DumpExpr(plan.Simplify(plan.OrOf(seq.Steps[0].Cond, seq.Steps[1].Cond)))
	said := func(e plan.Expr) bool {
		if plan.DumpExpr(e) == either {
			return true
		}
		n, ok := e.(*plan.Not)
		if !ok {
			return false
		}
		var of plan.Expr
		switch x := n.X.(type) {
		case *plan.IsNull:
			of = x.X
		case *plan.IsEmpty:
			of = x.X
		}
		name, ok := fieldName(of)
		return ok && slices.Contains(seq.By, name)
	}
	from := len(stages)
	for from > 0 {
		if _, ok := stages[from-1].(*plan.Filter); !ok {
			break
		}
		from--
	}
	out := slices.Clone(stages[:from])
	for _, st := range stages[from:] {
		f := st.(*plan.Filter)
		items := []plan.Expr{f.Cond}
		if and, ok := f.Cond.(*plan.And); ok && plan.DumpExpr(f.Cond) != either {
			items = and.Items
		}
		kept := slices.DeleteFunc(slices.Clone(items), said)
		if len(kept) == 0 {
			start = min(start, f.Span.Start)
		}
		switch {
		case len(kept) == len(items):
			out = append(out, f)
		case len(kept) > 0:
			copied := *f
			copied.Cond = plan.AndOf(kept...)
			out = append(out, &copied)
		}
	}
	return out, len(out), start
}
