package eql

import (
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/emit"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// The names under which steps are carried.
const (
	whatFilter    = "filter"
	whatSequence  = "sequence"
	whatUnordered = "unordered-sequence"
	whatUnion     = "union"
	whatHead      = "head"
	whatTail      = "tail"
)

// maxRows is the largest argument of head and tail; maxSample and maxQueries
// are the largest numbers of events of a sample and a sequence.
const (
	maxRows    = 1<<31 - 1
	maxSample  = 5
	maxQueries = 256
)

// Write renders a plan in EQL: one event query, sequence or sample, then
// pipes. Elasticsearch EQL has head and tail only; a plan that was read from
// EQL also gets back the other pipes it came with.
func Write(q *plan.Query) plan.Result {
	q = unionSource(q)
	own := q != nil && q.Lang == plan.EQL
	return emit.WriteShape(emit.Shape{
		Lang: plan.EQL,
		Accept: func(group []plan.Stage, taken [][]plan.Stage) *emit.Cannot {
			return accept(own, group, taken)
		},
		Render:  render,
		Declare: declare,
	}, q)
}

// unionSource gives a union of sources, which has no origin of its own, one
// that the skeleton can carry, so that no branch vanishes.
func unionSource(q *plan.Query) *plan.Query {
	if q == nil || q.Root == nil || q.Root.Source == nil {
		return q
	}
	s := q.Root.Source
	if s.Kind != plan.SourceUnion || s.Origin != nil {
		return q
	}
	reason, what := plan.DataSource, ""
	var parts []string
	for _, sub := range s.Sub {
		if len(sub.Stages) > 0 || sub.Source == nil || sub.Source.Origin == nil {
			reason, what = plan.NoEquivalent, whatUnion
		}
		parts = append(parts, plan.DumpPipeline(sub))
	}
	text := strings.Join(parts, " ")
	if !s.Span.Empty() && s.Span.End <= len(q.Text) {
		text = q.Text[s.Span.Start:s.Span.End]
	}
	root := *q.Root
	root.Source = &plan.Source{Span: s.Span, Kind: plan.SourceNone,
		Origin: &plan.Opaque{Span: s.Span, Lang: q.Lang, Text: text, Reason: reason, What: what}}
	out := *q
	out.Root = &root
	return &out
}

// stepName names a step that EQL has no form for.
func stepName(st plan.Stage) string {
	switch st.(type) {
	case *plan.Aggregate:
		return "aggregate"
	case *plan.Extend:
		return "extend"
	case *plan.Project:
		return "project"
	case *plan.Sort:
		return "sort"
	case *plan.Top:
		return "top"
	case *plan.Dedup:
		return "dedup"
	case *plan.Join:
		return "join"
	case *plan.Union:
		return whatUnion
	case *plan.Lookup:
		return "lookup"
	case *plan.Extract:
		return "extract"
	case *plan.Expand:
		return "expand"
	}
	return "step"
}

// accept takes a source step only when every stage it reads into can be
// written: a step is written or carried as a whole.
func accept(own bool, group []plan.Stage, taken [][]plan.Stage) *emit.Cannot {
	// Whether the query so far is nothing but filters, which join into one
	// event query.
	onlyFilters := true
	for _, g := range taken {
		onlyFilters = onlyFilters && filtersOnly(g)
	}
	for i, stage := range group {
		switch st := stage.(type) {
		case *plan.Filter:
			if !own && (!onlyFilters || !filtersOnly(group[:i])) {
				return emit.No(plan.NoEquivalent, whatFilter)
			}
		case *plan.Sequence:
			if len(taken) > 0 || len(group) > 1 {
				return emit.No(plan.NotMapped, whatSequence)
			}
		case *plan.Limit:
		case *plan.Opaque:
			if st.Lang != plan.EQL || st.Reason == plan.Unreadable {
				return emit.No(st.Reason, st.What)
			}
		case *plan.Sort, *plan.Dedup, *plan.Aggregate:
			if !own {
				return emit.No(plan.NoEquivalent, stepName(st))
			}
		default:
			return emit.No(plan.NoEquivalent, stepName(st))
		}
	}
	return nil
}

func filtersOnly(group []plan.Stage) bool {
	for _, st := range group {
		if _, ok := st.(*plan.Filter); !ok {
			return false
		}
	}
	return true
}

// render writes the taken steps: the filters before the first pipe joined
// into the event query (a plan read from EQL keeps them apart), then pipes.
func render(q *plan.Query, taken [][]plan.Stage, _ []plan.Carried, w *emit.Writer) (string, int, *emit.Cannot) {
	if len(taken) == 0 {
		// Nothing selects rows only when the query has no step at all; a
		// text of comments alone is not a query.
		if len(q.Root.Stages) > 0 || (len(q.Blocks) > 0 && q.Root.Source.Origin == nil) {
			return "", -1, nil
		}
		return "any where true", -1, nil
	}
	own := q.Lang == plan.EQL
	out := &writer{lang: q.Lang}
	var lines []string
	next := 0
	var conds []plan.Expr
	for next < len(taken) && filtersOnly(taken[next]) && (!own || next == 0) {
		for _, st := range taken[next] {
			cond := st.(*plan.Filter).Cond
			if _, no := out.eventQuery(cond); no != nil {
				return "", next, no
			}
			conds = append(conds, cond)
		}
		next++
	}
	switch {
	case len(conds) > 0:
		out.notes = nil
		text, no := out.eventQuery(plan.AndOf(conds...))
		if no != nil {
			return "", 0, no
		}
		lines = []string{text}
	default:
		switch st := taken[0][0].(type) {
		case *plan.Sequence:
			text, no := out.sequence(st, own)
			if no != nil {
				return "", 0, no
			}
			lines, next = []string{text}, 1
		case *plan.Opaque:
			if len(taken[0]) == 1 {
				lines, next = []string{st.Text}, 1
			}
		default:
			// EQL text that starts with a pipe stays without an event query.
			if !own {
				lines = []string{"any where true"}
			}
		}
	}
	for ; next < len(taken); next++ {
		for group := taken[next]; len(group) > 0; {
			text, used, no := out.pipe(group)
			if no != nil {
				return "", next, no
			}
			lines = append(lines, "| "+text)
			group = group[used:]
		}
	}
	for _, note := range out.notes {
		w.Note(note.Span, note.Code, "%s", note.Message)
	}
	return strings.Join(lines, "\n"), -1, nil
}

// writer spells one query.
type writer struct {
	lang  string // of the plan
	notes []plan.Note
}

func (w *writer) note(span plan.Span, code, format string, args ...any) {
	w.notes = append(w.notes, plan.Notef(span, code, format, args...))
}

// eventQuery writes "<category> where ..." or "any where ...".
func (w *writer) eventQuery(cond plan.Expr) (string, *emit.Cannot) {
	cond = plan.Simplify(cond)
	items := []plan.Expr{cond}
	if and, ok := cond.(*plan.And); ok {
		items = and.Items
	}
	head := "any"
	if category, ok := categoryOf(items[0]); ok {
		head, items = categoryName(category), items[1:]
	}
	rest := plan.AndOf(items...)
	if rest == nil {
		return head + " where true", nil
	}
	text, _, no := w.test(regroup(rest))
	if no != nil {
		return "", no
	}
	return head + " where " + text, nil
}

// categoryOf returns the category when e is the test that "<category> where"
// stands for.
func categoryOf(e plan.Expr) (string, bool) {
	c, ok := e.(*plan.Cmp)
	if !ok || c.Op != plan.Eq || c.CI {
		return "", false
	}
	f, isField := c.L.(*plan.Field)
	lit, isLit := c.R.(*plan.Lit)
	if !isField || !isLit || f.Name != categoryField || f.Optional || lit.Kind != plan.String {
		return "", false
	}
	return lit.Text, true
}

func categoryName(category string) string {
	if isIdentifier(category) && !keywords[strings.ToLower(category)] {
		return category
	}
	return quote(category)
}

func (w *writer) sequence(s *plan.Sequence, own bool) (string, *emit.Cannot) {
	head, what := "sequence", whatSequence
	queries, missing := 0, false
	steps := s.Steps
	if s.Until != nil {
		steps = append(append([]plan.SeqStep(nil), steps...), *s.Until)
	}
	for i, step := range steps {
		missing = missing || step.Missing
		if i < len(s.Steps) {
			runs, err := strconv.Atoi(step.Runs)
			if err != nil {
				runs = 1
			}
			queries += max(1, min(runs, maxQueries+1))
		}
	}
	if !s.Ordered {
		what = whatUnordered
		head = "sample"
		// A sample has no time bound, no end event, no repeats and no
		// missing events.
		bounded := s.MaxSpan != nil || missing
		for _, step := range steps {
			bounded = bounded || step.Runs != ""
		}
		// "join" is the older form that EQL text can come with.
		if own && (s.Until != nil || len(s.By) == 0 || len(s.Steps) > maxSample) {
			head = "join"
		} else if s.Until != nil || len(s.Steps) > maxSample {
			bounded = true
		}
		keyed := len(s.By) > 0
		for _, step := range s.Steps {
			keyed = keyed || len(step.By) > 0
		}
		if bounded || (!own && !keyed) {
			return "", emit.No(plan.NoEquivalent, what)
		}
	}
	if queries < 2 || queries > maxQueries || (missing && s.MaxSpan == nil) {
		return "", emit.No(plan.NoEquivalent, what)
	}
	if len(s.By) > 0 {
		head += " by " + names(s.By)
	}
	if s.MaxSpan != nil {
		span, ok := maxSpan(s.MaxSpan)
		if !ok {
			return "", emit.No(plan.NotMapped, what)
		}
		head += " with maxspan=" + span
	}
	lines := []string{head}
	for i, step := range steps {
		cond := step.Cond
		if cond == nil {
			cond = &plan.Lit{Kind: plan.Bool, Text: "true"}
		}
		text, no := w.eventQuery(cond)
		if no != nil {
			return "", no
		}
		line := "[" + text + "]"
		if step.Missing {
			line = "![" + text + "]"
		}
		if len(step.By) > 0 {
			line += " by " + names(step.By)
		}
		if step.Runs != "" {
			line += " with runs=" + step.Runs
		}
		if i >= len(s.Steps) {
			line = "until " + line
		}
		lines = append(lines, "  "+line)
	}
	return strings.Join(lines, "\n"), nil
}

// maxSpan spells a duration with EQL's units, which have no week.
func maxSpan(l *plan.Lit) (string, bool) {
	number := strings.TrimRight(l.Text, "dhmsw")
	unit := l.Text[len(number):]
	n, err := strconv.ParseInt(number, 10, 64)
	if err != nil || n <= 0 {
		return "", false
	}
	switch unit {
	case "ms", "s", "m", "h", "d":
		return l.Text, true
	case "w":
		const days = 7
		if n > maxRows {
			return "", false
		}
		return strconv.FormatInt(n*days, 10) + "d", true
	}
	return "", false
}

// pipe writes the pipe for the first stages of a step and returns how many it
// covers.
func (w *writer) pipe(group []plan.Stage) (string, int, *emit.Cannot) {
	one := func(text string, no *emit.Cannot) (string, int, *emit.Cannot) { return text, 1, no }
	switch st := group[0].(type) {
	case *plan.Opaque:
		return one(st.Text, nil)
	case *plan.Limit:
		name := whatHead
		if st.Tail {
			name = whatTail
		}
		if n, err := strconv.ParseInt(st.N, 10, 64); err != nil || n < 0 || n > maxRows {
			return one("", emit.No(plan.NotMapped, name))
		}
		if w.lang == plan.SPL {
			w.note(st.Span, "row-order", "SPL lists events newest first and EQL oldest first, so %s keeps other events.", name)
		}
		return one(name+" "+st.N, nil)
	case *plan.Filter:
		text, _, no := w.test(regroup(st.Cond))
		return one(whatFilter+" "+text, no)
	case *plan.Sort:
		return one(w.sortPipe(st))
	case *plan.Dedup:
		if st.N != "" || !st.KeepMissing {
			return one("", emit.No(plan.NoEquivalent, stepName(st)))
		}
		keys, no := w.values(st.Keys)
		return one("unique "+keys, no)
	case *plan.Aggregate:
		return w.countPipe(st, group[1:])
	}
	return one("", emit.No(plan.NotMapped, stepName(group[0])))
}

func (w *writer) sortPipe(s *plan.Sort) (string, *emit.Cannot) {
	keys := make([]string, len(s.Keys))
	for i, key := range s.Keys {
		if key.Nulls != plan.NullsLast {
			return "", emit.No(plan.NoEquivalent, stepName(s))
		}
		text, _, no := w.value(key.Value)
		if no != nil {
			return "", no
		}
		if key.Desc {
			text = "-" + text
		}
		keys[i] = text
	}
	return "sort " + strings.Join(keys, ", "), nil
}

// countPipe writes "count" and "unique_count", the only aggregations of the
// older EQL pipes.
func (w *writer) countPipe(a *plan.Aggregate, rest []plan.Stage) (string, int, *emit.Cannot) {
	no := func() (string, int, *emit.Cannot) { return "", 1, emit.No(plan.NoEquivalent, stepName(a)) }
	if len(a.Aggs) != 1 || a.Aggs[0].Fn != plan.AggCount || a.Aggs[0].Name != countName ||
		len(a.Aggs[0].Args) > 0 || a.Aggs[0].Cond != nil || a.Aggs[0].Max != "" || a.KeepMissing != (len(a.Keys) > 0) {
		return no()
	}
	keys := make([]plan.Expr, len(a.Keys))
	for i, key := range a.Keys {
		switch {
		case key.Value != nil:
			if _, ok := key.Value.(*plan.EventTime); !ok || key.Name != eventTimeField {
				return no()
			}
			keys[i] = key.Value
		default:
			keys[i] = plan.F(key.Name)
		}
	}
	list, cannot := w.values(keys)
	switch {
	case cannot != nil:
		return "", 1, cannot
	case a.Scope == plan.PerGroup:
		return strings.TrimSpace("count " + list), 1, nil
	case a.Scope == plan.PerRow && len(rest) > 0:
		dedup, ok := rest[0].(*plan.Dedup)
		if !ok || dedup.N != "" || !dedup.KeepMissing {
			return no()
		}
		if same, cannot := w.values(dedup.Keys); cannot != nil || same != list {
			return no()
		}
		return "unique_count " + list, 2, nil
	}
	return no()
}
