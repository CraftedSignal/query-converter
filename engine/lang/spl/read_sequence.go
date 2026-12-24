package spl

import (
	"regexp"
	"slices"
	"strings"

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
		pairs := len(rest) > 0 && pairsOnly(rest[0])
		if pairs {
			end, rest = rest[0].Pos().End, rest[1:]
		}
		rest, end, ok = r.afterSequence(rest, end, pairs)
		if !ok {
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

// afterSequence reads the steps behind a transaction as those behind a
// sequence: limits in the time of the last event, a count of the rows, and,
// kept as text, a sort or a limit in another order with what follows it. A step
// that reads what a sequence has none of is kept as text too behind the test
// for pairs, which the writer puts behind every sequence; ok is false for one
// without that test, and the transaction is then none.
func (r *reader) afterSequence(stages []plan.Stage, end int, pairs bool) (out []plan.Stage, last int, ok bool) {
	if limits, drop, n := lastEventLimits(stages); n > 0 {
		out, end, stages = limits, drop, stages[n:]
	}
	// counted rows are no transactions any more, and what follows is read as
	// behind any count; carried steps take what the ones before them leave.
	counted, carried := false, false
	stages = slices.Clone(stages)
	// keep keeps the steps from here on as text. A limit read in front of steps
	// written before it goes back to where its text stands.
	keep := func(i int) {
		if !carried {
			slices.SortStableFunc(stages[i:], func(a, b plan.Stage) int { return a.Pos().Start - b.Pos().Start })
		}
		carried = true
		out = r.kept(out, stages[i])
	}
	for i, st := range stages {
		o, kept := st.(*plan.Opaque)
		switch {
		case counted:
			out = append(out, st)
		case kept && o.Reason == plan.Unreadable:
			// A carrier once it is written: both are read alike.
			out = append(out, st)
		case kept && o.Carrier:
			carried = true
			out = append(out, st)
		case carried || ordersOrLimits(st):
			keep(i)
		case countsRows(st):
			counted = true
			out = append(out, st)
		case pairs:
			keep(i)
		default:
			return nil, end, false
		}
		end = max(end, st.Pos().End)
	}
	return out, end, true
}

func ordersOrLimits(st plan.Stage) bool {
	switch st.(type) {
	case *plan.Sort, *plan.Limit, *plan.Top:
		return true
	}
	return false
}

// countsRows reports a count of the rows, which reads no column.
func countsRows(st plan.Stage) bool {
	a, ok := st.(*plan.Aggregate)
	return ok && a.Scope == plan.PerGroup && len(a.Keys) == 0 &&
		!slices.ContainsFunc(a.Aggs, func(g plan.Agg) bool { return g.Fn != plan.AggCount || len(g.Args) > 0 || g.Cond != nil })
}

// kept appends the text of a step, once, and drops what was noted of how it
// was read: a step kept as text takes no rows.
func (r *reader) kept(out []plan.Stage, st plan.Stage) []plan.Stage {
	at := st.Pos()
	if n := len(out); n > 0 && out[n-1].Pos() == at {
		return out
	}
	r.q.Notes = slices.DeleteFunc(r.q.Notes, func(n plan.Note) bool {
		return n.Span.Start >= at.Start && n.Span.End <= at.End && !n.Span.Empty()
	})
	if o, is := st.(*plan.Opaque); is {
		return append(out, o)
	}
	return append(out, &plan.Opaque{Span: at, Lang: plan.SPL, Text: r.text[at.Start:at.End], Reason: plan.NotMapped, What: strings.ToLower(strings.Fields(r.text[at.Start:at.End])[0])})
}

// lastEventLimits reads the limits behind a transaction as the writer spells
// them: the column that holds the time of its last event, the sort by it, head
// and tail, and the column dropped again. It returns the limits, where the
// text of the drop ends and how many stages were read, 0 for any other steps,
// such as a limit by _time, the time of the earliest event.
func lastEventLimits(stages []plan.Stage) ([]plan.Stage, int, int) {
	if len(stages) < 4 {
		return nil, 0, 0
	}
	set, ok := stages[0].(*plan.Extend)
	if !ok || len(set.Sets) != 1 || !endsAtLast(set.Sets[0].Value) {
		return nil, 0, 0
	}
	name := set.Sets[0].Name
	if !orderedBy(stages[1], name, false) {
		return nil, 0, 0
	}
	var out []plan.Stage
	// reversed: behind a tail the latest come first until the order is set
	// again.
	reversed := false
	for i, st := range stages[2:] {
		switch x := st.(type) {
		case *plan.Project:
			if x.Mode != plan.Drop || len(x.Cols) != 1 || x.Cols[0].Name != name || out == nil {
				return nil, 0, 0
			}
			return out, x.Span.End, i + 3
		case *plan.Limit:
			if reversed || x.Tail {
				return nil, 0, 0
			}
			out = append(out, x)
		case *plan.Top:
			if reversed || len(x.Keys) != 1 || !x.Keys[0].Desc || !sameField(x.Keys[0].Value, name) {
				return nil, 0, 0
			}
			out, reversed = append(out, &plan.Limit{Span: x.Span, N: x.N, Tail: true}), true
		default:
			if !reversed || !orderedBy(st, name, false) {
				return nil, 0, 0
			}
			reversed = false
		}
	}
	return nil, 0, 0
}

// endsAtLast reports _time + duration.
func endsAtLast(e plan.Expr) bool {
	a, ok := e.(*plan.Arith)
	if !ok || a.Op != "+" || !theTime(a.L) {
		return false
	}
	name, ok := fieldName(a.R)
	return ok && name == "duration"
}

func orderedBy(st plan.Stage, name string, desc bool) bool {
	s, ok := st.(*plan.Sort)
	return ok && len(s.Keys) == 1 && s.Keys[0].Desc == desc && sameField(s.Keys[0].Value, name)
}

// pairsOnly reports the filter that keeps the transactions of two events.
func pairsOnly(st plan.Stage) bool {
	f, ok := st.(*plan.Filter)
	return ok && plan.DumpExpr(f.Cond) == "(gt $eventcount 1)"
}

func theTime(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.EventTime:
		return true
	case *plan.Field:
		return x.Name == timeField || x.Name == plan.TimeName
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
