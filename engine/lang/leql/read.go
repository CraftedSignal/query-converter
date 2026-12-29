// Package leql reads Rapid7 InsightIDR LEQL into the shared query plan.
//
// LEQL clauses are declarative: the plan holds them in the order they apply
// (where, select, groupby with calculate, having, sort, limit), not in the
// order of the text. LEQL has no comment syntax and no data source in the
// query text; from(...) is kept as an opaque source.
package leql

import (
	"errors"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	native "github.com/craftedsignal/leql-parser"
	"github.com/craftedsignal/query-converter/engine/plan"
)

var (
	errUnmapped = errors.New("leql: no node for this clause")
	durationRe  = regexp.MustCompile(`^0*[1-9][0-9]*[smhdSMHD]$`)
)

// segment is one clause, or a run of tokens outside every clause (name "").
type segment struct {
	name       string
	inner      []token // the tokens between the clause brackets; all of a run
	start, end int
	closed     bool
	broken     bool // text bound to it by a boolean operator, or unreadable
}

// Read reads a LEQL query. It never fails.
func Read(text string) *plan.Query {
	toks := lex(text)
	q := &plan.Query{Lang: plan.LEQL, Text: text, Draft: draft(toks)}
	q.Root = &plan.Pipeline{Span: plan.Span{End: len(text)}, Source: &plan.Source{Kind: plan.SourceNone}}
	r := &reader{q: q, refs: map[string]bool{}}
	r.assemble(segments(toks))
	// When nothing at all was read, the one kept step is the whole text.
	if q.Root.Source.Kind == plan.SourceNone {
		if len(q.Root.Stages) == 0 {
			q.Root.Stages = []plan.Stage{r.opaque(plan.Span{End: len(text)}, plan.Unreadable, "")}
		} else if o, ok := q.Root.Stages[0].(*plan.Opaque); ok && len(q.Root.Stages) == 1 && o.Reason == plan.Unreadable && o.What == "" {
			o.Span, o.Text = plan.Span{End: len(text)}, text
		}
	}
	q = plan.Finish(q)
	if q == nil || q.Draft {
		return q
	}
	if native.ExtractConditions(q.Text).AllKeyCardinalityRejected {
		return plan.RejectWholeSourceSyntax(q, "all-key-cardinality")
	}
	return q
}

// draft reports text that cannot be finished as it stands.
func draft(toks []token) bool {
	depth := 0
	for _, t := range toks {
		switch {
		case t.kind == tOpen:
			return true
		case t.is("(") || t.is("["):
			depth++
		case t.is(")") || t.is("]"):
			depth--
		}
	}
	if len(toks) == 0 {
		return false
	}
	if depth > 0 {
		return true
	}
	last := toks[len(toks)-1]
	switch last.kind {
	case tOp:
		return true
	case tPunct:
		return last.text == "," || last.text == ":"
	case tWord:
		w := strings.ToLower(last.text)
		_, operator := wordOps[w]
		return operator || clauseNames[w] != "" || w == "and" || w == "or" || w == "not"
	}
	return false
}

// segments splits the tokens into clauses and the runs between them.
func segments(toks []token) []segment {
	var out []segment
	run := 0
	flush := func(end int) {
		if end > run {
			part := toks[run:end]
			out = append(out, segment{inner: part, start: part[0].start, end: part[len(part)-1].end, closed: true})
		}
	}
	depth := 0
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.is("(") {
			depth++
		} else if t.is(")") {
			depth--
		}
		if depth > 0 || t.kind != tWord || clauseNames[strings.ToLower(t.text)] == "" || i+1 >= len(toks) || !toks[i+1].is("(") {
			continue
		}
		flush(i)
		level, j := 0, i+1
		for ; j < len(toks); j++ {
			if toks[j].is("(") {
				level++
			} else if toks[j].is(")") {
				level--
				if level == 0 {
					break
				}
			}
		}
		s := segment{name: clauseNames[strings.ToLower(t.text)], start: t.start, closed: j < len(toks)}
		s.inner, s.end = toks[i+2:min(j, len(toks))], toks[min(j, len(toks)-1)].end
		out = append(out, s)
		i = j
		run = j + 1
	}
	if run < len(toks) {
		flush(len(toks))
	}
	return bind(out)
}

func booleanWord(t token) bool { return t.word("and") || t.word("or") || t.word("not") }

// bind joins a run that begins or ends with a boolean operator to the clause
// it would combine: that clause alone would not mean what the query says.
func bind(in []segment) []segment {
	var out []segment
	join := false
	for i, s := range in {
		leading := s.name == "" && len(out) > 0 && (s.inner[0].word("and") || s.inner[0].word("or"))
		if join || leading {
			last := &out[len(out)-1]
			last.end, last.broken = s.end, true
			if last.name == "" {
				last.name = s.name
			}
		} else {
			out = append(out, s)
		}
		join = s.name == "" && i+1 < len(in) && booleanWord(s.inner[len(s.inner)-1])
		if join && !leading {
			out[len(out)-1].broken = true
		}
	}
	return out
}

type reader struct {
	q    *plan.Query
	refs map[string]bool // keys that some clause reads
}

func (r *reader) opaque(span plan.Span, reason plan.Reason, what string) *plan.Opaque {
	return &plan.Opaque{Span: span, Lang: plan.LEQL, Text: r.q.Text[span.Start:span.End], Reason: reason, What: what}
}

func (r *reader) unreadable(s segment) *plan.Opaque {
	return r.opaque(plan.Span{Start: s.start, End: s.end}, plan.Unreadable, s.name)
}

func (r *reader) parser(toks []token) *parser { return &parser{text: r.q.Text, toks: toks} }

func (r *reader) reads(e plan.Expr) {
	for _, name := range plan.Reads(e) {
		r.refs[name] = true
	}
}

// filterStep is a where clause (or a bare search) before captures are placed.
type filterStep struct {
	span   plan.Span
	cond   plan.Expr
	opaque *plan.Opaque
}

// filter reads one where clause or bare search expression.
func (r *reader) filter(s segment) filterStep {
	span := plan.Span{Start: s.start, End: s.end}
	if s.broken || !s.closed {
		return filterStep{opaque: r.unreadable(s)}
	}
	toks := s.inner
	// where(..., loose) changes how every test matches.
	if n := len(toks); s.name == clWhere && n > 2 && toks[n-1].word(wrapLoose) && toks[n-2].is(",") {
		cond, err := expression(r.q.Text, toks[:n-2])
		if err != nil {
			return filterStep{opaque: r.unreadable(s)}
		}
		list := hasList(toks)
		if cond, ok := loosen(cond); ok {
			if list {
				r.q.Notes = append(r.q.Notes, plan.Notef(span, "assumed-definition",
					"loose over a list is assumed to match any part of a value against each listed text, in any letter case."))
			}
			r.reads(cond)
			return filterStep{span: span, cond: cond}
		}
		return filterStep{opaque: r.opaque(span, plan.NotMapped, wrapLoose)}
	}
	cond, err := expression(r.q.Text, toks)
	if err != nil {
		return filterStep{opaque: r.unreadable(s)}
	}
	r.reads(cond)
	return filterStep{span: span, cond: cond}
}

// loosen gives a condition its meaning under loose: a string matches any part
// of a value, in any letter case; a key comparison asks whether the first value
// contains the second. Rapid7 does not say what loose does to numbers,
// patterns or explicit string operators: ok is false for those.
func loosen(e plan.Expr) (plan.Expr, bool) {
	all := func(items []plan.Expr) ([]plan.Expr, bool) {
		out := make([]plan.Expr, len(items))
		for i, item := range items {
			var ok bool
			if out[i], ok = loosen(item); !ok {
				return nil, false
			}
		}
		return out, true
	}
	switch x := e.(type) {
	case *plan.And:
		items, ok := all(x.Items)
		return &plan.And{Span: x.Span, Items: items}, ok
	case *plan.Or:
		items, ok := all(x.Items)
		return &plan.Or{Span: x.Span, Items: items}, ok
	case *plan.Not:
		// Nothing says what a negated key comparison does under loose.
		if cmp, ok := x.X.(*plan.Cmp); ok {
			if isKey(cmp.R) {
				return nil, false
			}
		}
		inner, ok := loosen(x.X)
		return &plan.Not{Span: x.Span, X: inner, Strict: x.Strict}, ok
	case *plan.In:
		items := make([]plan.Expr, len(x.Items))
		for i, item := range x.Items {
			var ok bool
			if items[i], ok = loosen(&plan.Cmp{Span: x.Span, Op: plan.Eq, L: x.X, R: item}); !ok {
				return nil, false
			}
		}
		if len(items) == 1 {
			return items[0], true
		}
		return &plan.Or{Span: x.Span, Items: items}, true
	case *plan.Cmp:
		if isKey(x.R) && x.Op == plan.Eq {
			return &plan.Match{Span: x.Span, Kind: plan.Contains, X: x.L, Pattern: x.R, CI: true}, true
		}
		lit, ok := x.R.(*plan.Lit)
		if !ok || x.Op != plan.Eq || lit.Kind != plan.String || lit.Text == "" {
			return nil, false
		}
		return &plan.Match{Span: x.Span, Kind: plan.Contains, X: x.L, Pattern: lit, CI: true}, true
	case *plan.Match:
		lit, ok := x.Pattern.(*plan.Lit)
		if _, whole := x.X.(*plan.AnyField); !ok || !whole || x.Kind != plan.Term || numberRe.MatchString(lit.Text) {
			return nil, false
		}
		return &plan.Match{Span: x.Span, Kind: plan.Contains, X: x.X, Pattern: lit, CI: true}, true
	}
	return nil, false
}

// tail is one clause that works on the result of the filters.
type tailClause struct {
	seg    segment
	stages []plan.Stage
	reason plan.Reason // set when the clause has no nodes
}

var tailOrder = map[string]int{clGroupby: 0, clCalculate: 1, clHaving: 2, clSort: 3, clLimit: 4, clTimeslice: 5}

func (r *reader) assemble(segs []segment) {
	var (
		filters  []filterStep
		selects  []segment
		tail     []segment
		junk     []plan.Stage
		grouped  bool
		tailSeen = map[string]bool{}
	)
	for i, s := range segs {
		_, isTail := tailOrder[s.name]
		switch {
		case s.broken && !isTail && s.name != clFrom && s.name != clSelect:
			filters = append(filters, r.filter(s))
		case s.name == "" && i == 0:
			filters = append(filters, r.filter(s))
		case s.name == clWhere:
			filters = append(filters, r.filter(s))
		case s.name == clFrom && r.q.Root.Source.Kind == plan.SourceNone && s.closed && !s.broken:
			span := plan.Span{Start: s.start, End: s.end}
			r.q.Root.Source = &plan.Source{Span: span, Kind: plan.SourceOpaque, Origin: r.opaque(span, plan.DataSource, "")}
		case s.name == clSelect:
			selects = append(selects, s)
		case isTail && !tailSeen[s.name]:
			tailSeen[s.name] = true
			grouped = grouped || s.name == clGroupby || s.name == clCalculate
			tail = append(tail, s)
		default:
			junk = append(junk, r.unreadable(s))
		}
	}
	tailStages := r.tail(tail)
	var selected []plan.Stage
	for _, s := range selects {
		selected = append(selected, r.selection(s, grouped))
	}
	stages := r.filterStages(filters)
	// The other clauses have one meaning wherever they are written: tests,
	// groups, tests of the groups, order, limit. select() names the columns of
	// the result, so it comes last: the steps before it still see every key,
	// the event time among them.
	stages = append(stages, tailStages...)
	stages = append(stages, selected...)
	for _, j := range junk {
		at := slices.IndexFunc(stages, func(st plan.Stage) bool { return st.Pos().Start > j.Pos().Start })
		if at < 0 {
			at = len(stages)
		}
		stages = slices.Insert(stages, at, j)
	}
	r.q.Root.Stages = overlapped(r, stages)
}

// overlapped keeps the whole query as one step when clauses stand between
// the parts of another step, which LEQL does not allow.
func overlapped(r *reader, stages []plan.Stage) []plan.Stage {
	var spans []plan.Span
	for _, st := range stages {
		spans = append(spans, st.Pos())
	}
	if from := r.q.Root.Source; !from.Span.Empty() {
		spans = append(spans, from.Span)
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].Start < spans[j].Start })
	for i := 1; i < len(spans); i++ {
		if spans[i] != spans[i-1] && spans[i].Start < spans[i-1].End {
			r.q.Root.Source = &plan.Source{Kind: plan.SourceNone}
			return []plan.Stage{r.opaque(plan.Span{End: len(r.q.Text)}, plan.Unreadable, "")}
		}
	}
	return stages
}

// selection reads select(key as alias, ...). Vendor rules forbid it beside a
// grouping or calculation.
func (r *reader) selection(s segment, grouped bool) plan.Stage {
	if s.broken || !s.closed {
		return r.unreadable(s)
	}
	span := plan.Span{Start: s.start, End: s.end}
	p := r.parser(s.inner)
	var cols []plan.Col
	for {
		key := p.next()
		if key.kind != tWord && key.kind != tString || key.kind == tWord && strings.Contains(key.text, "*") {
			return r.unreadable(s)
		}
		from := plan.Span{Start: key.start, End: key.end}
		col := plan.Col{Name: key.text, From: keyValue(from, key.text)}
		if p.peek(0).word("as") {
			p.pos++
			alias := p.next()
			if alias.kind != tWord {
				return r.unreadable(s)
			}
			if alias.text != key.text {
				col.Name, col.From = alias.text, readKey(from, key.text)
			}
		}
		col.Span = p.spanFrom(key.start)
		r.refs[key.text] = true
		cols = append(cols, col)
		if p.pos == len(p.toks) {
			break
		}
		if p.expect(",") != nil {
			return r.unreadable(s)
		}
	}
	if grouped {
		return r.opaque(span, plan.NotMapped, clSelect)
	}
	return &plan.Project{Span: span, Mode: plan.Keep, Cols: cols}
}

// tail reads groupby, calculate, having, sort, limit and timeslice in the
// order they apply. From the first one without nodes on, all are kept as one
// step: a later one would otherwise work on another result.
func (r *reader) tail(segs []segment) []plan.Stage {
	sort.SliceStable(segs, func(i, j int) bool { return tailOrder[segs[i].name] < tailOrder[segs[j].name] })
	var (
		clauses []tailClause
		agg     *plan.Aggregate
		slice   bool
	)
	bin := r.timeBin(segs)
	if bin != nil {
		segs = segs[:len(segs)-1]
	}
	for i := 0; i < len(segs); i++ {
		s := segs[i]
		c := tailClause{seg: s}
		if s.broken || !s.closed {
			c.reason = plan.Unreadable
			clauses = append(clauses, c)
			continue
		}
		var err error
		switch s.name {
		case clGroupby, clCalculate:
			a := &plan.Aggregate{Span: plan.Span{Start: s.start, End: s.end}}
			err = r.aggregatePart(a, s)
			// groupby and calculate make one aggregate.
			if s.name == clGroupby && i+1 < len(segs) && segs[i+1].name == clCalculate {
				other := segs[i+1]
				i++
				a.Start, a.End = min(a.Start, other.start), max(a.End, other.end)
				c.seg.start, c.seg.end = a.Start, a.End
				if other.broken || !other.closed {
					err = errSyntax
				} else if e := r.aggregatePart(a, other); err == nil && e != nil {
					err, c.seg.name = e, other.name
				}
			}
			// A grouping without a calculation counts its entries.
			if len(a.Aggs) == 0 {
				a.Aggs = []plan.Agg{{Span: a.Span, Name: fnCount, Fn: plan.AggCount, Native: fnCount}}
			}
			if bin != nil {
				a.Keys = append(a.Keys, *bin)
				a.Start, a.End = min(a.Start, bin.Start), max(a.End, bin.End)
				c.seg.start, c.seg.end = a.Start, a.End
			}
			a.KeepMissing = len(a.Keys) > 0
			agg = a
			c.stages = []plan.Stage{a}
		case clHaving:
			var cond plan.Expr
			if agg == nil {
				err = errUnmapped
			} else if cond, err = r.parser(s.inner).having(agg.Aggs); err == nil {
				c.stages = []plan.Stage{&plan.Filter{Span: plan.Span{Start: s.start, End: s.end}, Cond: cond}}
			}
		case clSort:
			var st *plan.Sort
			if st, err = r.parser(s.inner).sorting(agg); err == nil {
				st.Span = plan.Span{Start: s.start, End: s.end}
				c.stages = []plan.Stage{st}
			}
		case clLimit:
			// The most groups LEQL lists for a key is every group. (Over several
			// keys, a time slice among them, the number is not one of rows.)
			if grouped(agg) && allGroups(s) {
				r.q.Notes = append(r.q.Notes, plan.Notef(plan.Span{Start: s.start, End: s.end}, plan.NoteGroupLimit,
					"LEQL lists at most 10,000 groups for each key; the translation lists all of them. "+approximateGroups))
				coverWith(clauses, s.end)
				break
			}
			var st *plan.Limit
			if st, err = r.parser(s.inner).limit(agg); err == nil {
				st.Span = plan.Span{Start: s.start, End: s.end}
				c.stages = []plan.Stage{st}
			}
		case clTimeslice:
			// The model has no node for the entry time that slices are cut from.
			slice, err = true, errUnmapped
		}
		if errors.Is(err, errUnmapped) {
			c.reason = plan.NotMapped
		} else if err != nil {
			c.reason = plan.Unreadable
		}
		clauses = append(clauses, c)
	}

	first := slices.IndexFunc(clauses, func(c tailClause) bool { return c.reason != "" })
	var reason plan.Reason
	what := ""
	if first >= 0 {
		reason, what = clauses[first].reason, clauses[first].seg.name
	}
	// A timeslice splits the aggregation itself.
	if slice && agg != nil && (first < 0 || reason == plan.NotMapped) {
		first, reason, what = 0, plan.NotMapped, clTimeslice
	}
	var out []plan.Stage
	if first < 0 {
		first = len(clauses)
	}
	var span plan.Span
	for i, c := range clauses[first:] {
		if i == 0 {
			span = plan.Span{Start: c.seg.start, End: c.seg.end}
		}
		span.Start, span.End = min(span.Start, c.seg.start), max(span.End, c.seg.end)
	}
	for _, c := range clauses[:first] {
		// Clauses written out of order: the kept text covers them too.
		if first < len(clauses) && c.seg.end > span.Start && c.seg.start < span.End {
			for _, all := range clauses {
				span.Start, span.End = min(span.Start, all.seg.start), max(span.End, all.seg.end)
			}
			return []plan.Stage{r.opaque(span, reason, what)}
		}
		out = append(out, c.stages...)
	}
	r.assumptions(out, bin)
	out = r.listing(out, segs, first == len(clauses))
	if first < len(clauses) {
		out = append(out, r.opaque(span, reason, what))
	}
	return out
}

// assumptions notes the readings that rest on an assumption.
func (r *reader) assumptions(stages []plan.Stage, bin *plan.Key) {
	groupKeys := 0
	for _, st := range stages {
		switch x := st.(type) {
		case *plan.Aggregate:
			groupKeys = len(x.Keys)
			if slices.ContainsFunc(x.Aggs, func(a plan.Agg) bool { return len(a.Args) == 1 && eventSize(a.Args[0]) }) {
				r.q.Notes = append(r.q.Notes, plan.Notef(x.Span, plan.NoteFunctionNuance,
					"calculate(bytes) counts the bytes of every entry; it is read as the number of characters, which is the same for ASCII text."))
			}
			if bin != nil {
				r.q.Notes = append(r.q.Notes, plan.Notef(bin.Span, "assumed-definition",
					"timeslice(d) is read as buckets of the event time; LEQL cuts its slices from the start of the searched range."))
			}
		case *plan.Sort:
			if len(x.Keys) > 1 || groupKeys > 1 {
				r.q.Notes = append(r.q.Notes, plan.Notef(x.Span, "assumed-definition",
					"sort() is read as one order of all rows: by the calculated value, then by the key."))
			}
		}
	}
}

// defaultGroups says what LEQL lists without a limit(): "By default, LEQL
// limits each group to 40 results" (Rapid7, components page). That is how the
// result is shown and not something the query asks for (ruling R51), so the
// plan keeps every group. Which 40 it lists is stated for calculate(count)
// over one key without sort() only.
func defaultGroups(agg *plan.Aggregate, sorted bool) string {
	listed := "40 groups"
	switch calc := agg.Aggs[0]; {
	case len(agg.Keys) > 1:
		listed = "40 groups for each key"
	case !sorted && calc.Fn == plan.AggCount && len(calc.Args) == 0:
		listed = "the 40 most common groups"
	}
	return "LEQL lists " + listed + " unless the query sets limit(); the translation returns every group."
}

// cuts reports a number of groups below the most LEQL lists: a limit of that
// many keeps every group, in whatever order.
func cuts(n string) bool {
	v, err := strconv.Atoi(n)
	return err == nil && v < plan.MostGroups
}

// listing adds what LEQL says about the rows it lists without the query saying
// it. The order is part of the meaning where a limit() cuts the list (ruling
// R51). complete says that every clause was read.
func (r *reader) listing(stages []plan.Stage, segs []segment, complete bool) []plan.Stage {
	written := func(name string) bool {
		return slices.ContainsFunc(segs, func(s segment) bool { return s.name == name })
	}
	var agg *plan.Aggregate
	var limit *plan.Limit
	at := -1
	for i, st := range stages {
		switch x := st.(type) {
		case *plan.Aggregate:
			agg = x
		case *plan.Limit:
			limit, at = x, i
		}
	}
	switch {
	case agg == nil:
		// "By default, Log Search sorts your query results by most recent event
		// time first" (search your logs page), so a limit keeps the latest.
		if limit != nil && !written(clSort) {
			span := limit.Pos()
			stages[at] = &plan.Top{Span: span, N: limit.N, Keys: []plan.SortKey{{Value: &plan.EventTime{Span: span}, Desc: true, Nulls: plan.NullsLast}}}
		}
	case !grouped(agg):
	case !written(clLimit):
		r.q.Notes = append(r.q.Notes, plan.Notef(agg.Span, plan.NoteGroupLimit, "%s", defaultGroups(agg, written(clSort))))
	case complete && limit != nil && len(agg.Keys) == 1 && !written(clSort) && cuts(limit.N):
		// "The most common username is listed first, followed by the rest of
		// the usernames in descending order from most common to least common"
		// (components page, said of calculate(count)). The order takes the
		// text of the limit() that makes it matter.
		span := limit.Pos()
		calc := agg.Aggs[0]
		if calc.Fn != plan.AggCount || len(calc.Args) > 0 {
			r.q.Notes = append(r.q.Notes, plan.Notef(span, "assumed-definition",
				"LEQL is read as listing the groups with the largest calculated value first; Rapid7 says so for calculate(count) only."))
		}
		order := &plan.Sort{Span: span, Keys: []plan.SortKey{{Value: &plan.Field{Span: span, Name: calc.Name}, Desc: true}}}
		stages = slices.Insert(stages, at, plan.Stage(order))
	}
	return stages
}

func (r *reader) aggregatePart(a *plan.Aggregate, s segment) error {
	p := r.parser(s.inner)
	if s.name == clGroupby {
		names, glob, err := p.names()
		if err != nil {
			return err
		}
		for _, n := range names {
			r.refs[n.text] = true
			at := plan.Span{Start: n.start, End: n.end}
			a.Keys = append(a.Keys, plan.Key{Span: at, Name: n.text, Value: keyValue(at, n.text)})
		}
		if glob {
			return errUnmapped
		}
		return nil
	}
	agg, err := p.calculation()
	if err != nil {
		return err
	}
	for _, arg := range agg.Args {
		r.reads(arg)
	}
	a.Aggs = append(a.Aggs, agg)
	return p.done()
}

// timeBin reads a timeslice of a fixed duration as a grouping key of the
// aggregation. A number of slices depends on the searched time range, and
// having, sort and limit act on the slices in a way the model does not say:
// those keep the whole aggregation as text. segs is in execution order.
func (r *reader) timeBin(segs []segment) *plan.Key {
	if slices.ContainsFunc(segs, func(s segment) bool { return s.name == clGroupby }) {
		segs = slices.DeleteFunc(slices.Clone(segs), func(s segment) bool { return s.name == clLimit && allGroups(s) })
	}
	n := len(segs)
	if n < 2 {
		return nil
	}
	for i, s := range segs {
		timed := s.name == clTimeslice
		if s.broken || !s.closed || timed != (i == n-1) || !timed && s.name != clGroupby && s.name != clCalculate {
			return nil
		}
		// An unreadable grouping or calculation keeps the text as it was.
		if !timed && r.aggregatePart(&plan.Aggregate{}, s) != nil {
			return nil
		}
	}
	s := segs[n-1]
	if len(s.inner) != 1 || s.inner[0].kind != tWord || !durationRe.MatchString(s.inner[0].text) {
		return nil
	}
	t := s.inner[0]
	at := plan.Span{Start: t.start, End: t.end}
	return &plan.Key{Span: plan.Span{Start: s.start, End: s.end}, Name: plan.TimeName, Value: &plan.Call{
		Span: at, Fn: plan.FnBin, Native: clTimeslice, Lang: plan.LEQL,
		Args: []plan.Expr{&plan.EventTime{Span: at}, &plan.Lit{Span: at, Kind: plan.Duration, Text: strings.ToLower(t.text)}},
	}}
}

// hasList reports an IN or IIN list among the tokens of a clause. A list of one
// value reads as a plain comparison, so the condition cannot tell.
func hasList(toks []token) bool {
	for i := 1; i < len(toks); i++ {
		if toks[i].is("[") && (toks[i-1].word("in") || toks[i-1].word("iin")) {
			return true
		}
	}
	return false
}

// isKey reports a value that the text of a key reads into.
func isKey(e plan.Expr) bool {
	switch e.(type) {
	case *plan.Field, *plan.Index:
		return true
	}
	return false
}

// coverWith makes the last step read so far own the text up to end: a clause
// that is no step of its own says something about that step.
func coverWith(clauses []tailClause, end int) {
	for i := len(clauses) - 1; i >= 0; i-- {
		if len(clauses[i].stages) == 0 {
			continue
		}
		switch x := clauses[i].stages[len(clauses[i].stages)-1].(type) {
		case *plan.Aggregate:
			x.End = max(x.End, end)
		case *plan.Filter:
			x.End = max(x.End, end)
		case *plan.Sort:
			x.End = max(x.End, end)
		}
		clauses[i].seg.end = max(clauses[i].seg.end, end)
		return
	}
}
