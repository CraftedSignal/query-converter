package eql

import (
	"slices"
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
	return emit.WriteShape(emit.Shape{
		Lang: plan.EQL,
		Accept: func(group []plan.Stage, taken [][]plan.Stage) *emit.Cannot {
			return accept(q.Lang, q.Root.Stages, group, taken)
		},
		Render:  render,
		Declare: declare,
	}, q)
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

// timeOrder is what the order of a query's rows is, as far as head and tail
// care: they take rows in the order of the event time.
type timeOrder int

const (
	// unstated: the query says no order, so a limit asks for any rows.
	unstated timeOrder = iota
	ascending
	descending
	// otherOrder: fixed by something else than the event time alone.
	otherOrder
)

// defaultOrder is the order in which a language lists events that no step has
// put in another one. EQL lists them oldest first, the head and tail pipes
// too; SPL's search order and LEQL's default are newest first. The others
// state none.
func defaultOrder(lang string) timeOrder {
	switch lang {
	case plan.EQL:
		return ascending
	case plan.SPL, plan.LEQL:
		return descending
	}
	return unstated
}

// byTime is the order that sort keys put rows in, otherOrder when it is not an
// order by the time of the event alone.
func byTime(keys []plan.SortKey) timeOrder {
	if len(keys) != 1 || !isEventTime(keys[0].Value) {
		return otherOrder
	}
	if keys[0].Desc {
		return descending
	}
	return ascending
}

// isEventTime reports whether e is the time of the event: the plan's own node,
// or, while a query is being read, the field EQL names it by.
func isEventTime(e plan.Expr) bool {
	switch x := e.(type) {
	case *plan.EventTime:
		return true
	case *plan.Field:
		return x.Name == plan.TimeName || x.Name == eventTimeField
	}
	return false
}

// orderAfter is the order of the rows once the stages of a language's query
// have run.
func orderAfter(lang string, stages []plan.Stage) timeOrder {
	order := defaultOrder(lang)
	for _, stage := range stages {
		switch st := stage.(type) {
		case *plan.Sequence:
			// The plan form of a limit on sequences: the first and the last
			// by time, whatever the language lists first.
			order = ascending
		case *plan.Filter, *plan.Limit, *plan.Dedup, *plan.Extend, *plan.Project:
		case *plan.Aggregate:
			// eventstats and unique_count keep the events and their order.
			if st.Scope != plan.PerRow || lang != plan.EQL && lang != plan.SPL {
				order = unstated // new rows
			}
		case *plan.Sort:
			order = byTime(st.Keys)
		case *plan.Top:
			order = byTime(st.Keys)
		default:
			order = unstated // new rows
		}
	}
	return order
}

// limitsSequences reports whether a limit after these stages picks sequences
// by their place in time.
func limitsSequences(stages []plan.Stage) bool {
	found := false
	for _, stage := range stages {
		switch st := stage.(type) {
		case *plan.Sequence:
			found = true
		case *plan.Filter, *plan.Limit, *plan.Dedup:
		case *plan.Aggregate:
			// unique_count keeps the sequences.
			found = found && st.Scope == plan.PerRow
		default:
			found = false
		}
	}
	return found
}

// sequenceLimitNote: "head" returns sequences "starting with the earliest
// matches" and "tail" "starting with the most recent matches" (the EQL pipe
// reference). Neither it, the syntax reference nor the search API says which
// event of a sequence places it.
const sequenceLimitNote = "Elastic does not say which event of a sequence decides its place among the sequences head and tail take; it is taken to be its last event."

// endOf names the pipe that keeps the first rows, or the last ones, of rows in
// this order: "head" keeps the earliest events and "tail" the latest. Where
// no order is stated any N rows answer, and the earliest are N rows.
func endOf(order timeOrder, last bool) (string, bool) {
	switch order {
	case otherOrder:
		return "", false
	case unstated:
		return whatHead, true
	}
	if (order == ascending) != last {
		return whatHead, true
	}
	return whatTail, true
}

// rows reports whether s is a number of rows head and tail take.
func rows(s string) bool {
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n >= 0 && n <= maxRows
}

// sortsByTime reports whether a stage only orders the rows by the time of the
// event.
func sortsByTime(stage plan.Stage) bool {
	s, ok := stage.(*plan.Sort)
	return ok && byTime(s.Keys) != otherOrder
}

// limited reports whether a limit follows a stage with only filters, sorts and
// limits between, so that the order the stage gives picks the limit's rows.
func limited(stages []plan.Stage, stage plan.Stage) bool {
	at := slices.Index(stages, stage)
	if at < 0 {
		return false
	}
	for _, next := range stages[at+1:] {
		switch next.(type) {
		case *plan.Limit:
			return true
		case *plan.Filter, *plan.Sort:
		default:
			return false
		}
	}
	return false
}

// selects reports whether the stages only select events and order them by
// time, which an EQL event query, oldest first, needs no pipe for.
func selects(group []plan.Stage) bool {
	for _, st := range group {
		if _, ok := st.(*plan.Filter); !ok && !sortsByTime(st) {
			return false
		}
	}
	return true
}

// accept takes a source step only when every stage it reads into can be
// written: a step is written or carried as a whole.
func accept(lang string, stages, group []plan.Stage, taken [][]plan.Stage) *emit.Cannot {
	own := lang == plan.EQL
	// Whether the query so far is nothing but filters, which join into one
	// event query.
	onlyFilters := true
	for _, g := range taken {
		onlyFilters = onlyFilters && selects(g)
	}
	for i, stage := range group {
		switch st := stage.(type) {
		case *plan.Filter:
			if !own && (!onlyFilters || !selects(group[:i])) {
				return emit.No(plan.NoEquivalent, whatFilter)
			}
		case *plan.Sequence:
			if len(taken) > 0 || len(group) > 1 {
				return emit.No(plan.NotMapped, whatSequence)
			}
		case *plan.Limit:
			// head and tail cannot take rows in another order than time's.
			before := append(slices.Concat(taken...), group[:i]...)
			if !own && orderAfter(lang, before) == otherOrder {
				name := whatHead
				if st.Tail {
					name = whatTail
				}
				return emit.No(plan.NoEquivalent, name)
			}
		case *plan.Top:
			if byTime(st.Keys) == otherOrder || !rows(st.N) {
				return emit.No(plan.NoEquivalent, stepName(st))
			}
		case *plan.Opaque:
			if st.Lang != plan.EQL || st.Reason == plan.Unreadable {
				return emit.No(st.Reason, st.What)
			}
		case *plan.Sort, *plan.Dedup, *plan.Aggregate:
			// Events oldest first are what the event query lists; newest
			// first is only there to pick the rows of a limit.
			if s, sorted := st.(*plan.Sort); sorted && !own {
				if o := byTime(s.Keys); o == ascending || o == descending && limited(stages, stage) {
					continue
				}
			}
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

// unused finds a step that holds a sort newest first whose limit is not
// written: the sort only picked the rows of that limit, so without the limit
// it would vanish. It returns -1 when there is none.
func unused(taken [][]plan.Stage) int {
	at := -1
	for i, group := range taken {
		for _, stage := range group {
			switch st := stage.(type) {
			case *plan.Sort:
				at = -1 // a later sort replaces the order
				if byTime(st.Keys) == descending {
					at = i
				}
			case *plan.Limit:
				if rows(st.N) {
					at = -1
				}
			}
		}
	}
	return at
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
	if at := unused(taken); at >= 0 && !own {
		return "", at, emit.No(plan.NoEquivalent, stepName(&plan.Sort{}))
	}
	out := &writer{lang: q.Lang, stages: q.Root.Stages, emit: w}
	var lines []string
	next := 0
	var conds []plan.Expr
	var done []plan.Stage // the stages written so far
	for next < len(taken) && (own && next == 0 && filtersOnly(taken[next]) || !own && selects(taken[next])) {
		for _, st := range taken[next] {
			done = append(done, st)
			filter, ok := st.(*plan.Filter)
			if !ok {
				continue
			}
			cond := filter.Cond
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
	case next > 0:
		lines = []string{"any where true"}
	default:
		switch st := taken[0][0].(type) {
		case *plan.Sequence:
			text, no := out.sequence(st, own)
			if no != nil {
				return "", 0, no
			}
			lines, next, done = []string{text}, 1, taken[0]
		case *plan.Opaque:
			if len(taken[0]) == 1 {
				lines, next, done = []string{st.Text}, 1, taken[0]
			}
		default:
			// EQL text that starts with a pipe stays without an event query.
			if !own {
				lines = []string{"any where true"}
			}
		}
	}
	last := -1 // the line of the last head or tail of another language
	for ; next < len(taken); next++ {
		for group := taken[next]; len(group) > 0; {
			text, used, no := out.pipe(group, done)
			if no != nil {
				return "", next, no
			}
			if text != "" {
				line := "| " + text
				if !own && limits(group[0]) {
					// Of one end twice, the smaller number is what is left.
					if last == len(lines)-1 && last >= 0 {
						if smaller, ok := smallerLimit(lines[last], line); ok {
							lines[last], line = smaller, ""
						}
					}
					if line != "" {
						last = len(lines)
					}
				}
				if line != "" {
					lines = append(lines, line)
				}
			}
			done = append(done, group[:used]...)
			group = group[used:]
		}
	}
	for _, note := range out.notes {
		w.Note(note.Span, note.Code, "%s", note.Message)
	}
	return strings.Join(lines, "\n"), -1, nil
}

func limits(stage plan.Stage) bool {
	switch stage.(type) {
	case *plan.Limit, *plan.Top:
		return true
	}
	return false
}

// smallerLimit returns the pipe with the smaller number of two that keep the
// same end.
func smallerLimit(a, b string) (string, bool) {
	i, j := strings.LastIndexByte(a, ' '), strings.LastIndexByte(b, ' ')
	if a[:i] != b[:j] {
		return "", false
	}
	n, errN := strconv.ParseInt(a[i+1:], 10, 64)
	m, errM := strconv.ParseInt(b[j+1:], 10, 64)
	if errN != nil || errM != nil {
		return "", false
	}
	if m < n {
		return b, true
	}
	return a, true
}

// writer spells one query.
type writer struct {
	lang   string       // of the plan
	stages []plan.Stage // of the plan's root pipeline
	notes  []plan.Note
	emit   *emit.Writer
}

func (w *writer) note(span plan.Span, code, format string, args ...any) {
	w.notes = append(w.notes, plan.Notef(span, code, format, args...))
}

// eventQuery writes "<category> where ..." or "any where ...".
func (w *writer) eventQuery(cond plan.Expr) (string, *emit.Cannot) {
	cond = plan.Simplify(plan.Map(cond, caseless))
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
		keys, no := w.paths(s.By)
		if no != nil {
			return "", no
		}
		head += " by " + keys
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
			keys, no := w.paths(step.By)
			if no != nil {
				return "", no
			}
			line += " by " + keys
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
// done are the stages written before them.
func (w *writer) pipe(group, done []plan.Stage) (string, int, *emit.Cannot) {
	one := func(text string, no *emit.Cannot) (string, int, *emit.Cannot) { return text, 1, no }
	switch st := group[0].(type) {
	case *plan.Opaque:
		return one(st.Text, nil)
	case *plan.Limit:
		name := whatHead
		if st.Tail {
			name = whatTail
		}
		if !rows(st.N) {
			return one("", emit.No(plan.NotMapped, name))
		}
		if w.lang != plan.EQL {
			order := orderAfter(w.lang, done)
			end, ok := endOf(order, st.Tail)
			if !ok {
				return one("", emit.No(plan.NoEquivalent, name))
			}
			name = end
			w.ordered(st.Span, order)
			if limitsSequences(done) {
				w.note(st.Span, plan.NoteSequenceMatching, sequenceLimitNote)
			}
		}
		return one(name+" "+st.N, nil)
	case *plan.Filter:
		text, _, no := w.test(regroup(st.Cond))
		return one(whatFilter+" "+text, no)
	case *plan.Top:
		order := byTime(st.Keys)
		name, ok := endOf(order, false)
		if !ok {
			return one("", emit.No(plan.NoEquivalent, stepName(st)))
		}
		if w.lang != plan.EQL {
			w.ordered(st.Span, order)
		}
		return one(name+" "+st.N, nil)
	case *plan.Sort:
		if w.lang != plan.EQL {
			return one("", nil) // said by the event query or the limit after it
		}
		// The order in which EQL's own "tail" lists what it keeps.
		if n := len(done); n > 0 && byTime(st.Keys) == ascending {
			if top, ok := done[n-1].(*plan.Top); ok && byTime(top.Keys) == descending {
				return one("", nil)
			}
		}
		// The order "unique" and "unique_count" work in without a sort pipe:
		// it comes from the pipe, so it has the pipe's place in the source.
		if len(group) > 1 && byTime(st.Keys) == ascending && group[1].Pos() == st.Span {
			return one("", nil)
		}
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

// ordered notes that EQL lists the rows a limit keeps in another order than a
// source that has them newest first.
func (w *writer) ordered(span plan.Span, order timeOrder) {
	if order == descending {
		w.note(span, plan.NoteListOrder, "The source orders these events newest first; EQL lists the ones it keeps oldest first.")
	}
}

// countPipe writes "count" and "unique_count", the only aggregations of the
// older EQL pipes.
func (w *writer) countPipe(a *plan.Aggregate, rest []plan.Stage) (string, int, *emit.Cannot) {
	no := func() (string, int, *emit.Cannot) { return "", 1, emit.No(plan.NoEquivalent, stepName(a)) }
	if len(a.Aggs) != 1 || a.Aggs[0].Fn != plan.AggCount || a.Aggs[0].Name != countName ||
		len(a.Aggs[0].Args) > 0 || a.Aggs[0].Cond != nil || a.Aggs[0].Max != "" || !w.countsMissing(a) {
		return no()
	}
	keys := make([]plan.Expr, len(a.Keys))
	for i, key := range a.Keys {
		switch {
		case key.Value != nil:
			if _, ok := key.Value.(*plan.EventTime); !ok || key.Name != plan.TimeName {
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

// countsMissing reports whether "count" treats rows without a key as a does:
// it keeps them, which shows only when a key can be missing.
func (w *writer) countsMissing(a *plan.Aggregate) bool {
	if len(a.Keys) == 0 {
		return !a.KeepMissing
	}
	if a.KeepMissing {
		return true
	}
	for i, st := range w.stages {
		if st == plan.Stage(a) {
			return plan.KeysPresent(w.stages, i)
		}
	}
	return false
}
