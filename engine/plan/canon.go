package plan

import (
	"math"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Loose names the details a comparison with Canon leaves out. A translation
// that carries a note has declared one such difference; its result is compared
// without that detail and with every other one.
type Loose struct {
	// Terms: a whole-term test and a test for the text at any place are one
	// test (note "term-match").
	Terms bool
	// Case: a test that ignores letter case and one that does not are one test
	// (note "case-sensitivity").
	Case bool
	// Missing: every field has a value (note "missing-values").
	Missing bool
	// Order: where rows without a sort key go, and whether the values a step
	// assigns see each other (notes "row-order" and "assignment-order").
	Order bool
	// KeyCopies: the query is compared with one of Kusto, whose join lists
	// the key of the other side under the key's name with a 1 behind it, and
	// is not Kusto's itself. A copy of the key under that name, the last
	// step of the other side, is left out of it where no step names the
	// copy and the rows have no column of that name before it. See
	// keyCopiesLeft.
	KeyCopies bool
	// OrderKept: the ends of an order that this query states (Unsorted, the
	// row with the greatest value of a key) are left out: the other side
	// may keep an order where this one ends it. See CanonBoth.
	OrderKept bool
	// AnyOrder: the language of the source gives its rows no order of their
	// own (KQL), so a step of the source that reads an order the source
	// does not state takes any rows. See CanonBoth.
	AnyOrder bool
	// GroupLimit: the target lists no more than MostGroups groups (note
	// "group-limit"): a limit of that many groups or more is no limit.
	GroupLimit bool
	// Listed: the order in which the result lists its rows does not count
	// (note "list-order"): a sort that no later step reads is left out of
	// both (see unlisted). Which rows there are still counts. A result that
	// sorts what its source lists in no order needs no note: see CanonBoth.
	Listed bool
	// Empty: a field without a value and a field with empty text are the
	// same. One of the two languages cannot tell them apart: a text field of
	// KQL is never missing, it is empty.
	Empty bool
	// Dialect: whether the dot of a regular expression also stands for a line
	// break (note "regex-dialect").
	Dialect bool
	// Nulls: where rows without a sort key go. The source leaves it open, so
	// every place is right.
	Nulls bool
	// Names: what the result of an aggregation is called (note
	// "column-name"): a language that cannot name it gives it its own name.
	Names bool
	// Format: the letters with which a time is written as text or read from
	// it (note "time-format"): which time it is still counts.
	Format bool
	// AnyRow: the value of the first or the last row of a group is the value
	// of any row. The source asks for any row, so every row is right.
	AnyRow bool
	// Unordered: the first rows of rows in no order are any rows. The source
	// states no order and limits its rows, so the first rows in every order
	// are right. It is set for the result alone: a sort in the form of such
	// a source is the one that finds a row it asks for (firstRow).
	Unordered bool
	// EventText: the field RawName is the text of the event (note
	// "event-text"): a language without a field for that text is written
	// with this name.
	EventText bool
	// Lists: a list of values and the values joined into one list are one
	// function (note "flat-lists"): a language without lists inside lists
	// holds a list of lists as one list.
	Lists bool
	// Counted: a grouping that lists its keys alone and one that also counts
	// the rows of each are one step, where no later step reads the count
	// (note "group-count"): a language that cannot list the values of a
	// field without a calculation counts their rows. The count is left out
	// of the plan this is set for, so it is set for a translation alone and
	// never for its source: a count the source asks for has to be there.
	Counted bool
	// Nuance: a function of one language and the canonical function that
	// stands for it but for a named detail are one function (note
	// "function-nuance", see Nearly).
	Nuance bool
}

// Canon renders what q means: two plans that are the same query by the rules
// of this package give the same text, whatever their language and whatever
// freedom a reader or writer has in spelling it. It is how a translation is
// checked against its source: the plan of the translated text, read by the
// target's own reader, must have the Canon of the plan it was written from.
//
// Not part of the text: the language, the data source (a name in one
// language is a placeholder in every other), comments and rule metadata, and
// steps kept for a reason that does not change results. Spellings that are
// made one:
//
//   - a binding and its value (InlineLets);
//   - the order of the items of And and Or, nesting, and the forms Simplify
//     makes one; two filters in a row and one filter with both tests;
//   - an Or of equality tests on one value and a list test, also negated;
//   - a comparison with the literal on the left;
//   - a wildcard pattern that says contains, starts with, ends with or equals,
//     and a regular expression that says no more than a wildcard pattern;
//   - a span of time in another unit;
//   - Top and Sort followed by Limit;
//   - assignments in one step or in several, where that is the same;
//   - Extract and one extract call per capture group; the two ways to name a
//     capture group; a time format in one piece or joined from pieces;
//   - an aggregation that drops the rows without a key, and one that keeps
//     them after a test that the keys have a value. A key without a value
//     and a key that is empty text are the same here: a language whose text
//     fields are never missing (KQL) can only say the second;
//   - the event time of the earliest row and the smallest event time; the
//     value of the earliest row and the value where the event time is
//     smallest; the same for the latest;
//   - a join that uses the first match only, and a join with a right side
//     that has one row per key;
//   - marks that change nothing (an optional field, the missing-key rule of an
//     aggregation whose keys all have a value);
//   - a bound relative to the moment the query runs, with or without the
//     bound itself: that moment is not part of the query, so no row can be
//     told to lie on it;
//   - a regular expression for the whole value and one fixed at both ends,
//     flags in its text and marks on the test, a backslash nobody needs, one
//     that is plain text and the plain test, and one that spells a term test
//     (text between characters that are no letter or digit, or an end);
//   - a test another test already says (a and (a or b); a field is not empty
//     beside a test that holds only for a field with text);
//   - a field used as a test and the field being true;
//   - text without letter case in capitals or not, and the same test on the
//     lower-case value;
//   - count(x) and the rows in which x has a value; an aggregate of a value
//     that is missing outside a condition and that aggregate of the rows of
//     the condition;
//   - a key computed or filled with empty text in the grouping or in a step
//     before it, and the order of the keys;
//   - a column computed in a list of columns or assigned before it; a join
//     that takes one left row per key and one row per key before the join; a
//     lookup table with its columns and the query that keeps them;
//   - a text that holds JSON and its parsed value.
//
// Equal texts mean the same query. Different texts are a difference to look
// at: the form does not know every equivalence.
func Canon(q *Query, loose Loose) string { return Dump(canonical(q, loose)) }

// CanonBoth returns the canonical forms of a source and of a result that is
// to be the same query: Canon of each, with one more thing the same. The
// result may state an order of rows that its source does not ask for.
//
// A sort that nothing reads but the list of the rows gives that list one of
// the orders its source leaves open. A sort that a step reads (a dedup, a
// limit, a running value, the values of a group in row order) says which
// rows that step takes, and the result may say so only where the source
// takes any rows there: where the language of the source gives its rows no
// order of their own (Loose.AnyOrder). A source in another language that
// states no order before such a step has the order of its language there (a
// reader states it wherever it can name it), and the rows of that order are
// not known to be the rows of the result's.
//
// Where the two forms differ, sorts of the result are left out of the plan
// as it was read (of the first rows of a sort, the sort: they are the first
// rows then), and the form is made of what is left: if the source is
// the same query as that, the result returns what the source asks for. A
// sort stays where an order stated before it may still hold (it then
// replaces an order, it does not add one). The other way round is a
// difference: a result that does not sort where its source does.
//
// The same holds for an order that ends (Unsorted): the result may keep an
// order where its source ends one. So the source is compared as it stands,
// and where that differs, with the ends of its orders left out. An order
// that the result ends and its source keeps stays a difference.
//
// A copy of a join key that a query of another language states is the column
// a Kusto join lists by itself (Loose.KeyCopies, set for the query that is
// not Kusto's). The Kusto query may state that copy itself, as a step of its
// own: where the forms differ with the copies left out, the two queries are
// compared with every copy as it stands.
//
// When the forms stay different, got is the form of the result as it stands.
func CanonBoth(source, result *Query, asked, loose Loose) (want, got string) {
	want, got = canonEither(source, result, asked, loose)
	if want == got || !asked.KeyCopies && !loose.KeyCopies {
		return want, got
	}
	asked.KeyCopies, loose.KeyCopies = false, false
	if w, g := canonEither(source, result, asked, loose); w == g {
		return w, g
	}
	return want, got
}

// canonEither is CanonBoth for one reading of the copies of join keys: the
// source as it stands, or with the ends of its orders left out.
func canonEither(source, result *Query, asked, loose Loose) (want, got string) {
	want, got = canonBoth(source, result, asked, loose)
	if want == got {
		return want, got
	}
	kept := asked
	kept.OrderKept = true
	if w, g := canonBoth(source, result, kept, loose); w == g {
		return w, g
	}
	return want, got
}

// canonBoth is CanonBoth for one reading of the source.
func canonBoth(source, result *Query, asked, loose Loose) (want, got string) {
	form := canonical(source, asked)
	want, got = Dump(form), Canon(result, loose)
	if want == got {
		return want, got
	}
	in := InlineLets(result).Query
	places := sortPlaces(in)
	// A source that states no order anywhere has none that a sort of the
	// result could replace. Its form states the orders that come with a
	// step: the row with the greatest value, of all rows or of a key, is
	// the first row of the order by that value.
	stated := sorting(Pipelines(source)) || sorting(Pipelines(form))
	for _, chosen := range choices(len(places)) {
		if spared := withoutSorts(in, places, chosen, stated, loose.AnyOrder); spared != nil && Canon(spared, loose) == want {
			return want, want
		}
	}
	return want, got
}

// sortPlace is the place of a sort in a query: its pipeline, counted as
// Pipelines lists them, and its step in that pipeline.
type sortPlace struct{ pipeline, stage int }

// sortPlaces returns the places of the sorts of q: a sort, and the first
// rows of a sort (Top).
func sortPlaces(q *Query) []sortPlace {
	var out []sortPlace
	for n, p := range Pipelines(q) {
		for i, st := range p.Stages {
			switch st.(type) {
			case *Sort, *Top:
				out = append(out, sortPlace{n, i})
			}
		}
	}
	return out
}

// mostSortsTried bounds the sorts of which every combination is tried.
const mostSortsTried = 6

// choices returns the sets of n sorts to leave out, each as the list of the
// sorts in it: every set of up to mostSortsTried sorts, and of more only all
// of them and each one alone.
func choices(n int) [][]int {
	var out [][]int
	if n > mostSortsTried {
		all := make([]int, n)
		for i := range all {
			all[i] = i
			out = append(out, []int{i})
		}
		return append(out, all)
	}
	for set := 1; set < 1<<n; set++ {
		var chosen []int
		for i := 0; i < n; i++ {
			if set&(1<<i) != 0 {
				chosen = append(chosen, i)
			}
		}
		out = append(out, chosen)
	}
	return out
}

// withoutSorts returns a copy of q without the chosen of its sorts, or nil
// when one of them may not be left out: the source states an order somewhere
// (stated) and one may be stated before the sort, or a step reads its order
// and the source has an order of its own (anyOrder says it has none). The
// first rows of a sort without the sort are the first rows: the limit stays
// and reads the order.
func withoutSorts(q *Query, places []sortPlace, chosen []int, stated, anyOrder bool) *Query {
	out := Copy(q)
	pipelines := Pipelines(out)
	// From the last step of a pipeline to the first, so that the steps
	// before keep their numbers.
	limited := make([]bool, len(chosen))
	for n := len(chosen) - 1; n >= 0; n-- {
		at := places[chosen[n]]
		p := pipelines[at.pipeline]
		if top, ok := p.Stages[at.stage].(*Top); ok {
			p.Stages[at.stage], limited[n] = &Limit{Span: top.Span, N: top.N}, true
			continue
		}
		p.Stages = slices.Delete(p.Stages, at.stage, at.stage+1)
	}
	left := map[int]int{}
	for n, place := range chosen {
		at := places[place]
		p := pipelines[at.pipeline]
		stage := at.stage - left[at.pipeline]
		if !limited[n] {
			left[at.pipeline]++
		}
		if stated && orderStated(out, p, stage) {
			return nil
		}
		if !anyOrder && (p != out.Root || readsOrder(p.Stages[stage:])) {
			return nil
		}
	}
	return out
}

// orderStated reports whether an order of rows may be stated where step at
// of p stands: by a step before it, or by another pipeline that its rows
// come from (the source, a binding still in place).
func orderStated(q *Query, p *Pipeline, at int) bool {
	return stated(p.Stages[:at], q.Lets, p.Source, false)
}

// arranges reports whether a step may give rows an order: one that states
// it (orders), or one that comes with the step and that no sort states: the
// items of a list in the order of the list, the matches of a sequence in
// the order of its language.
func arranges(st Stage) bool {
	switch st.(type) {
	case *Expand, *Sequence:
		return true
	}
	return orders(st)
}

// stepOf reports whether one of the steps of the pipelines is of a kind.
func stepOf(pipelines []*Pipeline, kind func(Stage) bool) bool {
	return slices.ContainsFunc(pipelines, func(p *Pipeline) bool { return slices.ContainsFunc(p.Stages, kind) })
}

// stated reports whether the rows may be in an order after the steps of a
// pipeline with that source: a step gives them one and no step after it
// ends it, or they start in one (the source is a query that gives one, or a
// binding still in place does).
//
// The order is one that a sort states. With own it is also one that comes
// with a step (arranges): a step that reads the order of its rows reads
// that one too, while the list of the rows is asked for in no order but a
// stated one.
//
// The groups of an aggregation come in no order, one row is in every order,
// and a branch and the other side of a join bring the order they have: the
// matches of a row come in the order of that side, unless a row has one
// match at most (oneMatch).
func stated(stages []Stage, lets []*Let, source *Source, own bool) bool {
	gives := orders
	if own {
		gives = arranges
	}
	for i := len(stages) - 1; i >= 0; i-- {
		st := stages[i]
		if gives(st) {
			return true
		}
		switch x := st.(type) {
		case *Sequence, *Unsorted, *Pivot, *Totals, *Transaction, *MakeSeries, *TopNested:
			return false
		case *Aggregate:
			if x.Scope == PerGroup {
				return false
			}
		case *Limit:
			if x.N == "1" {
				return false
			}
		}
		if sides(st, gives) {
			return true
		}
	}
	return stepOf(Pipelines(&Query{Lets: lets, Root: &Pipeline{Source: source}}), gives)
}

// sides reports whether the rows that a step takes from another pipeline
// may bring an order of a kind: the rows of a branch, the matches of a row
// of a join where a row may have several, the rows of a join that returns
// those of its other side.
func sides(st Stage, gives func(Stage) bool) bool {
	if join, ok := st.(*Join); ok && oneMatch(join) && !otherRows(join.Kind) {
		return false
	}
	for _, sub := range SubPipelines(st) {
		if stepOf(Pipelines(&Query{Root: sub}), gives) {
			return true
		}
	}
	return false
}

// otherRows reports whether a join of a kind returns rows of its other
// side: the ones with a match or without one, or those beside its own.
func otherRows(kind JoinKind) bool {
	switch kind {
	case JoinRightSemi, JoinRightAnti, JoinRightOuter, JoinFullOuter:
		return true
	}
	return false
}

// oneMatch reports whether a row has one match at most on the other side of
// a join: the join takes the first one, or that side keeps one row for
// every combination of the keys, or of some of them, and no step after
// that gives a key another value.
func oneMatch(x *Join) bool {
	if x.FirstMatch {
		return true
	}
	if x.Right == nil {
		return false
	}
	keys := map[string]bool{}
	for _, key := range x.Keys {
		keys[key.Right] = true
	}
	among := func(names []string) bool {
		return !slices.ContainsFunc(names, func(name string) bool { return !keys[name] })
	}
	for i := len(x.Right.Stages) - 1; i >= 0; i-- {
		switch st := x.Right.Stages[i].(type) {
		case *Filter, *Sort, *Limit, *Unsorted:
		case *Project:
			if !plainKeep(st) {
				return false
			}
		case *Extend:
			for _, set := range st.Sets {
				if !keys[set.Name] {
					continue
				}
				// A key that is the copy of a field is that field.
				from, copied := set.Value.(*Field)
				if !copied {
					return false
				}
				delete(keys, set.Name)
				keys[from.Name] = true
			}
		case *Dedup:
			names, plain := fieldNames(st.Keys)
			return plain && (st.N == "" || st.N == "1") && among(names)
		case *Aggregate:
			names := make([]string, len(st.Keys))
			for j, key := range st.Keys {
				names[j] = key.Name
			}
			return st.Scope == PerGroup && among(names)
		default:
			return false
		}
	}
	return false
}

// fieldNames returns the names of fields that are read as they are; plain
// is false when one of the values is something else.
func fieldNames(values []Expr) (names []string, plain bool) {
	for _, e := range values {
		name, ok := fieldName(e)
		if !ok {
			return nil, false
		}
		names = append(names, name)
	}
	return names, true
}

// orders reports whether a step may state an order of rows: a sort, the
// first rows of one, and a step of a kind that is not known to keep the
// order its rows come in or to end it.
func orders(st Stage) bool {
	switch st.(type) {
	case *Filter, *Extend, *Project, *Extract, *Expand, *Lookup, *Dedup, *Limit, *Join, *Union, *Aggregate, *Sequence, *Unsorted:
		return false
	}
	return true
}

// sorting reports whether a step of one of the pipelines may state an order.
func sorting(pipelines []*Pipeline) bool { return stepOf(pipelines, orders) }

// readsOrder reports whether one of the steps reads the order its rows come
// in, before a step states another order or ends it. The list of the rows at
// the end reads no order that anything asks for. A sort states an order by
// its keys alone: the order among rows that are equal in them is no part of
// it, on either side. A step of a kind that is not known here may read the
// order.
func readsOrder(stages []Stage) bool {
	for _, st := range stages {
		switch x := st.(type) {
		case *Sort, *Top, *Unsorted:
			return false
		case *Filter, *Extend, *Project, *Extract, *Expand, *Lookup:
			// A function the plan does not know may read the rows around.
			if readsWholeRow(st) {
				return true
			}
		case *Aggregate:
			if x.Scope == Running || inRowOrder(x) {
				return true
			}
			if x.Scope == PerGroup {
				return false
			}
		default:
			return true
		}
	}
	return false
}

// inRowOrder reports whether an aggregation computes a value from the order
// of the rows of a group: its first or last row, its values one after
// another, or a function the plan does not know.
func inRowOrder(x *Aggregate) bool {
	for _, a := range x.Aggs {
		switch a.Fn {
		case AggFirst, AggLast, AggList, "":
			return true
		}
	}
	return false
}

// canonical returns the query that Canon dumps.
func canonical(q *Query, loose Loose) *Query {
	in := NormalizeNamedFillnull(NormalizeStringPresence(InlineLets(q).Query))
	if loose.KeyCopies {
		in = keyCopiesLeft(in)
	}
	c := canon{loose: loose, lets: in.Lets}
	out := &Query{Root: c.pipeline(in.Root)}
	if out.Root != nil {
		// The list of the rows is asked for in the order that a sort
		// states and in no other: the end of an order that only comes with
		// a step (arranges) says nothing before it.
		if i := lastEnd(out.Root.Stages); i >= 0 && !stated(out.Root.Stages[:i], in.Lets, in.Root.Source, false) {
			out.Root.Stages = unended(out.Root.Stages)
		}
	}
	if loose.Listed && out.Root != nil {
		out.Root.Stages = unlisted(out.Root.Stages)
	}
	if loose.Counted && out.Root != nil {
		// A count that only a sort read which is left out by now is read
		// by no step.
		for i, st := range out.Root.Stages {
			out.Root.Stages[i] = uncounted(st, out.Root.Stages[i+1:])
		}
	}
	for _, let := range in.Lets {
		l := *let
		l.Value = c.expr(let.Value)
		l.Table = c.pipeline(let.Table)
		out.Lets = append(out.Lets, &l)
	}
	return out
}

// keyCopiesLeft returns q without the copies of join keys that only list a
// column (Loose.KeyCopies): the last step of the other side of a join that
// returns both sides assigns the name of the key with a 1 behind it from that
// key, the key has one name on both sides, no step of the query names the
// copy, and the rows have no column of that name before it, on either side
// (madeBefore): a copy over a column is another value under that name, not a
// column more. A step behind the join replaces the copy and the column that
// Kusto lists alike, and a query whose rows do not reach the join has no
// column of its rows.
func keyCopiesLeft(q *Query) *Query {
	out := Copy(q)
	pipelines := Pipelines(out)
	// Every copy is looked at with the others in place: one that is left
	// out is still a column of the rows behind its join.
	type side struct {
		right *Pipeline
		sets  []Assign
	}
	var left []side
	for _, p := range pipelines {
		for i, st := range p.Stages {
			join, ok := st.(*Join)
			if !ok || join.Right == nil || !bothSides(join.Kind) || len(join.Right.Stages) == 0 {
				continue
			}
			last := len(join.Right.Stages) - 1
			copies, ok := join.Right.Stages[last].(*Extend)
			if !ok {
				continue
			}
			listed := func(set Assign) bool {
				from, ok := set.Value.(*Field)
				return ok && set.Name == from.Name+"1" && slices.Contains(join.Keys, JoinKey{Left: from.Name, Right: from.Name}) &&
					!mentions(pipelines, set.Name) && !madeBefore(join.Right, last, set.Name) && !madeBefore(p, i, set.Name)
			}
			if sets := slices.DeleteFunc(slices.Clone(copies.Sets), listed); len(sets) < len(copies.Sets) {
				left = append(left, side{join.Right, sets})
			}
		}
	}
	for _, s := range left {
		last := len(s.right.Stages) - 1
		if len(s.sets) == 0 {
			s.right.Stages = s.right.Stages[:last:last]
			continue
		}
		rest := *s.right.Stages[last].(*Extend)
		rest.Sets = s.sets
		s.right.Stages[last] = &rest
	}
	return out
}

// bothSides reports whether a join of a kind returns the columns of both of
// its sides.
func bothSides(kind JoinKind) bool {
	switch kind {
	case JoinInner, JoinInnerUnique, JoinLeftOuter, JoinRightOuter, JoinFullOuter:
		return true
	}
	return false
}

// mentions reports whether a step of the pipelines names a column: it reads
// it, lists it, joins on it, or may read any column there is (a step kept as
// text, a list of columns by pattern, a function over the whole row).
func mentions(pipelines []*Pipeline, name string) bool {
	for _, p := range pipelines {
		for _, st := range p.Stages {
			if slices.Contains(StageReads(st), name) || readsWholeRow(st) {
				return true
			}
			switch x := st.(type) {
			case *Opaque:
				return true
			case *Project:
				if slices.ContainsFunc(x.Cols, func(col Col) bool { return col.Glob }) {
					return true
				}
			case *Join:
				if slices.ContainsFunc(x.Keys, func(key JoinKey) bool { return key.Right == name }) {
					return true
				}
			}
		}
	}
	return false
}

type canon struct {
	loose Loose
	// made holds the columns that the steps before the one at hand made or
	// changed in the pipeline at hand; madeAny says that one of them may
	// have made any column (an aggregation, a join, rows of another query).
	made    map[string]bool
	madeAny bool
	// filled holds the keys of the pipeline at hand that an earlier step
	// gave empty text where they have no value (see unfilled and stays);
	// fresh, the ones the step at hand does.
	filled, fresh map[string]bool
	// lets are the bindings of the query that are still in place, from the
	// source of the pipeline at hand: its rows may start in an order (see
	// stated).
	lets []*Let
	from *Source
}

func (c *canon) pipeline(p *Pipeline) *Pipeline {
	if p == nil {
		return nil
	}
	out := &Pipeline{Source: c.source(p.Source)}
	defer func(filled, fresh, made map[string]bool, madeAny bool, from *Source) {
		c.filled, c.fresh, c.made, c.madeAny, c.from = filled, fresh, made, madeAny, from
	}(c.filled, c.fresh, c.made, c.madeAny, c.from)
	c.from = p.Source
	c.filled = map[string]bool{}
	// Only the fields of a data set are fields of the source: the rows of
	// another query bring the columns that query made.
	c.made = map[string]bool{}
	c.madeAny = brings(p.Source, c.made)
	// Normalize raw assignments before stage splits them: mixed Extend stages
	// must not become eligible count copies one assignment at a time.
	stages := NormalizeCountCopies(p.Stages)
	for i, st := range stages {
		if c.loose.Counted {
			st = uncounted(st, stages[i+1:])
		}
		names, all := Defines(st)
		for _, part := range c.stage(st) {
			c.fresh = map[string]bool{}
			out.Stages = c.add(out.Stages, part)
			// What was filled before the step may end with it; what the
			// step itself needed filled is filled after it.
			c.stays(part)
			for name := range c.fresh {
				c.filled[name] = true
			}
		}
		// What the step makes is made for the steps after it.
		c.madeAny = c.madeAny || all
		for _, name := range names {
			c.made[name] = true
		}
	}
	out.Stages = canonicalColumns(out.Stages)
	if c.loose.Names {
		out.Stages = unnamed(out.Stages)
	}
	return out
}

// brings puts the columns that the rows of a source bring beyond the fields
// of its data into made, and reports whether they may bring any column. A
// data set brings none, a union what the steps of its sides make.
func brings(s *Source, made map[string]bool) (all bool) {
	if s == nil {
		return false
	}
	switch s.Kind {
	case SourceNone, SourceNamed:
		return false
	case SourceUnion:
		for _, sub := range s.Sub {
			if sub == nil {
				continue
			}
			if brings(sub.Source, made) {
				return true
			}
			for _, st := range sub.Stages {
				names, all := Defines(st)
				if all {
					return true
				}
				for _, name := range names {
					made[name] = true
				}
			}
		}
		return false
	}
	return true
}

// other is the form for the steps of another pipeline: the keys filled in
// this one say nothing there, and its rows start from its own source.
func (c *canon) other(p *Pipeline) *canon {
	return &canon{loose: c.loose, filled: map[string]bool{}, fresh: map[string]bool{}, made: map[string]bool{}, lets: c.lets, from: p.Source}
}

// stays keeps the filled keys (c.filled) across a step that follows the
// fill: a key stays filled until a step gives the field another value, drops
// it, or brings rows that never saw the fill.
func (c *canon) stays(st Stage) {
	if len(c.filled) == 0 {
		return
	}
	only := func(keep func(name string) bool) {
		for name := range c.filled {
			if !keep(name) {
				delete(c.filled, name)
			}
		}
	}
	none := func(string) bool { return false }
	without := func(names ...string) {
		for _, name := range names {
			delete(c.filled, name)
		}
	}
	switch x := st.(type) {
	case *Filter, *Sort, *Limit, *Top, *Dedup, *Unsorted:
	case *Join:
		switch x.Kind {
		case JoinInner, JoinInnerUnique, JoinLeftOuter, JoinLeftSemi, JoinLeftAnti:
			// Every row is a row of this side with its own fields.
		default:
			only(none)
		}
	case *Extend:
		for _, set := range x.Sets {
			without(set.Name)
		}
	case *Project:
		switch x.Mode {
		case Keep:
			only(func(name string) bool { return keeps(x, name) })
		case Drop, Rename:
			for _, col := range x.Cols {
				if col.Glob {
					only(none)
					return
				}
				without(col.Name)
				if f, ok := col.From.(*Field); ok {
					without(f.Name)
				}
			}
		}
	case *Aggregate:
		if x.Scope != PerGroup {
			for _, agg := range x.Aggs {
				without(agg.Name)
				without(agg.Names...)
			}
			return
		}
		only(func(name string) bool {
			for _, key := range x.Keys {
				if key.Name == name {
					return key.Value == nil
				}
			}
			return false
		})
	case *Extract:
		without(x.Names...)
	case *Expand:
		// Every row it makes has the other fields of the row it came from.
		if len(x.Fields) > 0 {
			without(x.Fields...)
		} else {
			without(x.Field)
		}
	case *Lookup:
		if x.Out == nil {
			only(none)
			return
		}
		for _, col := range x.Out {
			without(col.Name)
		}
	default:
		only(none)
	}
}

// unnamed calls every result of an aggregation and every key it computes by
// what it computes, in the aggregation and in the steps that read it after
// it: the name itself is not compared (Loose.Names).
func unnamed(stages []Stage) []Stage {
	names := map[string]string{}
	read := func(e Expr) Expr {
		if f, ok := e.(*Field); ok {
			if to, renamed := names[f.Name]; renamed {
				return &Field{Name: to}
			}
		}
		return e
	}
	out := make([]Stage, len(stages))
	for i, st := range stages {
		st = MapStage(st, read)
		switch x := st.(type) {
		case *Aggregate:
			for j, key := range x.Keys {
				if to, renamed := names[key.Name]; renamed && key.Value == nil {
					x.Keys[j].Name = to
				}
			}
			if x.Scope == PerGroup {
				names = map[string]string{}
			}
			// A key that is computed is called by what it computes too.
			for j, key := range x.Keys {
				if key.Value != nil {
					to := DumpExpr(key.Value)
					names[key.Name], x.Keys[j].Name = to, to
				}
			}
			sort.SliceStable(x.Keys, func(i, j int) bool { return x.Keys[i].Name < x.Keys[j].Name })
			for j, a := range x.Aggs {
				one := DumpStage(&Aggregate{Aggs: []Agg{{Fn: a.Fn, Native: a.Native, Args: a.Args, Cond: a.Cond, Max: a.Max}}})
				to := strings.TrimSuffix(strings.TrimPrefix(one, "aggregate by [] ["+dumpName("")+"="), "]")
				names[a.Name], x.Aggs[j].Name = to, to
			}
		case *Project:
			for j, col := range x.Cols {
				if to, renamed := names[col.Name]; renamed && !col.Glob {
					x.Cols[j].Name = to
				}
			}
		case *Extend:
			// A field that is set again is no longer the result.
			for _, set := range x.Sets {
				delete(names, set.Name)
			}
		}
		out[i] = st
	}
	return out
}

// source keeps what a data source says about the rows beyond its name.
func (c *canon) source(s *Source) *Source {
	if s == nil {
		return &Source{Kind: SourceNone}
	}
	switch s.Kind {
	case SourceUnion:
		out := &Source{Kind: SourceUnion}
		plain := true
		for _, sub := range s.Sub {
			sub = c.pipeline(sub)
			if len(sub.Stages) > 0 || sub.Source.Kind != SourceNone {
				plain = false
			}
			out.Sub = append(out.Sub, sub)
		}
		if plain {
			// Several named sets of rows and nothing else: a data source.
			return &Source{Kind: SourceNone}
		}
		return out
	case SourceLet:
		return &Source{Kind: SourceLet, Names: append([]string(nil), s.Names...), Args: c.list(s.Args)}
	case SourceRows:
		out := &Source{Kind: SourceRows, Names: append([]string(nil), s.Names...)}
		for _, row := range s.Rows {
			out.Rows = append(out.Rows, c.list(row))
		}
		return out
	case SourceOpaque:
		out := &Source{Kind: SourceOpaque}
		if s.Origin != nil {
			origin := *s.Origin
			origin.Span = Span{}
			out.Origin = &origin
		}
		return out
	}
	return &Source{Kind: SourceNone}
}

func (c *canon) list(in []Expr) []Expr {
	if in == nil {
		return nil
	}
	out := make([]Expr, len(in))
	for i, item := range in {
		out[i] = c.expr(item)
	}
	return out
}

// stage returns the canonical stages of one stage: none for a step that
// changes no result, two for a Top, one per assignment where an Extend can be
// split.
func (c *canon) stage(st Stage) []Stage {
	if o, ok := st.(*Opaque); ok && !o.Reason.Lossy() {
		return nil
	}
	if x, ok := st.(*Extend); ok && x.Sequential && len(x.Sets) > 1 {
		// Each value sees the fields set to its left: for it they are
		// columns the query made, not fields of the source.
		var out []Stage
		for _, set := range x.Sets {
			out = append(out, c.stage(&Extend{Span: x.Span, Sets: []Assign{set}})...)
			c.made[set.Name] = true
		}
		return out
	}
	st = MapStage(st, c.node)
	if x, ok := st.(*Lookup); ok {
		st = lookedUp(x)
	}
	switch x := st.(type) {
	case *Filter:
		x.Cond = test(x.Cond)
		if value, ok := truth(x.Cond); ok && value {
			return nil
		}
	case *Extend:
		return c.assignments(x)
	case *Project:
		// A column computed in the list is assigned first and then kept.
		var sets []Assign
		for i, col := range x.Cols {
			if x.Mode == Keep && col.From != nil && !col.Glob {
				sets = append(sets, Assign{Name: col.Name, Value: col.From})
				x.Cols[i].From = nil
			}
		}
		if len(sets) > 0 {
			return append(c.assignments(&Extend{Sets: sets}), x)
		}
	case *Aggregate:
		x.Keys = once(x.Keys)
		if c.loose.Missing || len(x.Keys) == 0 {
			x.KeepMissing = false
		}
		if x.Window == "" || len(x.Keys) == 0 {
			// One window, or none to count rows in.
			x.AcrossKeys = false
		}
		// Complete field tuples with their original names carry no renaming.
		if x.Scope == PerGroup {
			for i := range x.Aggs {
				a := &x.Aggs[i]
				if _, valid := rowProjectionShape(*a, x.Keys); !valid {
					continue
				}
				same := true
				for j, arg := range a.Args {
					name, ok := fieldName(arg)
					same = same && ok && name == a.Names[j]
				}
				if same {
					a.Names = nil
				}
			}
		}
		if first := c.firstRow(x); first != nil {
			return first
		}
		for i := range x.Aggs {
			c.rows(&x.Aggs[i])
			byTime(&x.Aggs[i])
			if a := &x.Aggs[i]; (c.loose.AnyRow || c.loose.Order) && (a.Fn == AggFirst || a.Fn == AggLast) {
				a.Fn = AggAny
			}
		}
	case *Extract:
		return fields(x)
	case *Dedup:
		if c.loose.Missing {
			x.KeepMissing = false
		}
		if x.N == "1" {
			// The first row of every key is what the step keeps unless told
			// otherwise.
			x.N = ""
		}
		x.Keys = sorted(x.Keys)
	case *Sort:
		x.Keys = c.sortKeys(c.placed(x.Keys))
	case *Top:
		return []Stage{&Sort{Keys: c.sortKeys(c.placed(x.Keys))}, &Limit{N: x.N}}
	case *Join:
		x.Right = c.pipeline(x.Right)
		if x.Right != nil {
			// The first match of every left row is the only match when the
			// right side has one row per key. A right row without a key
			// matches nothing, kept or not.
			keys := make([]Expr, len(x.Keys))
			for i, key := range x.Keys {
				keys[i] = named(key.Right)
			}
			once := &Dedup{Keys: sorted(keys)}
			// With one row for every key a row has one match at most: the
			// end of an order that no step of the other side reads says
			// nothing then.
			last := unended(x.Right.Stages)
			unique := false
			// A join that returns the rows of this side that match nothing
			// returns its rows without a key among them: there it counts
			// whether a step keeps those rows.
			unmatched := x.Kind == JoinRightOuter || x.Kind == JoinFullOuter || x.Kind == JoinRightAnti
			dropsRows := false
			if n := len(last); n > 0 {
				if d, ok := last[n-1].(*Dedup); ok {
					same := *d
					same.KeepMissing = false
					unique = DumpStage(&same) == DumpStage(once)
					dropsRows = unique && unmatched && !d.KeepMissing
					if unique && !unmatched {
						d.KeepMissing = false
					}
				}
			}
			// The first row of every key of a side that has one row for
			// every key before that step is every row of it, but for the
			// rows without a key that the step drops.
			if n := len(last); unique && !dropsRows && oneMatch(&Join{Keys: x.Keys, Right: &Pipeline{Stages: last[:n-1]}}) {
				again := last[n-1]
				x.Right.Stages = slices.DeleteFunc(slices.Clone(x.Right.Stages), func(st Stage) bool { return st == again })
				last, unique = last[:n-1:n-1], false
			}
			// The first match is the only one then, behind a list of
			// columns as well. Not so the rows of a join that returns those
			// of the other side: they come in its order.
			single := unique || oneMatch(&Join{Keys: x.Keys, Right: x.Right})
			if single && !otherRows(x.Kind) {
				x.Right.Stages = last
			}
			if x.FirstMatch && !single {
				x.Right.Stages = c.other(x.Right).add(x.Right.Stages, once)
			}
			if x.FirstMatch || unique {
				x.FirstMatch = false
			}
			// A key with another name on the other side is that side given
			// the name.
			x.Keys = append([]JoinKey(nil), x.Keys...)
			for i, key := range x.Keys {
				if key.Left != key.Right {
					x.Right.Stages = c.other(x.Right).add(x.Right.Stages, &Extend{Sets: []Assign{{Name: key.Left, Value: named(key.Right)}}})
					x.Keys[i].Right = key.Left
				}
			}
		}
		if x.Kind == JoinInnerUnique {
			// One left row per key, then every match of it.
			keys := make([]Expr, len(x.Keys))
			for i, key := range x.Keys {
				keys[i] = named(key.Left)
			}
			x.Kind = JoinInner
			return []Stage{&Dedup{Keys: sorted(keys)}, x}
		}
	case *Union:
		for i, branch := range x.Branches {
			x.Branches[i] = c.pipeline(branch)
		}
	case *Sequence:
		for i := range x.Steps {
			x.Steps[i].Cond = test(x.Steps[i].Cond)
		}
		x.Steps = inRuns(x.Steps, x.Ordered)
		// The keys every step shares are a set: each named once, in one order.
		x.By = slices.Compact(slices.Sorted(slices.Values(x.By)))
	}
	return []Stage{st}
}

// inRuns writes a step that stands several times in a row once, with the
// number of its runs: the two say the same (EQL "with runs"). One run is the
// step alone. Only where the steps have an order.
func inRuns(steps []SeqStep, ordered bool) []SeqStep {
	runs := func(step SeqStep) int {
		if step.Runs == "" {
			return 1
		}
		n, err := strconv.Atoi(step.Runs)
		if err != nil || n < 1 {
			return 0
		}
		return n
	}
	var out []SeqStep
	for _, step := range steps {
		n := runs(step)
		if n == 1 {
			step.Runs = ""
		}
		if last := len(out) - 1; ordered && last >= 0 && n > 0 && !step.Missing && !out[last].Missing {
			before, alone := out[last], step
			m := runs(before)
			before.Runs, alone.Runs = "", ""
			before.Span, alone.Span = Span{}, Span{}
			if m > 0 && dumpSeqStep(before) == dumpSeqStep(alone) {
				out[last].Runs = strconv.Itoa(m + n)
				continue
			}
		}
		out = append(out, step)
	}
	return out
}

// lookedUp writes a lookup as what it is: a join with the table or the query
// that keeps the rows without a match. A table by its name is a data source;
// the columns it gives are the keys and the ones asked for.
func lookedUp(x *Lookup) Stage {
	right := &Pipeline{Source: &Source{Kind: SourceNone}}
	if x.Right != nil {
		right = &Pipeline{Source: x.Right.Source, Stages: append([]Stage(nil), x.Right.Stages...)}
	}
	if x.Out != nil {
		var cols []Col
		for _, key := range x.Keys {
			cols = append(cols, Col{Name: key.Right})
		}
		right.Stages = append(right.Stages, &Project{Mode: Keep, Cols: append(cols, x.Out...)})
	}
	return &Join{Span: x.Span, Kind: JoinLeftOuter, Keys: x.Keys, Right: right}
}

// firstRow writes a grouped extremal aggregate as sorting and the first row of
// every key, in no output order. Missing selector values sort last. Global
// aggregates retain their own form: they also return a default row for empty
// input, whereas sorting and limiting return none. Of a grouped row either all
// is kept, or the keys, the value and the fields that are listed.
// A key that is computed is assigned first, unless the value or another key
// reads a field of that name: they mean the field as it was.
func (c *canon) firstRow(x *Aggregate) []Stage {
	if x.Scope != PerGroup || len(x.Aggs) != 1 || len(x.Keys) == 0 {
		return nil
	}
	a := x.Aggs[0]
	if a.Fn != AggArgMax && a.Fn != AggArgMin || len(a.Args) < 2 || a.Cond != nil {
		return nil
	}
	var cols []Col
	if len(a.Names) > 0 {
		projection, ok := RowProjection(a, x.Keys)
		if !ok {
			return nil
		}
		cols = projection.Cols
	} else if _, row := a.Args[1].(*Star); !row || len(a.Args) != 2 {
		// The value keeps its name only when it is a field by that name.
		if of, ok := fieldName(a.Args[0]); !ok || of != a.Name {
			return nil
		}
		for _, key := range x.Keys {
			cols = append(cols, Col{Name: key.Name})
		}
		for _, arg := range a.Args {
			name, ok := fieldName(arg)
			if !ok {
				return nil
			}
			cols = append(cols, Col{Name: name})
		}
	}
	keys := make([]Expr, len(x.Keys))
	var sets []Assign
	for i, key := range x.Keys {
		if key.Value != nil {
			sets = append(sets, Assign{Name: key.Name, Value: key.Value})
		}
		keys[i] = named(key.Name)
	}
	// A key may be computed from the field of its own name: the row then
	// holds the key under that name.
	for i, set := range sets {
		read := Reads(a.Args[0])
		if len(a.Names) > 0 {
			for _, arg := range a.Args[1:] {
				read = append(read, Reads(arg)...)
			}
		}
		for j, other := range sets {
			if j != i {
				read = append(read, Reads(other.Value)...)
			}
		}
		if slices.ContainsFunc(read, func(name string) bool { return Under(name, set.Name) }) {
			return nil
		}
	}
	by := SortKey{Value: a.Args[0], Desc: a.Fn == AggArgMax, Nulls: NullsLast}
	stages := []Stage{&Sort{Keys: []SortKey{by}}, &Dedup{Keys: sorted(keys), KeepMissing: x.KeepMissing}}
	if len(keys) == 0 {
		stages[1] = &Limit{N: "1"}
	}
	if len(sets) > 0 {
		stages = append(c.assignments(&Extend{Sets: sets}), stages...)
	}
	if cols != nil {
		// A tuple can compute and rename its members. Use the same assignment
		// normalization as an authored projection, preserving simultaneous
		// input ownership rather than comparing a composite Project verbatim.
		stages = append(stages, c.stage(&Project{Mode: Keep, Cols: cols})...)
	}
	// The order in which the row was looked for ends here.
	return append(stages, &Unsorted{})
}

// fieldName returns the name of a field that is read as it is.
func fieldName(e Expr) (string, bool) {
	switch x := e.(type) {
	case *Field:
		return x.Name, true
	case *EventTime:
		return TimeName, true
	}
	return "", false
}

// named reads the field of a name: the time of the event has a node of its own.
func named(name string) Expr {
	if name == TimeName {
		return &EventTime{}
	}
	return F(name)
}

// test writes a field used as a condition as what it says: the field is true.
func test(e Expr) Expr {
	if f, ok := e.(*Field); ok {
		return &Cmp{Op: Eq, L: f, R: Str("true")}
	}
	return e
}

// skipsMissing lists the aggregates that leave out the rows in which their
// argument has no value.
var skipsMissing = map[string]bool{
	AggCount: true, AggDCount: true, AggSum: true, AggAvg: true, AggMin: true, AggMax: true,
	AggValues: true, AggList: true, AggStdev: true, AggVariance: true, AggMedian: true,
	AggPercentile: true, AggMode: true, AggRange: true,
}

// rows writes which rows an aggregate takes as its condition: a value that is
// missing outside a test (if(test, value, nothing)) takes the rows of the
// test, and a count of a value takes the rows that have one.
func (c *canon) rows(a *Agg) {
	and := func(cond Expr) {
		cond = c.expr(cond)
		if value, ok := truth(cond); ok && value {
			return
		}
		if a.Cond == nil {
			a.Cond = cond
			return
		}
		a.Cond = c.logic(&And{Items: []Expr{a.Cond, cond}})
	}
	a.Cond = test(a.Cond)
	if a.Fn == AggMedian && len(a.Args) == 1 {
		a.Fn, a.Args = AggPercentile, []Expr{a.Args[0], &Lit{Kind: Int, Text: "50"}}
	}
	if len(a.Args) > 0 && skipsMissing[a.Fn] {
		if call, ok := a.Args[0].(*Call); ok && call.Fn == FnIf && len(call.Args) == 3 && c.nothing(call.Args[2]) {
			a.Args = append([]Expr{call.Args[1]}, a.Args[1:]...)
			and(test(call.Args[0]))
		}
	}
	if a.Fn == AggCount && len(a.Args) == 1 {
		if _, all := a.Args[0].(*Star); !all {
			and(&Not{X: &IsNull{X: a.Args[0]}})
		}
		a.Args = nil
	}
}

// nothing reports whether a value is "no value". Empty text is one where the
// two are not told apart.
func (c *canon) nothing(e Expr) bool {
	lit, ok := e.(*Lit)
	return ok && (lit.Kind == Null || c.loose.Empty && lit.Kind == String && lit.Text == "")
}

// placed reads a key that says only whether the key after it has a value as
// what it says: where the rows without that value go. if(isnull(v), 0, 1)
// before v puts them first, whatever v says for itself, since they are all
// in the first group. Where empty text is no value, a test for either says
// the same.
func (c *canon) placed(keys []SortKey) []SortKey {
	var out []SortKey
	for i := 0; i < len(keys); i++ {
		if i+1 < len(keys) {
			if first, ok := c.placesMissing(keys[i], keys[i+1].Value); ok {
				next := keys[i+1]
				if next.Nulls = NullsLast; first {
					next.Nulls = NullsFirst
				}
				out, i = append(out, next), i+1
				continue
			}
		}
		out = append(out, keys[i])
	}
	return out
}

// placesMissing reports whether a sort key only tells the rows without a
// value from the others, and whether it puts them first.
func (c *canon) placesMissing(key SortKey, value Expr) (first, ok bool) {
	pick, isCall := key.Value.(*Call)
	if !isCall || pick.Fn != FnIf || len(pick.Args) != 3 {
		return false, false
	}
	var of Expr
	switch t := pick.Args[0].(type) {
	case *IsNull:
		of = t.X
	case *IsEmpty:
		if !c.loose.Empty {
			return false, false
		}
		of = t.X
	default:
		return false, false
	}
	if DumpExpr(of) != DumpExpr(value) {
		return false, false
	}
	less, lok := decided(&Cmp{Op: Lt, L: pick.Args[1], R: pick.Args[2]})
	more, mok := decided(&Cmp{Op: Gt, L: pick.Args[1], R: pick.Args[2]})
	if !lok || !mok || less == more {
		return false, false
	}
	return less != key.Desc, true
}

func (c *canon) sortKeys(keys []SortKey) []SortKey {
	if !c.loose.Order && !c.loose.Nulls {
		return keys
	}
	out := append([]SortKey(nil), keys...)
	for i := range out {
		out[i].Nulls = NullsDefault
	}
	return out
}

// assignments splits a step that sets several fields into one step per field
// where that changes nothing: no value reads a field the same step sets
// before it, or every value sees the ones before it anyway.
func (c *canon) assignments(x *Extend) []Stage {
	var sets []Assign
	for _, s := range x.Sets {
		// A field set to itself is no assignment.
		if DumpExpr(s.Value) != DumpExpr(named(s.Name)) {
			sets = append(sets, s)
		}
	}
	if x.Sets = sets; len(sets) == 0 {
		return nil
	}
	if AssignmentsConflict(x.Sets) && !x.Sequential && !c.loose.Order {
		x.Sequential = false
		return []Stage{x}
	}
	out := make([]Stage, len(x.Sets))
	for i, s := range x.Sets {
		out[i] = &Extend{Sets: []Assign{s}}
	}
	return out
}

// add appends a canonical stage: every test of a filter goes to its place
// (place), and the missing-key mark of an aggregation goes when every key has
// a value.
func (c *canon) add(stages []Stage, st Stage) []Stage {
	if n := len(stages); n > 0 {
		if end, ok := stages[n-1].(*Unsorted); ok && passes(st) {
			// The end of an order stands as late as it can: behind a step
			// that takes its rows one by one.
			return c.ended(c.add(stages[:n-1:n-1], st), end)
		}
	}
	return c.step(stages, st)
}

// ended appends the end of an order where the rows may be in one: there is
// none to end otherwise.
func (c *canon) ended(stages []Stage, end *Unsorted) []Stage {
	if c.loose.OrderKept || !stated(stages, c.lets, c.from, true) {
		return stages
	}
	return append(matchesEnded(stages), end)
}

// matchesEnded returns the steps with the last join taking its matches in
// no order, where only steps that take their rows one by one follow it:
// the end of the order behind them ends the order of the matches too, so
// the end of the order of the other side says nothing more.
func matchesEnded(stages []Stage) []Stage {
	for i := len(stages) - 1; i >= 0; i-- {
		join, ok := stages[i].(*Join)
		if !ok {
			if passes(stages[i]) {
				continue
			}
			return stages
		}
		if join.Right == nil {
			return stages
		}
		rest := unended(join.Right.Stages)
		if len(rest) == len(join.Right.Stages) {
			return stages
		}
		other, right := *join, *join.Right
		right.Stages = rest
		other.Right = &right
		out := append([]Stage(nil), stages...)
		out[i] = &other
		return out
	}
	return stages
}

// passes reports whether the end of an order before a step is the end of
// the order behind it: the step takes its rows one by one, reads no order
// and gives the rows none. The rows of a branch and the matches of a row
// come in the order of their side, so a join or a union passes only with
// sides that have none.
func passes(st Stage) bool {
	switch x := st.(type) {
	case *Filter, *Extend, *Project, *Extract:
		return !readsOrder([]Stage{st})
	case *Aggregate:
		return x.Scope == PerRow && x.Window == "" && !inRowOrder(x) && !callsUnknown(st)
	case *Join, *Union, *Lookup:
		return !readsWholeRow(st) && !sides(st, arranges)
	}
	return false
}

// restates reports whether the rows are in another order behind a step
// whatever order they came in, or in none: the end of an order before it
// that no step has read says nothing.
func restates(st Stage) bool {
	if callsUnknown(st) {
		return false
	}
	switch x := st.(type) {
	case *Sort, *Unsorted:
		return true
	case *Aggregate:
		return x.Scope == PerGroup && !inRowOrder(x)
	case *Pivot, *Totals, *Transaction, *MakeSeries, *TopNested:
		return true
	}
	return false
}

// lastEnd returns the place of the last end of an order among the steps,
// where no step behind it reads the order; -1 where there is none.
func lastEnd(stages []Stage) int {
	for i := len(stages) - 1; i >= 0; i-- {
		if _, ok := stages[i].(*Unsorted); ok {
			if readsOrder(stages[i+1:]) {
				return -1
			}
			return i
		}
	}
	return -1
}

// unended returns the steps without the last end of an order that no step
// behind it reads.
func unended(stages []Stage) []Stage {
	if i := lastEnd(stages); i >= 0 {
		return append(stages[:i:i], stages[i+1:]...)
	}
	return stages
}

// step appends a canonical stage to stages (see add for the end of an order
// before a step that passes it).
func (c *canon) step(stages []Stage, st Stage) []Stage {
	if restates(st) {
		stages = unended(stages)
	}
	switch x := st.(type) {
	case *Unsorted:
		return c.ended(stages, x)
	case *Filter:
		// The tests of one filter all read the rows the filter gets: where
		// one of them may read the rows around, they stay one test.
		if callsUnknown(x) {
			return c.place(stages, x.Cond)
		}
		for _, item := range conjuncts(x.Cond) {
			stages = c.place(stages, item)
		}
		return stages
	case *Aggregate:
		if x.Scope == Running && x.SkipCurrent && x.Window == "" && len(x.Aggs) > 0 {
			// The last value of the rows before is the value of the row
			// before, where every row has one.
			every := true
			for _, a := range x.Aggs {
				every = every && a.Fn == AggLast && len(a.Args) == 1 && a.Cond == nil &&
					(c.loose.Missing || has(stages, len(stages), a.Args[0]))
			}
			if every {
				x.Window = "1"
			}
		}
		return c.aggregate(stages, x)
	case *Dedup:
		if rest, keep, ok := c.unfilled(stages, x.Keys, nil, x.KeepMissing); ok {
			stages, x.KeepMissing = rest, keep
		}
		keep, stages := c.guarded(stages, x.Keys, x.KeepMissing)
		x.KeepMissing = keep
		return append(stages, x)
	case *Sort:
		// A key that every row has leaves no row to place.
		for i, key := range x.Keys {
			if key.Nulls != NullsDefault && has(stages, len(stages), key.Value) {
				x.Keys[i].Nulls = NullsDefault
			}
		}
		// Rows sorted again by the keys they are sorted by stay in their
		// order.
		if sortedBy(stages, x) {
			return stages
		}
		// A sort after a list of plain columns that keeps every key of it
		// is the sort before the list: the same rows in the same order.
		if n := len(stages); n > 0 {
			if list, ok := stages[n-1].(*Project); ok && keepsKeys(list, x) {
				return append(c.add(stages[:n-1:n-1], x), list)
			}
		}
	case *Limit:
		// A list of columns and an assignment keep every row: a limit after
		// one is the limit before it. Column steps stand as late as they
		// can in the canonical form: after the tests (place), the sort
		// (case *Sort) and the limit. Not a step that calls a function the
		// plan does not know, which may read the rows around. The end of an
		// order behind such a step is the end before it (passes): the limit
		// goes before the step with it.
		if n := len(stages); n > 0 {
			at := n - 1
			end, ended := stages[at].(*Unsorted)
			if ended && at > 0 {
				at--
			}
			switch last := stages[at].(type) {
			case *Project, *Extend:
				if !callsUnknown(last) && (!ended || passes(last)) {
					rest := stages[:at:at]
					if ended {
						rest = c.add(rest, end)
					}
					return append(c.add(rest, x), last)
				}
			}
		}
		// The first rows in an order are any rows where no order was asked.
		for c.loose.Unordered && !x.Tail && len(stages) > 0 {
			if _, ok := stages[len(stages)-1].(*Sort); !ok {
				break
			}
			stages = stages[:len(stages)-1]
		}
		// A limit of as many groups as the target lists at most is no limit.
		if c.loose.GroupLimit && !x.Tail && atLeast(x.N, MostGroups) && endsInGroups(stages) {
			return stages
		}
		// A limit that keeps as many rows as an earlier one left keeps
		// every row.
		if keepsEveryRow(stages, x.N) {
			return stages
		}
		// The first rows of the first rows are the smaller number of them,
		// and so are the last of the last.
		if n := len(stages); n > 0 {
			if before, ok := stages[n-1].(*Limit); ok && before.Tail == x.Tail {
				if smaller, ok := smallerCount(before.N, x.N); ok {
					out := *x
					out.N = smaller
					return append(stages[:n-1:n-1], &out)
				}
			}
		}
	case *Project:
		// A list of plain columns after an assignment of one of them from
		// columns the list keeps is the list first and the assignment after
		// it: a column step stands as late as it can, an assignment last.
		if n := len(stages); n > 0 {
			if set, ok := stages[n-1].(*Extend); ok && setsKept(x, set) {
				return c.add(c.add(stages[:n-1:n-1], unset(x, set)), set)
			}
		}
		return c.columns(stages, x)
	case *Extend:
		// A column that an assignment sets without reading it is none the
		// list of columns before it has to keep.
		if n := len(stages); n > 0 {
			if list, ok := stages[n-1].(*Project); ok && plainKeep(list) && !readsWholeRow(x) {
				if rest := unset(list, x); len(rest.Cols) > 0 && len(rest.Cols) < len(list.Cols) {
					return append(c.add(stages[:n-1:n-1], rest), st)
				}
			}
		}
	case *Join:
		// A row without a key finds no match: where the join needs one, a
		// step right before it that leaves one row for every key says the
		// same whether it keeps the rows without the key or not.
		n := len(stages)
		if n == 0 || x.Kind != JoinInner && x.Kind != JoinLeftSemi {
			break
		}
		once, ok := stages[n-1].(*Dedup)
		if !ok || !once.KeepMissing || once.N != "" && once.N != "1" || len(once.Keys) != len(x.Keys) {
			break
		}
		left := make([]Expr, len(x.Keys))
		for i, key := range x.Keys {
			left[i] = named(key.Left)
		}
		if DumpStage(&Dedup{Keys: sorted(left)}) == DumpStage(&Dedup{Keys: sorted(append([]Expr(nil), once.Keys...))}) {
			strict := *once
			strict.KeepMissing = false
			stages = append(stages[:n-1:n-1], &strict)
		}
	}
	return append(stages, st)
}

// keepsKeys reports whether a list of plain columns keeps every key of a
// sort: the sort then gives the same rows in the same order before the list
// as after it.
func keepsKeys(list *Project, order *Sort) bool {
	if list.Mode != Keep {
		return false
	}
	kept := map[string]bool{}
	for _, col := range list.Cols {
		if col.From != nil || col.Glob {
			return false
		}
		kept[col.Name] = true
	}
	for _, key := range order.Keys {
		if name, ok := fieldName(key.Value); !ok || !kept[name] {
			return false
		}
	}
	return true
}

// plainKeep reports whether a step keeps a list of columns as they are, none
// computed and none named by a pattern.
func plainKeep(list *Project) bool {
	if list.Mode != Keep {
		return false
	}
	for _, col := range list.Cols {
		if col.From != nil || col.Glob {
			return false
		}
	}
	return true
}

// setsKept reports whether an assignment before a list of plain columns sets
// columns the list keeps, from columns the list keeps: it then computes the
// same values after the list. Not an assignment that may read the whole row
// or the rows around, or one with a query of its own.
func setsKept(list *Project, x *Extend) bool {
	if !plainKeep(list) || readsWholeRow(x) || len(SubPipelines(x)) > 0 {
		return false
	}
	for _, set := range x.Sets {
		if !keeps(list, set.Name) {
			return false
		}
		for _, name := range Reads(set.Value) {
			if !slices.ContainsFunc(list.Cols, func(col Col) bool { return Under(name, col.Name) }) {
				return false
			}
		}
	}
	return true
}

// unset returns a list of plain columns without the ones an assignment after
// it sets and does not read: the list keeps nothing of them.
func unset(list *Project, x *Extend) *Project {
	read := map[string]bool{}
	for _, set := range x.Sets {
		for _, name := range Reads(set.Value) {
			for _, col := range list.Cols {
				if Under(name, col.Name) {
					read[col.Name] = true
				}
			}
		}
	}
	out := *list
	out.Cols = nil
	for _, col := range list.Cols {
		if read[col.Name] || !slices.ContainsFunc(x.Sets, func(set Assign) bool { return set.Name == col.Name }) {
			out.Cols = append(out.Cols, col)
		}
	}
	return &out
}

// columns appends a list of columns in its one form.
//
// Every column with some of them first is those columns put in front. After
// an aggregation, a result that is dropped is not computed, and a list of the
// columns the aggregation gives keeps what is there: the order of the columns
// is not compared, as the order of the keys is not.
func (c *canon) columns(stages []Stage, x *Project) []Stage {
	plain := true
	for _, col := range x.Cols {
		plain = plain && col.From == nil && !col.Glob
	}
	// A list of columns after a list that holds them all is the list alone.
	if n := len(stages); n > 0 && plain && x.Mode == Keep {
		if before, ok := stages[n-1].(*Project); ok && before.Mode == Keep && holdsAll(before, x) {
			stages = stages[: n-1 : n-1]
		}
	}
	if n := len(x.Cols); x.Mode == Keep && n > 1 && x.Cols[n-1].Glob && x.Cols[n-1].Name == "*" {
		front := &Project{Mode: Reorder, Cols: x.Cols[:n-1]}
		for _, col := range front.Cols {
			if col.From != nil || col.Glob {
				front = nil
				break
			}
		}
		if front != nil {
			return append(stages, front)
		}
	}
	// The aggregation whose columns reach this step as they are: only tests,
	// sorting and limits stand between.
	at := len(stages) - 1
	for ; at >= 0; at-- {
		switch stages[at].(type) {
		case *Filter, *Sort, *Limit:
			continue
		}
		break
	}
	if at < 0 || !plain || x.Mode != Keep && x.Mode != Drop {
		return append(stages, x)
	}
	agg, ok := stages[at].(*Aggregate)
	if !ok || agg.Scope != PerGroup {
		return append(stages, x)
	}
	listed := map[string]bool{}
	for _, col := range x.Cols {
		listed[col.Name] = true
	}
	// used are the results a step between still reads. A step that reads
	// the whole row reads them all: a search of every field, a part kept as
	// text, a function the plan does not know.
	used := map[string]bool{}
	for _, st := range stages[at+1:] {
		if readsWholeRow(st) {
			return append(stages, x)
		}
		MapStage(st, func(e Expr) Expr {
			for _, name := range Reads(e) {
				used[name] = true
				for i := range len(name) {
					if name[i] == '.' {
						used[name[:i]] = true // a member of a result reads the result
					}
				}
			}
			return e
		})
	}
	var kept []Agg
	gone := map[string]bool{}
	for _, a := range agg.Aggs {
		if listed[a.Name] == (x.Mode == Drop) && !used[a.Name] {
			gone[a.Name] = true
			continue
		}
		kept = append(kept, a)
	}
	rest := &Project{Mode: x.Mode}
	whole := x.Mode == Keep
	for _, col := range x.Cols {
		if x.Mode == Drop && gone[col.Name] {
			continue
		}
		rest.Cols = append(rest.Cols, col)
	}
	if x.Mode == Keep {
		// The list keeps what is there when it names every key and every
		// result that is left, and nothing else.
		names := map[string]bool{}
		for _, key := range agg.Keys {
			names[key.Name] = true
			whole = whole && listed[key.Name]
		}
		for _, a := range kept {
			names[a.Name] = true
			whole = whole && listed[a.Name]
		}
		for _, col := range x.Cols {
			whole = whole && names[col.Name]
		}
		if !whole {
			return append(stages, x)
		}
	}
	if len(gone) > 0 {
		less := *agg
		less.Aggs = kept
		stages[at] = &less
	}
	if whole || len(rest.Cols) == 0 {
		return stages
	}
	return append(stages, rest)
}

// place puts one test where it stands in the canonical form: as early as it
// keeps the same rows, in the one filter of that place. A test keeps the same
// rows before a step that works row by row and sets nothing the test reads
// (Commutes), and before or after another test.
//
// Not a test that calls a function the plan does not know: it may read the
// rows around (prev, next), and a test before it changes which rows those
// are. Such a test stays where it is, in a filter of its own. A plain test
// after it is one test with it (the function still reads the rows that
// reach it), and moves no further.
func (c *canon) place(stages []Stage, item Expr) []Stage {
	probe := &Filter{Cond: item}
	if callsUnknown(probe) {
		if value, ok := truth(item); ok && value {
			return stages
		}
		return append(stages, probe)
	}
	i := len(stages)
	for ; i > 0; i-- {
		if at, ok := stages[i-1].(*Filter); ok {
			if callsUnknown(at) {
				i--
				break
			}
			continue
		}
		if !rowByRow(stages[i-1]) || !Commutes(probe, stages[i-1:i]) {
			break
		}
	}
	if i < len(stages) {
		if at, ok := stages[i].(*Filter); ok {
			both := c.logic(&And{Items: []Expr{at.Cond, item}})
			if value, ok := truth(both); ok && value {
				return append(stages[:i], stages[i+1:]...)
			}
			stages[i] = &Filter{Cond: both}
			return stages
		}
	}
	if value, ok := truth(item); ok && value {
		return stages
	}
	out := make([]Stage, 0, len(stages)+1)
	out = append(out, stages[:i]...)
	out = append(out, probe)
	return append(out, stages[i:]...)
}

// holdsAll reports whether a list of plain columns holds every column of
// another one.
func holdsAll(list, of *Project) bool {
	names := map[string]bool{}
	for _, col := range list.Cols {
		if col.From != nil || col.Glob {
			return false
		}
		names[col.Name] = true
	}
	for _, col := range of.Cols {
		if !names[col.Name] {
			return false
		}
	}
	return true
}

// rowByRow reports whether a step gives every row the value it would give it
// alone. A value that depends on the rows around it (a random number, a
// function of the source language whose meaning the plan does not know) is
// another value after a test has taken rows away.
func rowByRow(st Stage) bool {
	alone := true
	MapStage(st, func(e Expr) Expr {
		if call, ok := e.(*Call); ok && (call.Fn == "" || call.Fn == FnRand) {
			alone = false
		}
		return e
	})
	return alone
}

// byTime writes "of the earliest row" and "of the latest row" as what they
// are by the time of the event.
func byTime(a *Agg) {
	smallest := a.Fn == AggEarliest || a.Fn == AggArgMin
	if (a.Fn == AggEarliest || a.Fn == AggLatest) && len(a.Args) == 1 {
		a.Args = []Expr{&EventTime{}, a.Args[0]}
		a.Fn = AggArgMax
		if smallest {
			a.Fn = AggArgMin
		}
	}
	if (a.Fn == AggArgMin || a.Fn == AggArgMax) && len(a.Args) == 2 {
		_, by := a.Args[0].(*EventTime)
		_, of := a.Args[1].(*EventTime)
		if by && of {
			a.Args = a.Args[:1]
			a.Fn = AggMax
			if smallest {
				a.Fn = AggMin
			}
		}
	}
}

// fields writes an Extract as one assignment per capture group, the form a
// language without such a step uses. It stays a step when a name is the field
// it reads: the second assignment would read the new value.
func fields(x *Extract) []Stage {
	read := Reads(x.From)
	for _, name := range x.Names {
		for _, r := range read {
			if Under(r, name) {
				return []Stage{x}
			}
		}
	}
	if len(x.Names) == 0 {
		return []Stage{x}
	}
	// A name stands for the group of that name; without such a group the
	// names go by position. A name that several groups have (alternatives)
	// gets the value of the first of them that took part in the match.
	byName, _ := captureGroups(x.Regex)
	var out []Stage
	done := map[string]bool{}
	for _, name := range x.Names {
		if done[name] {
			continue
		}
		done[name] = true
		numbers := byName[name]
		if len(numbers) == 0 {
			for j, other := range x.Names {
				if other == name {
					numbers = append(numbers, j+1)
				}
			}
		}
		values := make([]Expr, len(numbers))
		for j, number := range numbers {
			value := &Call{Fn: FnExtract, Args: []Expr{x.From, Str(x.Regex), &Lit{Kind: Int, Text: strconv.Itoa(number)}}}
			extraction(value)
			values[j] = value
		}
		value := values[0]
		if len(values) > 1 {
			value = &Call{Fn: FnCoalesce, Args: values}
		}
		out = append(out, &Extend{Sets: []Assign{{Name: name, Value: value}}})
	}
	return out
}

// extraction writes the text a regular expression takes from a value in its
// one form: the groups without their names, and the first group as the whole
// match when it is around everything.
func extraction(x *Call) {
	if len(x.Args) < 2 {
		return
	}
	lit, ok := x.Args[1].(*Lit)
	if !ok || lit.Kind != String {
		return
	}
	regex := plainEscapes(unnamedGroups(lit.Text))
	if len(x.Args) == 3 && DumpExpr(x.Args[2]) == DumpExpr(&Lit{Kind: Int, Text: "1"}) {
		if inside := wholeGroup(regex); inside != regex {
			regex, x.Args[2] = inside, &Lit{Kind: Int, Text: "0"}
		}
	}
	x.Args[1] = Str(regex)
}

// aggregate appends an aggregation in its one form.
//
// A key is computed in the grouping, not in a step before it (the form Finish
// gives a plan). A key filled with empty text where it has no value, in the
// grouping or before it, is the mark that the rows without a key are kept,
// when every key is filled: the group of the rows without a key is then the
// group of the empty text. The keys are in the order of their names.
//
// An aggregation that drops the rows without a key needs no test before it
// that the keys have a value, and one that keeps them drops them all the same
// after such a test: both become the first form (guarded).
func (c *canon) aggregate(stages []Stage, x *Aggregate) []Stage {
	if len(x.Keys) == 0 {
		return append(stages, x)
	}
	// Every key without its fill, and the keys filled in the grouping itself.
	plain, inKey := make([]Expr, len(x.Keys)), map[string]bool{}
	for i, key := range x.Keys {
		if key.Value != nil && DumpExpr(key.Value) == DumpExpr(named(key.Name)) {
			// A key that is the field of its name is that field.
			x.Keys[i].Value, key.Value = nil, nil
		}
		switch {
		case key.Value == nil:
			plain[i] = named(key.Name)
		case isFill(key.Value, key.Name):
			plain[i], inKey[key.Name] = named(key.Name), true
		default:
			plain[i] = key.Value
		}
	}
	if rest, keep, ok := c.unfilled(stages, plain, inKey, x.KeepMissing); ok {
		for i, key := range x.Keys {
			if inKey[key.Name] {
				x.Keys[i].Value = nil
			}
		}
		stages, x.KeepMissing = rest, keep
	}
	// A test that a key has a value may stand between the step that computes
	// the key and the grouping: it goes first, so that the two can join.
	x.KeepMissing, stages = c.guarded(stages, plain, x.KeepMissing)
	for n := len(stages); n > 0; n = len(stages) {
		set, ok := stages[n-1].(*Extend)
		if !ok || len(set.Sets) != 1 || !fusable(set.Sets[0], x) {
			break
		}
		for i := range x.Keys {
			if x.Keys[i].Name == set.Sets[0].Name {
				x.Keys[i].Value = set.Sets[0].Value
			}
		}
		stages = stages[:n-1]
	}
	sort.SliceStable(x.Keys, func(i, j int) bool { return x.Keys[i].Name < x.Keys[j].Name })
	keys := make([]Expr, len(x.Keys))
	for i, key := range x.Keys {
		if keys[i] = key.Value; key.Value == nil {
			keys[i] = named(key.Name)
		}
	}
	x.KeepMissing, stages = c.guarded(stages, keys, x.KeepMissing)
	return append(stages, x)
}

// unfilled settles the steps that give a key empty text where it has no
// value, before a step that groups by keys. They say what the missing-key
// mark says when every key is filled or has a value in every row, and they
// say nothing when the step keeps the rows without a key anyway. In both
// cases it returns the stages without them and the mark; otherwise ok is
// false and nothing changes. keys are the keys without a fill of their own,
// inKey names the ones filled in the grouping itself.
//
// A fill stands right before the step, or before tests, sorting and
// assignments that have nothing to do with the key.
func (c *canon) unfilled(stages []Stage, keys []Expr, inKey map[string]bool, keepMissing bool) (rest []Stage, keep, ok bool) {
	open := map[string]bool{}
	for _, key := range keys {
		if f, isField := key.(*Field); isField && !inKey[f.Name] {
			open[f.Name] = true
		}
	}
	fills, filled := map[int]bool{}, map[string]bool{}
	for j := len(stages) - 1; j >= 0 && len(open) > 0; j-- {
		if set, isSet := stages[j].(*Extend); isSet && len(set.Sets) == 1 && open[set.Sets[0].Name] && isFill(set.Sets[0].Value, set.Sets[0].Name) {
			fills[j], filled[set.Sets[0].Name] = true, true
			delete(open, set.Sets[0].Name)
			continue
		}
		if !apart(stages[j], open) {
			break
		}
	}
	for j, st := range stages {
		if !fills[j] {
			rest = append(rest, st)
		}
	}
	every := true
	for _, key := range keys {
		f, isField := key.(*Field)
		if isField && (inKey[f.Name] || filled[f.Name] || c.filled[f.Name]) {
			continue
		}
		every = every && has(rest, len(rest), key)
	}
	if !every && !keepMissing {
		return stages, keepMissing, false
	}
	// The fills are gone from the steps: what they did holds for the steps
	// after this one too.
	if c.fresh == nil {
		c.fresh = map[string]bool{}
	}
	for name := range filled {
		c.fresh[name] = true
	}
	for name := range inKey {
		c.fresh[name] = true
	}
	return rest, keepMissing || every && !c.loose.Missing, true
}

// once returns the keys of a grouping, a key that is named again left out:
// it makes no other groups.
func once(keys []Key) []Key {
	seen := map[string]bool{}
	var out []Key
	for _, key := range keys {
		text := key.Name
		if key.Value != nil {
			text += "=" + DumpExpr(key.Value)
		}
		if !seen[text] {
			seen[text] = true
			out = append(out, key)
		}
	}
	return out
}

// total reports whether a value is there whenever the fields it reads are: a
// field, or a function of such values and literals that cannot fail. A sum, a
// difference and a product are such functions; a quotient is not, there is
// none by zero.
func total(e Expr) bool {
	part := func(e Expr) bool {
		_, lit := e.(*Lit)
		return lit || total(e)
	}
	switch x := e.(type) {
	case *Field:
		return true
	case *Arith:
		return (x.Op == "+" || x.Op == "-" || x.Op == "*") && part(x.L) && part(x.R)
	case *Call:
		if !whole[x.Fn] || len(x.Args) == 0 {
			return false
		}
		for _, arg := range x.Args {
			if _, lit := arg.(*Lit); !lit && !total(arg) {
				return false
			}
		}
		return true
	}
	return false
}

// whole lists the functions that give a value, and not empty text, for every
// row in which their arguments have one.
var whole = map[string]bool{
	FnLower: true, FnUpper: true, FnToString: true, FnConcat: true, FnFormatTime: true, FnBin: true, FnLen: true,
	FnStartOfHour: true, FnStartOfDay: true, FnStartOfWeek: true, FnStartOfMon: true, FnStartOfYear: true,
}

// has reports whether a value is there for every row that reaches stages[i]:
// one that valuePresent knows, a literal, or a function of such values that
// cannot fail.
func has(stages []Stage, i int, value Expr) bool {
	if valuePresent(stages, i, value) {
		return true
	}
	switch x := value.(type) {
	case *Lit:
		return x.Kind != Null && !(x.Kind == String && x.Text == "")
	case *Call:
		if !whole[x.Fn] || len(x.Args) == 0 {
			return false
		}
		for _, arg := range x.Args {
			if !has(stages, i, arg) {
				return false
			}
		}
		return true
	}
	return false
}

// apart reports whether a step neither reads nor sets one of the named
// fields and takes no row for another: a test, sorting, an assignment.
func apart(st Stage, names map[string]bool) bool {
	switch x := st.(type) {
	case *Filter, *Sort:
	case *Extend:
		for _, set := range x.Sets {
			for name := range names {
				if Under(name, set.Name) {
					return false
				}
			}
		}
	default:
		return false
	}
	free := true
	MapStage(st, func(e Expr) Expr {
		for _, name := range Reads(e) {
			free = free && !underAny(name, names)
		}
		return e
	})
	return free
}

// isFill reports whether value gives the named field empty text where it has
// no value: coalesce(field, "").
func isFill(value Expr, name string) bool {
	call, ok := value.(*Call)
	if !ok || call.Fn != FnCoalesce || len(call.Args) != 2 || DumpExpr(call.Args[0]) != DumpExpr(named(name)) {
		return false
	}
	lit, ok := call.Args[1].(*Lit)
	return ok && lit.Kind == String && lit.Text == ""
}

// guarded settles the rows without a key before a step that groups by keys
// (an aggregation, one row per key). It returns whether the step still keeps
// such rows, and the stages before it without the tests that only say what
// the step does anyway: that a key has a value. Such a test stands in the
// filter before the step, or in an earlier one when the steps between leave
// the key and the rows alone (place).
func (c *canon) guarded(stages []Stage, keys []Expr, keepMissing bool) (bool, []Stage) {
	if c.loose.Missing {
		keepMissing = false
	}
	n := len(stages)
	// found[j] holds the tests of the filter stages[j] that say a key has a
	// value, and reach[j] the keys that are the same field there as at the step.
	found, tested := map[int]map[string]bool{}, map[string]bool{}
	reach := map[int]map[string]int{}
	level := valued
	if c.loose.Empty {
		level = texted
	}
	for _, key := range keys {
		text := DumpExpr(key)
		probe := &Filter{Cond: &Not{X: &IsNull{X: key}}}
		for j := n - 1; j >= 0; j-- {
			before, ok := stages[j].(*Filter)
			if !ok {
				if !rowByRow(stages[j]) || !Commutes(probe, stages[j:j+1]) {
					break
				}
				continue
			}
			if name, plain := fieldName(key); plain {
				if reach[j] == nil {
					reach[j] = map[string]int{}
				}
				reach[j][name] = level
			}
			for _, item := range conjuncts(before.Cond) {
				if v := c.guard(item); v != nil && DumpExpr(v) == text {
					if found[j] == nil {
						found[j] = map[string]bool{}
					}
					found[j][DumpExpr(item)], tested[text] = true, true
				}
			}
			// A test that may read the rows around reads the rows the
			// tests before it leave: none of those is settled from here.
			if callsUnknown(before) {
				break
			}
		}
	}
	if keepMissing {
		for _, key := range keys {
			if !tested[DumpExpr(key)] && !has(stages, n, key) {
				// The rows without this key are kept.
				return true, stages
			}
		}
	}
	if len(found) == 0 && len(reach) == 0 {
		return false, stages
	}
	// The step takes the rows without a key away. A test before it reads, for
	// the rows that are left, as it does where the key has a value (given):
	// what it says about a row without the key changes no result.
	out := make([]Stage, 0, n)
	for j, st := range stages {
		if found[j] == nil && reach[j] == nil {
			out = append(out, st)
			continue
		}
		var rest []Expr
		for _, item := range conjuncts(st.(*Filter).Cond) {
			if !found[j][DumpExpr(item)] {
				rest = append(rest, item)
			}
		}
		if len(rest) == 0 {
			continue
		}
		cond := AndOf(rest...)
		if reach[j] != nil {
			cond = c.logic(given(cond, reach[j], reach[j]))
			if value, ok := truth(cond); ok && value {
				continue
			}
		}
		out = append(out, &Filter{Cond: cond})
	}
	return false, out
}

// conjuncts returns the tests a canonical condition joins with "and".
func conjuncts(e Expr) []Expr {
	if and, ok := e.(*And); ok {
		return and.Items
	}
	return []Expr{e}
}

// guard returns the value a test requires and says nothing else about: "has a
// value" and "is not empty text".
func (c *canon) guard(e Expr) Expr {
	not, ok := e.(*Not)
	if !ok {
		return nil
	}
	switch x := not.X.(type) {
	case *IsNull:
		return x.X
	case *IsEmpty:
		return x.X
	case *Cmp:
		// "Is empty text" when every field has a value.
		if lit, ok := x.R.(*Lit); ok && c.loose.Missing && x.Op == Eq && lit.Kind == String && lit.Text == "" {
			return x.L
		}
	}
	return nil
}

func (c *canon) expr(e Expr) Expr { return Map(e, c.node) }

// node brings one node to its canonical form; Map has done so for everything
// inside it.
func (c *canon) node(e Expr) Expr {
	switch x := e.(type) {
	case *Field:
		x.Optional = false
		if c.loose.EventText && x.Name == RawName {
			return &AnyField{Span: x.Span}
		}
	case *Lit:
		if x.Kind == Duration {
			return seconds(x.Text)
		}
		if x.Kind == Int && len(x.Text) > 2 && strings.EqualFold(x.Text[:2], "0x") {
			// A whole number to the base sixteen is that number.
			if n, err := strconv.ParseUint(x.Text[2:], 16, 64); err == nil {
				x.Text = strconv.FormatUint(n, 10)
			}
		}
		if x.Kind == Time {
			x.Text = moment(x.Text)
		}
		if x.Kind == Null && c.loose.Empty {
			return Str("")
		}
	case *Arith:
		// Now minus a span is that long ago.
		if now, ok := x.L.(*Call); ok && x.Op == "-" && now.Fn == FnNow && len(now.Args) == 0 {
			if lit, ok := x.R.(*Lit); ok && (lit.Kind == Duration || lit.Kind == Int || lit.Kind == Float) {
				return &Call{Fn: FnAgo, Args: []Expr{lit}}
			}
		}
		if sum, ok := computed(x); ok {
			return sum
		}
		if lit, ok := x.R.(*Lit); ok && (x.Op == "+" || x.Op == "-") && number(lit) && strings.HasPrefix(lit.Text, "-") {
			// Adding a negative number is subtracting the number.
			x.Op = map[string]string{"+": "-", "-": "+"}[x.Op]
			x.R = &Lit{Kind: lit.Kind, Text: lit.Text[1:]}
		}
	case *Index:
		// A member by name of a field of the source is the field of that
		// name under it, the one name a reader gives it (d["k"] is d.k). A
		// column the query made keeps its member: the languages read a
		// dotted name under such a column in different ways (see Under).
		if f, ok := x.X.(*Field); ok && !c.madeAny && !underAny(f.Name, c.made) {
			if key, ok := PathKey(x.Key); ok {
				return &Field{Span: x.Span, Name: f.Name + "." + key}
			}
		}
	case *Cmp:
		x.L, x.R = byValue(x.L), byValue(x.R)
		if value, ok := decided(x); ok {
			return boolean(value)
		}
		if l, ok := x.L.(*Call); ok && x.Op == Eq && !x.CI && len(l.Args) == 1 && (l.Fn == FnLower || l.Fn == FnUpper) {
			// Both sides in one letter case: compared without letter case.
			if r, ok := x.R.(*Call); ok && r.Fn == l.Fn && len(r.Args) == 1 {
				x.L, x.R, x.CI = l.Args[0], r.Args[0], true
			}
		}
		if lit, ok := x.R.(*Lit); ok && lit.Kind == Bool {
			// A language without truth values holds them as text.
			x.R = Str(lit.Text)
		}
		if x.Op == Eq && tested(x.L) {
			// A test compared with a truth value is the test or its negation.
			switch {
			case says(x.R, true):
				return x.L
			case says(x.R, false):
				return c.logic(&Not{X: x.L})
			}
		}
		if lit, ok := x.R.(*Lit); ok && x.Op == Eq {
			// One value for a test that holds and another for one that does
			// not, compared with one of the two, is the test or its negation.
			if call, ok := x.L.(*Call); ok && call.Fn == FnIf && len(call.Args) == 3 {
				then, isThen := call.Args[1].(*Lit)
				other, isOther := call.Args[2].(*Lit)
				if isThen && isOther && DumpExpr(then) != DumpExpr(other) {
					switch DumpExpr(lit) {
					case DumpExpr(then):
						return call.Args[0]
					case DumpExpr(other):
						return c.logic(&Not{X: call.Args[0]})
					}
				}
			}
		}
		if lit, ok := x.R.(*Lit); ok && x.Op == Eq && lit.Kind == String {
			texts := []string{lit.Text}
			x.L, x.CI = c.wholeValue(x.L, x.CI, texts)
			x.R = Str(texts[0])
		}
		if lit, ok := x.R.(*Lit); ok && lit.Kind != String {
			// A value that is no text has no letter case.
			x.CI = false
		}
		if c.loose.Case {
			x.CI = false
		}
		if lit, ok := x.R.(*Lit); ok && c.loose.Empty && x.Op == Eq && lit.Kind == String && lit.Text == "" {
			if _, isLit := x.L.(*Lit); !isLit {
				// Equal to empty text is having no value, asked of a
				// value or of its text.
				return c.empty(readAsText(x.L))
			}
		}
		return bound(reached(ordered(x)))
	case *Match:
		if lowered, ok := LowerRegexLookaheads(x); ok {
			return c.logic(c.expr(lowered))
		}
		x.X = readAsText(x.X)
		if lit, ok := x.Pattern.(*Lit); ok && number(lit) {
			// A text test reads what it looks for as text.
			x.Pattern = Str(lit.Text)
		}
		if x.Kind == Regex {
			if lit, ok := x.Pattern.(*Lit); ok && lit.Kind == String {
				form := readRegex(lit.Text, x.Full, c.loose.Dialect)
				own := x.Flavor == EQL && !c.loose.Dialect && luceneOnly(lit.Text)
				x.Full, x.Flavor, x.CI = false, "", x.CI || form.ci
				if own {
					// Operators of one dialect: the same text is another
					// expression anywhere else.
					x.Pattern = Str(ownDialect + form.text())
				} else if kind, text, ok := form.term(); ok {
					x.Kind, x.Pattern = kind, Str(text)
				} else if tokens, ok := form.glob(); ok {
					x.Kind, x.Glob, x.Pattern = Glob, tokens, nil
				} else if choice, ok := form.globs(); ok {
					// One of several wildcard patterns matches.
					items := make([]Expr, len(choice))
					for i, tokens := range choice {
						items[i] = &Match{Span: x.Span, Kind: Glob, X: x.X, Glob: tokens, CI: x.CI}
					}
					return c.logic(Map(OrOf(items...), c.node))
				} else {
					x.Pattern = Str(form.text())
				}
			}
		}
		if lit, ok := x.Pattern.(*Lit); ok && x.Kind == CIDR && lit.Kind == String && !strings.Contains(lit.Text, "/") {
			// One address is the block that holds only it.
			switch {
			case strings.Contains(lit.Text, ":"):
				x.Pattern = Str(lit.Text + "/128")
			case strings.Count(lit.Text, ".") == 3:
				x.Pattern = Str(lit.Text + "/32")
			}
		}
		switch x.Kind {
		case Glob:
			var texts []string
			for _, tok := range x.Glob {
				texts = append(texts, tok.Lit)
			}
			x.X, x.CI = c.letterCase(x.X, x.CI, texts)
			x.Glob = append([]GlobTok(nil), x.Glob...)
			for i := range x.Glob {
				x.Glob[i].Lit = texts[i]
			}
		case Contains, Prefix, Suffix, Term, TermPrefix, TermSuffix:
			if lit, ok := x.Pattern.(*Lit); ok && lit.Kind == String {
				texts := []string{lit.Text}
				x.X, x.CI = c.letterCase(x.X, x.CI, texts)
				x.Pattern = Str(texts[0])
			}
		}
		if c.loose.Case {
			x.CI = false
		}
		if c.loose.Terms {
			x.Kind = anyPlace(x.Kind)
		}
		switch x.Kind {
		case Contains, Prefix, Suffix:
			// Every text holds empty text: the test is that there is one.
			if lit, ok := x.Pattern.(*Lit); ok && lit.Kind == String && lit.Text == "" {
				if name, ok := testedField(x.X); ok {
					return c.logic(&Not{X: c.null(F(name))})
				}
			}
		}
		if x.Kind == Glob {
			return c.pattern(x)
		}
	case *Call:
		if fn, _, ok := Nearly(x); ok && c.loose.Nuance {
			return c.node(&Call{Span: x.Span, Fn: fn, Args: x.Args})
		}
		if readsText[x.Fn] && len(x.Args) > 0 {
			x.Args[0] = readAsText(x.Args[0])
		}
		if c.loose.Lists && x.Fn == FnArrayConcat {
			x.Fn = FnArray
		}
		switch x.Fn {
		case FnExtract:
			extraction(x)
		case FnConcat:
			if len(x.Args) == 1 {
				// One piece joined is the piece as text.
				if isText(x.Args[0]) {
					return x.Args[0]
				}
				return &Call{Fn: FnToString, Args: x.Args}
			}
			return oneFormat(x)
		case FnReplaceRe:
			if plain, ok := plainReplace(x); ok {
				return plain
			}
		case FnFormatTime, FnParseTime:
			if len(x.Args) > 1 {
				if lit, ok := x.Args[1].(*Lit); ok && lit.Kind == String {
					x.Args[1] = Str(timeFormat(lit.Text))
				}
				if c.loose.Format {
					x.Args = x.Args[:1]
				}
			}
		case FnStartOfHour, FnStartOfDay:
			// The start of the hour or the day is the time in buckets of one.
			if len(x.Args) == 1 {
				size := "1h"
				if x.Fn == FnStartOfDay {
					size = "1d"
				}
				return &Call{Fn: FnBin, Args: []Expr{x.Args[0], seconds(size)}}
			}
		case FnFloor:
			if len(x.Args) == 1 {
				return &Call{Fn: FnBin, Args: []Expr{x.Args[0], &Lit{Kind: Int, Text: "1"}}}
			}
		case FnParseJSON:
			// A text that holds JSON and the value it holds are one value.
			if len(x.Args) == 1 {
				return x.Args[0]
			}
		case FnArrayLen:
			// A list that is written out has the number of items it shows, and
			// no value has none to count.
			if len(x.Args) == 1 {
				if list, ok := x.Args[0].(*Call); ok && list.Fn == FnArray && literals(list.Args) && !holdsNull(list.Args) {
					return &Lit{Kind: Int, Text: strconv.Itoa(len(list.Args))}
				}
				if c.nothing(x.Args[0]) {
					return x.Args[0]
				}
			}
		case FnCoalesce:
			// No value is passed over, and a value that is written out is
			// the first one there is. Empty text stays where it stands: it
			// is a value in one language and none in another. Where the
			// two are not told apart it is passed over as well, but not at
			// the end: there it is what the rows without a value get, and
			// a step that groups keeps such rows. Where every field has a
			// value (the note "missing-values"), a field is the first one.
			if c.loose.Missing && len(x.Args) > 0 {
				if _, isField := fieldName(x.Args[0]); isField {
					return x.Args[0]
				}
			}
			var rest []Expr
			for i, arg := range x.Args {
				lit, isLit := arg.(*Lit)
				if isLit && lit.Kind == Null || i < len(x.Args)-1 && c.nothing(arg) {
					continue
				}
				rest = append(rest, arg)
				if isLit && (lit.Kind != String || lit.Text != "") {
					break
				}
			}
			switch {
			case len(rest) == 1:
				// The first of one value is that value.
				return rest[0]
			case len(rest) > 1:
				x.Args = rest
			}
		case FnIf:
			if len(x.Args) > 0 {
				x.Args[0] = test(x.Args[0])
			}
			// A test that is written out chooses its value here.
			if len(x.Args) == 3 {
				if value, ok := truth(x.Args[0]); ok {
					if value {
						return x.Args[1]
					}
					return x.Args[2]
				}
			}
			// "true" where a test holds and "false" where not is the test.
			if len(x.Args) == 3 && says(x.Args[1], true) && says(x.Args[2], false) {
				return x.Args[0]
			}
		}
	case *In:
		texts, all := make([]string, len(x.Items)), true
		for i, item := range x.Items {
			item = byValue(item)
			x.Items[i] = item
			lit, ok := item.(*Lit)
			if all = all && ok && lit.Kind == String; all {
				texts[i] = lit.Text
			}
		}
		if all {
			x.X, x.CI = c.wholeValue(x.X, x.CI, texts)
			x.Items = make([]Expr, len(texts))
			for i, text := range texts {
				x.Items[i] = Str(text)
			}
		}
		if c.loose.Case {
			x.CI = false
		}
		if literals(x.Items) && x.CI {
			// The items without a letter that has two cases (a value that is
			// no text among them) are compared the same with and without
			// letter case: they are a list of their own, as when they are
			// written apart.
			var plain, cased []Expr
			for _, item := range x.Items {
				if lit := item.(*Lit); lit.Kind != String || uncased([]string{lit.Text}) {
					plain = append(plain, item)
				} else {
					cased = append(cased, item)
				}
			}
			switch {
			case len(cased) == 0:
				x.CI = false
			case len(plain) > 0:
				return c.logic(&Or{Items: []Expr{c.node(&In{X: x.X, Items: plain}), c.node(&In{X: x.X, Items: cased, CI: true})}})
			}
		}
		x.Items = sorted(x.Items)
		if c.loose.Empty {
			// Empty text in the list is "has no value".
			var rest []Expr
			for _, item := range x.Items {
				if lit, ok := item.(*Lit); !ok || lit.Kind != String || lit.Text != "" {
					rest = append(rest, item)
				}
			}
			if len(rest) < len(x.Items) {
				return c.logic(&Or{Items: []Expr{c.empty(x.X), c.node(&In{X: x.X, Items: rest, CI: x.CI})}})
			}
		}
		if len(x.Items) == 0 {
			return boolean(false)
		}
		if len(x.Items) == 1 {
			return &Cmp{Op: Eq, L: x.X, R: x.Items[0], CI: x.CI}
		}
	case *InQuery:
		if c.loose.Case {
			x.CI = false
		}
		if c.loose.Terms {
			x.Kind = anyPlace(x.Kind)
		}
		x.Sub = c.pipeline(x.Sub)
		if x.Sub != nil {
			// The values are read in no order.
			x.Sub.Stages = unended(x.Sub.Stages)
		}
		// The list is the values of the column: what the column is called
		// does not reach the test.
		for x.Sub != nil && len(x.Sub.Stages) > 0 {
			last, ok := x.Sub.Stages[len(x.Sub.Stages)-1].(*Project)
			if !ok || last.Mode != Rename {
				break
			}
			x.Sub.Stages = x.Sub.Stages[:len(x.Sub.Stages)-1]
		}
	case *Scalar:
		x.Sub = c.pipeline(x.Sub)
	case *IsNull:
		if lit, ok := x.X.(*Lit); ok {
			return boolean(lit.Kind == Null)
		}
		return c.null(x.X)
	case *IsEmpty:
		// A value has text exactly when it is there and is not empty text.
		x.X = readAsText(x.X)
		if lit, ok := x.X.(*Lit); ok {
			return boolean(lit.Kind == Null || lit.Kind == String && lit.Text == "")
		}
		return c.empty(x.X)
	case *Not:
		x.X = test(x.X)
		if c.loose.Missing {
			x.Strict = false
		}
		if x.Strict && len(Reads(x.X)) == 0 && ofEvent(x.X) {
			// Every event has its text: there is no row without it.
			x.Strict = false
		}
		if turned := c.turned(x); turned != Expr(x) {
			return c.logic(turned)
		}
		if list, ok := x.X.(*In); ok && x.Strict {
			// "Has the field, and it is none of these", empty text among
			// them: the field has text, and is none of the rest.
			var rest []Expr
			for _, item := range list.Items {
				if lit, ok := item.(*Lit); !ok || lit.Kind != String || lit.Text != "" {
					rest = append(rest, item)
				}
			}
			if len(rest) < len(list.Items) {
				items := []Expr{&Not{X: &IsEmpty{X: list.X}}}
				if len(rest) > 0 {
					items = append(items, c.node(&Not{X: c.node(&In{X: list.X, Items: rest, CI: list.CI}), Strict: true}))
				}
				return c.logic(&And{Items: items})
			}
		}
		if _, plain := plainOperands(x.X); x.Strict && (c.loose.Empty || !plain) {
			// "Every field it reads has a value" said beside the negation:
			// that is what the strict one means. Where empty text is no
			// value it is "none of them is empty". The two are folded into
			// one again for a test of plain fields.
			items := []Expr{&Not{X: x.X}}
			for _, name := range Reads(x.X) {
				items = append(items, &Not{X: c.null(F(name))})
			}
			return c.logic(&And{Items: items})
		}
		return c.logic(x)
	case *And:
		x.Items = tests(x.Items)
		return c.logic(x)
	case *Or:
		x.Items = tests(x.Items)
		return c.logic(x)
	}
	return e
}

// turned writes the negated order tests of a condition the other way round,
// through "and" and "or". "The field is there and is not below the number"
// is "is at least the number": an order test of a field against a number or
// a time holds only for a field that is there, so its strict negation is the
// test the other way round. The same goes for a value that is there whenever
// its fields are (total). The plain negation of such a test of a field holds
// for the rows without the field as well: "is not below the number" is "is
// at least the number, or has no value"; the same for a sum of fields, which
// is there exactly when every one of them is.
func (c *canon) turned(e Expr) Expr {
	switch x := e.(type) {
	case *And:
		return AndOf(c.eachTurned(x.Items)...)
	case *Or:
		return OrOf(c.eachTurned(x.Items)...)
	case *Not:
		opposite := complement(x)
		switch {
		case opposite == nil:
		case x.Strict:
			return opposite
		default:
			if fields := Reads(opposite.L); summed(opposite.L) && len(fields) > 0 {
				items := []Expr{opposite}
				for _, name := range fields {
					items = append(items, c.null(F(name)))
				}
				return OrOf(items...)
			}
		}
	}
	return e
}

// summed reports whether a value is a field, a number, or a sum, a difference
// or a product of such values: it is there exactly when every field it reads
// is.
func summed(e Expr) bool {
	switch x := e.(type) {
	case *Field:
		return true
	case *Lit:
		return number(x)
	case *Arith:
		return (x.Op == "+" || x.Op == "-" || x.Op == "*") && summed(x.L) && summed(x.R)
	}
	return false
}

func (c *canon) eachTurned(items []Expr) []Expr {
	out := make([]Expr, len(items))
	for i, item := range items {
		out[i] = c.turned(item)
	}
	return out
}

// null writes "has no value". Where the rows without a value are not compared
// (Loose.Missing) no row is left for it, and where empty text is no value
// (Loose.Empty) it is "has no text".
func (c *canon) null(of Expr) Expr {
	switch {
	case c.loose.Missing:
		return boolean(false)
	case c.loose.Empty:
		// Asked of a value or of its text, as IsEmpty is.
		return &IsEmpty{X: readAsText(of)}
	}
	return &IsNull{X: of}
}

// complement returns the test the other way round of a negated order test of
// a value that is there whenever its fields are, against a number or a time;
// nil for any other negation.
func complement(not *Not) *Cmp {
	x, ok := not.X.(*Cmp)
	if !ok || x.Op == Eq {
		return nil
	}
	if !total(x.L) {
		return nil
	}
	lit, ok := x.R.(*Lit)
	if !ok || lit.Kind != Int && lit.Kind != Float && lit.Kind != Time && lit.Kind != Duration {
		return nil
	}
	op := map[CmpOp]CmpOp{Lt: Ge, Le: Gt, Gt: Le, Ge: Lt}[x.Op]
	return reached(&Cmp{Op: op, L: x.L, R: x.R}).(*Cmp)
}

// empty writes "has no value or is empty text". Where the rows without a
// value are not compared it is a test of the text, and where empty text is
// such a row as well (Loose.Empty) no row is left for it.
func (c *canon) empty(of Expr) Expr {
	switch {
	case c.loose.Missing && c.loose.Empty:
		return boolean(false)
	case c.loose.Missing:
		return &Cmp{Op: Eq, L: of, R: Str("")}
	}
	return &IsEmpty{X: of}
}

// literals reports whether every item is a literal.
func literals(items []Expr) bool {
	for _, item := range items {
		if _, ok := item.(*Lit); !ok {
			return false
		}
	}
	return true
}

// says reports whether a value is the truth value, as such or as its text.
func says(e Expr, value bool) bool {
	lit, ok := e.(*Lit)
	return ok && (lit.Kind == Bool || lit.Kind == String) && lit.Text == strconv.FormatBool(value)
}

// tested reports whether an expression is a test, not a value.
func tested(e Expr) bool {
	switch e.(type) {
	case *And, *Or, *Not, *Cmp, *Match, *In, *InQuery, *IsNull, *IsEmpty:
		return true
	}
	return false
}

func tests(items []Expr) []Expr {
	out := make([]Expr, len(items))
	for i, item := range items {
		out[i] = test(item)
	}
	return out
}

// letterCase gives a text test its one spelling of letter case. A test of the
// lower-case value against lower-case text is a test of the value that
// ignores letter case, and text that is compared without letter case is
// written in lower case. texts is changed in place.
func (c *canon) letterCase(value Expr, ci bool, texts []string) (Expr, bool) {
	value, ci = plainCase(value, ci, texts)
	if call, ok := value.(*Call); ok && (ci || c.loose.Case) && len(call.Args) == 1 && (call.Fn == FnLower || call.Fn == FnUpper) {
		// Without letter case, the case of the value does not matter either.
		value = call.Args[0]
	}
	if ci || c.loose.Case {
		for i, text := range texts {
			texts[i] = strings.ToLower(text)
		}
	}
	// Text without a letter that has two cases is the same with and without
	// letter case.
	return value, ci && !uncased(texts)
}

// wholeValue is the value of a comparison with texts: by the rule of letter
// case, and without a conversion to text that says nothing more (textAsRead).
// texts is changed in place.
func (c *canon) wholeValue(value Expr, ci bool, texts []string) (Expr, bool) {
	value, ci = c.letterCase(textAsRead(value, texts, true), ci, texts)
	return textAsRead(value, texts, true), ci
}

// uncased reports whether no character of the texts has another letter case.
func uncased(texts []string) bool {
	for _, text := range texts {
		for _, r := range text {
			if unicode.SimpleFold(r) != r {
				return false
			}
		}
	}
	return true
}

// relative reports whether a value depends on the moment the query runs and
// on nothing in the row: now(), ago(1h).
func relative(e Expr) bool {
	clock, row := false, false
	Walk(e, func(n Expr) {
		switch x := n.(type) {
		case *Call:
			clock = clock || x.Fn == FnNow || x.Fn == FnAgo
		case *Lit, *Arith, *Neg:
		default:
			row = true
		}
	})
	return clock && !row
}

// bound writes a comparison with a moment relative to now in one form: the
// moment on the right, and the bound itself inside. The query does not say
// when it runs, so no row can be told to lie on the bound.
func bound(e Expr) Expr {
	x, ok := e.(*Cmp)
	if !ok || x.Op == Eq {
		return e
	}
	if relative(x.L) && !relative(x.R) {
		x.L, x.R, x.Op = x.R, x.L, flipped(x.Op)
	}
	if !relative(x.R) || relative(x.L) {
		return x
	}
	switch x.Op {
	case Gt:
		x.Op = Ge
	case Lt:
		x.Op = Le
	}
	return x
}

func flipped(op CmpOp) CmpOp {
	switch op {
	case Lt:
		return Gt
	case Le:
		return Ge
	case Gt:
		return Lt
	case Ge:
		return Le
	}
	return op
}

// timeFormat writes a time format in its one spelling: the sub-second part
// with its number of digits (%Q is %3Q, %N is %9N) and the letters that stand
// for several (%F is the date, %T and %R the time of day).
func timeFormat(format string) string {
	return strings.NewReplacer("%%", "%%", "%Q", "%3Q", "%N", "%9N", "%F", "%Y-%m-%d", "%T", "%H:%M:%S", "%R", "%H:%M").Replace(format)
}

// anyPlace is a term test as the note "term-match" declares it: the text
// anywhere in the value. That keeps every match of a whole term, of the start
// of a term and of the end of one; the start or the end of the value would
// lose the terms further in.
func anyPlace(kind MatchKind) MatchKind {
	switch kind {
	case Term, TermPrefix, TermSuffix:
		return Contains
	}
	return kind
}

// ordered puts the literal of a comparison on the right, and the sides of an
// equality in one order.
func ordered(x *Cmp) Expr {
	_, left := x.L.(*Lit)
	_, right := x.R.(*Lit)
	swap := left && !right
	if x.Op == Eq && left == right && DumpExpr(x.R) < DumpExpr(x.L) {
		swap = true
	}
	if !swap {
		return x
	}
	x.L, x.R, x.Op = x.R, x.L, flipped(x.Op)
	return x
}

// pattern turns a wildcard pattern into the plain test it says, where it says
// one.
func (c *canon) pattern(x *Match) Expr {
	var tokens []GlobTok
	for _, tok := range x.Glob {
		n := len(tokens)
		switch {
		case tok.Any:
			if n > 0 && tokens[n-1].Any {
				continue
			}
		case tok.One:
		case tok.Lit == "":
			continue
		case n > 0 && !tokens[n-1].Any && !tokens[n-1].One:
			tokens[n-1].Lit += tok.Lit
			continue
		}
		tokens = append(tokens, tok)
	}
	plain := func(tok GlobTok) bool { return !tok.Any && !tok.One }
	test := func(kind MatchKind, text string) Expr {
		return &Match{Kind: kind, X: x.X, Pattern: Str(text), CI: x.CI}
	}
	switch {
	case len(tokens) == 0:
		return &Cmp{Op: Eq, L: x.X, R: Str(""), CI: x.CI}
	case len(tokens) == 1 && tokens[0].Any:
		// Any text, also none: the field has a value.
		if c.loose.Missing {
			return boolean(true)
		}
		return &Not{X: &IsNull{X: x.X}}
	case len(tokens) == 1 && plain(tokens[0]):
		return &Cmp{Op: Eq, L: x.X, R: Str(tokens[0].Lit), CI: x.CI}
	case len(tokens) == 2 && plain(tokens[0]) && tokens[1].Any:
		return test(Prefix, tokens[0].Lit)
	case len(tokens) == 2 && tokens[0].Any && plain(tokens[1]):
		return test(Suffix, tokens[1].Lit)
	case len(tokens) == 3 && tokens[0].Any && plain(tokens[1]) && tokens[2].Any:
		return test(Contains, tokens[1].Lit)
	}
	x.Glob = tokens
	return x
}

// computed returns the result of adding, subtracting or multiplying two
// whole numbers that are written out. A division is left as it is: the
// languages do not agree on what one of whole numbers gives.
func computed(x *Arith) (Expr, bool) {
	l, lok := x.L.(*Lit)
	r, rok := x.R.(*Lit)
	if !lok || !rok || l.Kind != Int || r.Kind != Int {
		return nil, false
	}
	a, aok := new(big.Int).SetString(l.Text, 10)
	b, bok := new(big.Int).SetString(r.Text, 10)
	if !aok || !bok {
		return nil, false
	}
	switch x.Op {
	case "+":
		a.Add(a, b)
	case "-":
		a.Sub(a, b)
	case "*":
		a.Mul(a, b)
	default:
		return nil, false
	}
	if !a.IsInt64() {
		return nil, false
	}
	return &Lit{Kind: Int, Text: a.String()}, true
}

// readsText lists the functions that read their first argument as text.
var readsText = map[string]bool{FnExtract: true, FnLower: true, FnUpper: true, FnSubstr: true, FnReplace: true, FnReplaceRe: true,
	FnTrim: true, FnLTrim: true, FnRTrim: true, FnSplit: true, FnLen: true}

// readAsText is a value as a text test or a text function reads it: the
// value as text is the value there.
func readAsText(e Expr) Expr {
	for {
		call, ok := e.(*Call)
		if !ok || call.Fn != FnToString || len(call.Args) != 1 {
			return e
		}
		e = call.Args[0]
	}
}

// number reports whether a literal is a number.
func number(lit *Lit) bool { return lit.Kind == Int || lit.Kind == Float }

// reached writes a comparison of a length or of a number of items, which
// are whole numbers, with the bound it reaches: above n is at least n+1,
// below n is at most n-1.
func reached(e Expr) Expr {
	x, ok := e.(*Cmp)
	if !ok || x.Op != Gt && x.Op != Lt {
		return e
	}
	call, ok := x.L.(*Call)
	if !ok || call.Fn != FnLen && call.Fn != FnArrayLen {
		return e
	}
	lit, ok := x.R.(*Lit)
	if !ok || lit.Kind != Int {
		return e
	}
	n, err := strconv.ParseInt(lit.Text, 10, 64)
	if err != nil || n == math.MaxInt64 || n == math.MinInt64 {
		return e
	}
	if x.Op == Gt {
		x.Op, n = Ge, n+1
	} else {
		x.Op, n = Le, n-1
	}
	x.R = &Lit{Span: lit.Span, Kind: Int, Text: strconv.FormatInt(n, 10)}
	return x
}

// uncounted returns a grouping by keys without its one count of all rows,
// where none of the steps after it reads that count: the step that lists
// the values of the keys alone (Loose.Counted).
func uncounted(st Stage, after []Stage) Stage {
	x, ok := st.(*Aggregate)
	if !ok || len(x.Keys) == 0 || len(x.Aggs) != 1 || x.Scope != 0 {
		return st
	}
	count := x.Aggs[0]
	if count.Fn != AggCount || len(count.Args) != 0 || count.Cond != nil {
		return st
	}
	for _, later := range after {
		if slices.Contains(StageReads(later), count.Name) {
			return st
		}
	}
	out := *x
	out.Aggs = nil
	return &out
}

// unlisted leaves out the sorts that say only in which order the rows of the
// result are listed: the ones after which the pipeline has nothing but tests,
// assignments and column lists. A step of any other kind may read the order
// (a limit, a dedup, a running value, a join), so a sort before one stays;
// so does a sort before a step that calls a function the plan does not know
// (the value of the row before, a row number).
func unlisted(stages []Stage) []Stage {
	end := len(stages)
scan:
	for end > 0 {
		switch st := stages[end-1].(type) {
		case *Sort, *Unsorted:
		case *Filter, *Extend, *Project:
			if callsUnknown(st) {
				break scan
			}
		default:
			break scan
		}
		end--
	}
	out := stages[:end:end]
	for _, st := range stages[end:] {
		switch st.(type) {
		case *Sort, *Unsorted:
		default:
			out = append(out, st)
		}
	}
	return out
}

// readsWholeRow reports whether a step may read every column of its rows,
// whatever names it reads: it searches the whole event, holds a part kept
// as text, or calls a function the plan has no name for.
func readsWholeRow(st Stage) bool {
	whole := callsUnknown(st)
	for _, e := range StageExprs(st) {
		Walk(e, func(x Expr) {
			switch x.(type) {
			case *AnyField, *OpaqueExpr:
				whole = true
			}
		})
	}
	return whole
}

// callsUnknown reports whether a step calls a function the plan has no name
// for: what such a function reads is not known.
func callsUnknown(st Stage) bool {
	found := false
	for _, e := range StageExprs(st) {
		Walk(e, func(x Expr) {
			if call, ok := x.(*Call); ok && call.Fn == "" {
				found = true
			}
		})
	}
	return found
}

// sortedBy reports whether the rows after the steps are in the order of a
// sort already: the last step that orders them is that sort, and only limits
// and tests follow it.
func sortedBy(stages []Stage, order *Sort) bool {
	// A key that a function the plan does not know computes may read the
	// order the rows are in: sorting by it again computes other keys.
	if callsUnknown(order) {
		return false
	}
	for i := len(stages) - 1; i >= 0; i-- {
		switch x := stages[i].(type) {
		case *Limit, *Filter, *Dedup:
			// The rows they keep stay in their order.
			continue
		case *Sort:
			return DumpStage(x) == DumpStage(order)
		}
		return false
	}
	return false
}

// MostGroups is the largest number of groups a language with a group limit
// lists for a key (LEQL): a writer of such a language writes it for a
// grouping without a limit and says so with NoteGroupLimit.
const MostGroups = 10000

// atLeast reports whether a row count written in digits is at least n.
func atLeast(count string, n uint64) bool {
	value, err := strconv.ParseUint(count, 10, 64)
	return err == nil && value >= n
}

// endsInGroups reports whether the rows after the steps are groups of an
// aggregation: all of them or the ones a test keeps, in whatever order and
// with whatever columns.
func endsInGroups(stages []Stage) bool {
	for i := len(stages) - 1; i >= 0; i-- {
		switch x := stages[i].(type) {
		case *Sort, *Filter, *Extend, *Project:
			continue
		case *Aggregate:
			return x.Scope == PerGroup
		}
		return false
	}
	return false
}

// keepsEveryRow reports whether a limit of count rows after the steps keeps
// every row: an earlier limit left no more than that, and no step since
// made rows.
func keepsEveryRow(stages []Stage, count string) bool {
	for i := len(stages) - 1; i >= 0; i-- {
		switch x := stages[i].(type) {
		case *Filter, *Sort, *Extend, *Project, *Dedup:
			continue
		case *Limit:
			left, err := strconv.ParseUint(x.N, 10, 64)
			return err == nil && atLeast(count, left)
		}
		return false
	}
	return false
}

// smallerCount returns the smaller of two row counts written in digits.
func smallerCount(a, b string) (string, bool) {
	x, errA := strconv.ParseUint(a, 10, 64)
	y, errB := strconv.ParseUint(b, 10, 64)
	if errA != nil || errB != nil {
		return "", false
	}
	return strconv.FormatUint(min(x, y), 10), true
}

// wholeNumbers is the range in which every whole number has one spelling as
// a number with a fraction.
const wholeNumbers = 1e15

// byValue writes a number that a value is compared with by its value: 2e2
// and 200.0 are 200. Only for an operand of a comparison: in arithmetic a
// number with a fraction divides in another way than a whole one. A whole
// number keeps its digits as written: where a language compares the text of
// a field, 0200 is not 200.
func byValue(e Expr) Expr {
	lit, ok := e.(*Lit)
	if !ok || lit.Kind != Float {
		return e
	}
	value, err := strconv.ParseFloat(lit.Text, 64)
	if err != nil || math.IsInf(value, 0) || math.IsNaN(value) {
		return e
	}
	if value == math.Trunc(value) && math.Abs(value) <= wholeNumbers {
		return &Lit{Span: lit.Span, Kind: Int, Text: strconv.FormatInt(int64(value), 10)}
	}
	return &Lit{Span: lit.Span, Kind: Float, Text: strconv.FormatFloat(value, 'f', -1, 64)}
}

// holdsNull reports whether one of the literals is no value.
func holdsNull(items []Expr) bool {
	for _, item := range items {
		if lit, ok := item.(*Lit); ok && lit.Kind == Null {
			return true
		}
	}
	return false
}

// decided returns what a comparison of two values that are written out says,
// where every language says the same: two texts are equal or not, and two
// numbers stand in one order. A number beside a text is left as it is (the
// languages do not agree on whether "1" is 1), and so is the order of two
// texts.
func decided(x *Cmp) (value, ok bool) {
	l, lok := x.L.(*Lit)
	r, rok := x.R.(*Lit)
	switch {
	case !lok || !rok:
		return false, false
	case l.Kind == String && r.Kind == String && x.Op == Eq:
		if l.Text == r.Text {
			return true, true
		}
		if !x.CI {
			return false, true
		}
		// Without letter case, the letters of the first alphabet only: the
		// languages do not fold the others alike.
		for _, text := range []string{l.Text, r.Text} {
			for i := 0; i < len(text); i++ {
				if text[i] >= utf8.RuneSelf {
					return false, false
				}
			}
		}
		return strings.EqualFold(l.Text, r.Text), true
	case number(l) && number(r):
		a, aok := new(big.Rat).SetString(l.Text)
		b, bok := new(big.Rat).SetString(r.Text)
		if !aok || !bok {
			return false, false
		}
		switch order := a.Cmp(b); x.Op {
		case Eq:
			return order == 0, true
		case Lt:
			return order < 0, true
		case Le:
			return order <= 0, true
		case Gt:
			return order > 0, true
		case Ge:
			return order >= 0, true
		}
	}
	return false, false
}

// textFns are the functions whose result is text.
var textFns = map[string]bool{FnLower: true, FnUpper: true, FnSubstr: true, FnConcat: true, FnReplace: true, FnReplaceRe: true,
	FnTrim: true, FnLTrim: true, FnRTrim: true, FnToString: true, FnFormatTime: true, FnArrayJoin: true}

// isText reports whether a value is text whatever the row holds.
func isText(e Expr) bool {
	switch x := e.(type) {
	case *Lit:
		return x.Kind == String
	case *Call:
		return textFns[x.Fn]
	}
	return false
}

// plainReplace returns replace(s, text, new) for a replace_re(s, regex, new)
// whose expression is nothing but that text and whose new text names no group
// of it: every match is the text itself.
func plainReplace(x *Call) (Expr, bool) {
	if len(x.Args) != 3 {
		return nil, false
	}
	regex, rok := x.Args[1].(*Lit)
	with, wok := x.Args[2].(*Lit)
	if !rok || !wok || regex.Kind != String || with.Kind != String {
		return nil, false
	}
	tokens, ok := globOf(regex.Text, false)
	if !ok || len(tokens) != 1 || tokens[0].Lit == "" {
		return nil, false
	}
	// In the new text of an expression a backslash is written twice, and one
	// before a digit names a group.
	var text strings.Builder
	for i := 0; i < len(with.Text); i++ {
		if with.Text[i] == '\\' {
			if i++; i == len(with.Text) || with.Text[i] != '\\' {
				return nil, false
			}
		}
		text.WriteByte(with.Text[i])
	}
	return &Call{Fn: FnReplace, Args: []Expr{x.Args[0], Str(tokens[0].Lit), Str(text.String())}}, true
}

// oneFormat joins a time written in pieces, concat(format_time(t, a), "T",
// format_time(t, b)), into one format_time(t, a + "T" + b).
func oneFormat(x *Call) Expr {
	var of Expr
	var format strings.Builder
	for _, arg := range x.Args {
		switch a := arg.(type) {
		case *Lit:
			if a.Kind != String || strings.Contains(a.Text, "%") {
				return x
			}
			format.WriteString(a.Text)
		case *Call:
			if a.Fn != FnFormatTime || len(a.Args) != 2 {
				return x
			}
			piece, ok := a.Args[1].(*Lit)
			if !ok || piece.Kind != String || of != nil && DumpExpr(of) != DumpExpr(a.Args[0]) {
				return x
			}
			of = a.Args[0]
			format.WriteString(piece.Text)
		default:
			return x
		}
	}
	if of == nil {
		return x
	}
	return &Call{Fn: FnFormatTime, Args: []Expr{of, Str(timeFormat(format.String()))}}
}

// seconds writes a time span as its number of seconds: a language without a
// type for time spans counts them so (5m and 300 are one value). A span it
// cannot read stays as it is.
// written reads a moment as the languages write one: a date, or a date and a
// time of day, with one digit or two for the month, the day and the hour,
// with a fraction of the second or without, and with a zone or without.
var written = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})(?:[T ](\d{1,2}):(\d{2})(?::(\d{2})(?:\.(\d{1,9}))?)?)?\s*(Z|z|[+-]\d{2}:?\d{2})?$`)

// moment writes a point in time in one spelling: at the zero meridian, the
// time of day always there, the fraction of a second only when it is not
// zero. A moment without a zone is at the zero meridian (so Kusto, EQL and
// FQL read it; the zone of a Splunk search is the user's and not in the
// query). Text it cannot read stays as it is.
func moment(text string) string {
	m := written.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return text
	}
	pad := func(s string) string {
		if len(s) == 1 {
			return "0" + s
		}
		if s == "" {
			return "00"
		}
		return s
	}
	zone := strings.ToUpper(m[8])
	switch {
	case zone == "":
		zone = "Z"
	case zone != "Z" && !strings.Contains(zone, ":"):
		zone = zone[:3] + ":" + zone[3:]
	}
	iso := m[1] + "-" + pad(m[2]) + "-" + pad(m[3]) + "T" + pad(m[4]) + ":" + pad(m[5]) + ":" + pad(m[6])
	if m[7] != "" {
		iso += "." + m[7]
	}
	at, err := time.Parse(time.RFC3339Nano, iso+zone)
	if err != nil {
		return text
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// ownDialect marks the canonical text of a regular expression that only its
// own dialect reads the way it is meant.
const ownDialect = "(?lucene)"

func seconds(text string) *Lit {
	units := []struct {
		suffix string
		factor float64
	}{{"ms", 0.001}, {"s", 1}, {"m", 60}, {"h", 3600}, {"d", 86400}, {"w", 604800}}
	for _, unit := range units {
		number, ok := strings.CutSuffix(text, unit.suffix)
		if !ok {
			continue
		}
		value, err := strconv.ParseFloat(number, 64)
		if err != nil {
			continue
		}
		value *= unit.factor
		if math.Abs(value) > 1e15 {
			break
		}
		if value == math.Trunc(value) {
			return &Lit{Kind: Int, Text: strconv.FormatInt(int64(value), 10)}
		}
		return &Lit{Kind: Float, Text: strconv.FormatFloat(value, 'f', -1, 64)}
	}
	return &Lit{Kind: Duration, Text: text}
}

func boolean(value bool) *Lit { return &Lit{Kind: Bool, Text: strconv.FormatBool(value)} }

// truth returns the value of a literal true or false.
func truth(e Expr) (value, ok bool) {
	lit, isLit := e.(*Lit)
	if !isLit || lit.Kind != Bool {
		return false, false
	}
	return lit.Text == "true", true
}

// logic brings an And, Or or Not whose parts are canonical to canonical form.
func (c *canon) logic(e Expr) Expr {
	// A negation that folding makes strict or plain is turned again.
	tidy := func(e Expr) Expr { return Simplify(settled(c.turned(Simplify(settled(e))))) }
	e = tidy(e)
	for range logicRounds {
		// Taking a test out can show another one that says the same.
		after := tidy(absorbed(e, c.loose.Empty))
		if DumpExpr(after) == DumpExpr(e) {
			break
		}
		e = after
	}
	return inOrder(e)
}

// logicRounds bounds the rounds of logic. Every round says the same condition
// in another way, so one that has not settled by then is still right: it may
// read as a difference, it does not hold the comparison up.
const logicRounds = 64

// absorbed drops from an And and from an Or what another item already says.
//
//	(and a (or a b))         is  a
//	(or a (and a b))         is  a
//	(and a (or (not a) b))   is  (and a b)
//	(or a (and (not a) b))   is  (or a b)
//
// And a test that holds only for a field with text says that the field is
// not empty, also for what stands deeper in the items beside it (given):
//
//	(and (eq f "x") (not (isempty f)))   is  (eq f "x")
//	(or (isempty f) (not (eq f "x")))    is  (not (eq f "x"))
//
// empty says that empty text is no value: a comparison of two fields then
// holds only where both have text.
func absorbed(e Expr, empty bool) Expr {
	var items []Expr
	and := false
	switch x := e.(type) {
	case *And:
		items, and = x.Items, true
	case *Or:
		items = x.Items
	default:
		return e
	}
	// The condition that comes in stays as it is: logic compares with it.
	items = append([]Expr(nil), items...)
	said := map[string]bool{}
	for i, item := range items {
		items[i] = absorbed(item, empty)
		said[DumpExpr(items[i])] = true
		for _, one := range eachValue(items[i], and) {
			said[DumpExpr(one)] = true
		}
	}
	// opposite is the text of the plain negation of a test.
	opposite := func(e Expr) string {
		if not, ok := e.(*Not); ok {
			if not.Strict {
				return ""
			}
			return DumpExpr(not.X)
		}
		return DumpExpr(&Not{X: e})
	}
	var out []Expr
	for _, item := range items {
		var members []Expr
		switch inner := item.(type) {
		case *Or:
			if and {
				members = inner.Items
			}
		case *And:
			if !and {
				members = inner.Items
			}
		}
		if members == nil {
			out = append(out, item)
			continue
		}
		repeats := false
		var kept []Expr
		for _, m := range members {
			switch {
			case said[DumpExpr(m)]:
				repeats = true
			case said[opposite(m)]:
				// Settled by the item beside: it adds nothing here.
			default:
				kept = append(kept, m)
			}
		}
		switch {
		case repeats:
		case len(kept) == 0:
			out = append(out, item)
		case and:
			out = append(out, OrOf(kept...))
		default:
			out = append(out, AndOf(kept...))
		}
	}
	// What the other items say about a field having a value holds inside an
	// item. A negation "for the rows that have the field" says so too; it
	// makes such a negation plain where that one stands deeper, and stays as
	// it is beside one of its own depth: one of the two has to say it.
	//
	// The items are taken one after the other, each with what the others say
	// as they stand by then: two items must not each drop what only the other
	// says. Those that hold several tests come first, so that a test said
	// once beside them stays and what repeats it inside them goes.
	fact := func(item Expr) [2]map[string]int {
		if and {
			return [2]map[string]int{required(item, true, empty), required(item, false, empty)}
		}
		lacks := lacking(item, empty)
		return [2]map[string]int{lacks, lacks}
	}
	facts, known := make([][2]map[string]int, len(out)), false
	for i, item := range out {
		facts[i] = fact(item)
		known = known || len(facts[i][0]) > 0
	}
	if known {
		order, keys := make([]int, len(out)), make([]string, len(out))
		for i, item := range out {
			order[i], keys[i] = i, DumpExpr(item)
		}
		sort.SliceStable(order, func(a, b int) bool {
			if first, second := several(out[order[a]]), several(out[order[b]]); first != second {
				return first
			}
			return keys[order[a]] < keys[order[b]]
		})
		for _, i := range order {
			has, sure := map[string]int{}, map[string]int{}
			for j := range out {
				if j != i {
					raise(has, facts[j][0])
					raise(sure, facts[j][1])
				}
			}
			if len(has) > 0 {
				out[i] = given(out[i], has, sure)
				facts[i] = fact(out[i])
			}
		}
	}
	if and {
		return AndOf(out...)
	}
	return OrOf(out...)
}

// eachValue returns what a test with a list says about every value of the
// list. In an "and", a field that is none of the values is not any one of
// them; in an "or", a field that is one of them is so when it is any one.
func eachValue(item Expr, and bool) []Expr {
	list, isList := item.(*In)
	not, negated := item.(*Not)
	if negated {
		list, isList = not.X.(*In)
	}
	if !isList || negated != and {
		return nil
	}
	var out []Expr
	for _, value := range list.Items {
		one := Expr(&Cmp{Op: Eq, L: list.X, R: value, CI: list.CI})
		if negated {
			out = append(out, &Not{X: one})
			if not.Strict {
				out = append(out, &Not{X: one, Strict: true})
			}
			continue
		}
		out = append(out, one)
	}
	return out
}

// several reports whether a condition holds several tests.
func several(e Expr) bool {
	switch e.(type) {
	case *And, *Or:
		return true
	}
	return false
}

// What a condition says about a field: that it has a value, or that it has
// one that is not empty text.
const (
	valued = 1
	texted = 2
)

// raise takes the facts of more into facts.
func raise(facts, more map[string]int) {
	for name, level := range more {
		facts[name] = max(facts[name], level)
	}
}

// required returns what holds for the fields in every row for which a
// condition holds: the field of a test has a value, and text when the test
// can hold only for text, through "and" (any item says it) and "or" (every
// item must). With strict set, a negation "for the rows that have the field"
// counts too.
func required(e Expr, strict, empty bool) map[string]int {
	switch x := e.(type) {
	case *And:
		out := map[string]int{}
		for _, item := range x.Items {
			raise(out, required(item, strict, empty))
		}
		return out
	case *Or:
		return shared(x.Items, func(item Expr) map[string]int { return required(item, strict, empty) })
	case *Not:
		if empty, ok := x.X.(*IsEmpty); ok {
			// "Is not empty": the field has text, and so has the field whose
			// member does.
			of := empty.X
			if member, ok := of.(*Index); ok {
				of = member.X
			}
			if f, ok := of.(*Field); ok {
				return map[string]int{f.Name: texted}
			}
		}
		if !x.Strict || !strict {
			return nil
		}
		out := map[string]int{}
		for _, name := range Reads(x.X) {
			out[name] = valued
		}
		return out
	}
	return leaf(e, empty)
}

// leaf returns what a single test says about its field. Two fields compared
// need a value both, and text where empty text is no value.
func leaf(e Expr, empty bool) map[string]int {
	if name, ok := needsText(e); ok {
		return map[string]int{name: texted}
	}
	if name, ok := needsValue(e); ok {
		return map[string]int{name: valued}
	}
	if cmp, ok := e.(*Cmp); ok {
		if lit, isLit := cmp.R.(*Lit); isLit && number(lit) && summed(cmp.L) {
			// A sum compared with a number: every field of it holds one.
			out := map[string]int{}
			for _, name := range Reads(cmp.L) {
				out[name] = texted
			}
			return out
		}
		// Two fields compared: the test does not hold for a row without
		// one of them.
		left, isLeft := testedField(cmp.L)
		right, isRight := testedField(cmp.R)
		if isLeft && isRight {
			level := valued
			if empty {
				level = texted
			}
			return map[string]int{left: level, right: level}
		}
	}
	return nil
}

// lacking returns the fields without which a condition holds: the field of a
// plain negation of a test and of a test that the field has no value, through
// "or" (any item) and "and" (every item). The level says which rows the
// condition takes: those without a value, or those with empty text as well.
func lacking(e Expr, empty bool) map[string]int {
	switch x := e.(type) {
	case *IsNull:
		if f, ok := x.X.(*Field); ok {
			return map[string]int{f.Name: valued}
		}
	case *IsEmpty:
		if f, ok := x.X.(*Field); ok {
			return map[string]int{f.Name: texted}
		}
	case *Or:
		out := map[string]int{}
		for _, item := range x.Items {
			raise(out, lacking(item, empty))
		}
		return out
	case *And:
		return shared(x.Items, func(item Expr) map[string]int { return lacking(item, empty) })
	case *Not:
		if !x.Strict {
			return leaf(x.X, empty)
		}
	}
	return nil
}

// shared returns what of gives for every one of the items.
func shared(items []Expr, of func(Expr) map[string]int) map[string]int {
	var out map[string]int
	for i, item := range items {
		facts := of(item)
		if i == 0 {
			out = facts
			continue
		}
		both := map[string]int{}
		for name, level := range out {
			if other := facts[name]; other > 0 {
				both[name] = min(level, other)
			}
		}
		out = both
	}
	return out
}

// given writes a condition as it reads for the rows in which the fields have
// a value (has): there a test that one of them has none is false, and a
// negation "for the rows that have the field" is the plain one when sure
// says so. In an "and" those are the rows a test beside it leaves; in an
// "or" they are the rows an alternative beside it does not take already.
func given(e Expr, has, sure map[string]int) Expr {
	level := func(of Expr) int {
		f, ok := of.(*Field)
		if !ok {
			return 0
		}
		return has[f.Name]
	}
	switch x := e.(type) {
	case *And:
		items := make([]Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = given(item, has, has)
		}
		return settled(&And{Items: items})
	case *Or:
		items := make([]Expr, len(x.Items))
		for i, item := range x.Items {
			items[i] = given(item, has, has)
		}
		return settled(&Or{Items: items})
	case *IsEmpty:
		if level(x.X) >= texted {
			return boolean(false)
		}
	case *IsNull:
		if level(x.X) >= valued {
			return boolean(false)
		}
	case *Not:
		// A test that a field has no value is never unknown: its negation
		// has one form (tidyNot).
		switch inner := x.X.(type) {
		case *IsEmpty:
			if level(inner.X) >= texted {
				return boolean(true)
			}
			return e
		case *IsNull:
			if level(inner.X) >= valued {
				return boolean(true)
			}
			return e
		}
		reads := Reads(x.X)
		there, certain := len(reads) > 0, len(reads) > 0
		for _, name := range reads {
			there = there && has[name] >= valued
			certain = certain && sure[name] >= valued
		}
		switch {
		case x.Strict && certain:
			return &Not{X: x.X}
		case !x.Strict && there && !certain:
			// Only a negation "for the rows that have the field" beside it
			// says that the field is there: this one is for those rows too,
			// and all of them are written so.
			return &Not{X: x.X, Strict: true}
		}
	}
	return e
}

// ofEvent reports whether an expression reads the text of the event.
func ofEvent(e Expr) bool {
	found := false
	Walk(e, func(n Expr) {
		if _, ok := n.(*AnyField); ok {
			found = true
		}
	})
	return found
}

// textOf lists the functions that give text for every value and no value
// for none: a test of what they give is a test of the field they read.
var textOf = map[string]bool{FnLower: true, FnUpper: true, FnToString: true, FnTrim: true, FnLTrim: true, FnRTrim: true}

// testedField returns the field a tested value stands for: the field itself,
// or one of the textOf functions of it.
func testedField(of Expr) (string, bool) {
	for {
		call, ok := of.(*Call)
		if !ok || !textOf[call.Fn] || len(call.Args) != 1 {
			break
		}
		of = call.Args[0]
	}
	f, ok := of.(*Field)
	if !ok {
		return "", false
	}
	return f.Name, true
}

// needsValue returns the field a test reads when the test is false for a row
// without that field: a comparison with a literal, a text test, a list test.
func needsValue(e Expr) (string, bool) {
	var of Expr
	switch x := e.(type) {
	case *Cmp:
		if lit, ok := x.R.(*Lit); ok && lit.Kind != Null {
			of = x.L
		}
	case *Match:
		of = x.X
	case *In:
		if len(x.Items) > 0 {
			of = x.X
		}
	}
	return testedField(of)
}

// needsText returns the field a test reads when the test can hold only for a
// field that has a value other than empty text: a comparison with a literal
// that is not empty text, a text test for text that is not empty, an address
// in a network, a list of such literals.
func needsText(e Expr) (string, bool) {
	some := func(e Expr) bool {
		lit, ok := e.(*Lit)
		return ok && lit.Kind != Null && !(lit.Kind == String && lit.Text == "")
	}
	var of Expr
	switch x := e.(type) {
	case *Cmp:
		lit, isLit := x.R.(*Lit)
		if !some(x.R) || x.Op != Eq && isLit && lit.Kind == String {
			return "", false
		}
		of = x.L
	case *Match:
		switch x.Kind {
		case Contains, Prefix, Suffix, Term, TermPrefix, TermSuffix, CIDR:
			if !some(x.Pattern) {
				return "", false
			}
		case Glob:
			text := false
			for _, tok := range x.Glob {
				text = text || tok.One || tok.Lit != ""
			}
			if !text {
				return "", false
			}
		case Regex:
			lit, ok := x.Pattern.(*Lit)
			if !ok || lit.Kind != String || !needsCharacter(lit.Text, x.Full) {
				return "", false
			}
		default:
			return "", false
		}
		of = x.X
	case *In:
		for _, item := range x.Items {
			if !some(item) {
				return "", false
			}
		}
		if len(x.Items) == 0 {
			return "", false
		}
		of = x.X
	}
	return testedField(of)
}

// settled removes literal true and false from a condition.
func settled(e Expr) Expr {
	switch x := e.(type) {
	case *Not:
		if value, ok := truth(x.X); ok {
			return boolean(!value)
		}
	case *And:
		var items []Expr
		for _, item := range x.Items {
			value, ok := truth(item)
			switch {
			case ok && !value:
				return boolean(false)
			case !ok:
				items = append(items, item)
			}
		}
		if len(items) == 0 {
			return boolean(true)
		}
		return AndOf(items...)
	case *Or:
		var items []Expr
		for _, item := range x.Items {
			value, ok := truth(item)
			switch {
			case ok && value:
				return boolean(true)
			case !ok:
				items = append(items, item)
			}
		}
		if len(items) == 0 {
			return boolean(false)
		}
		return OrOf(items...)
	}
	return e
}

// inOrder sorts the items of every And and Or of a condition and makes the
// list tests they hold.
func inOrder(e Expr) Expr {
	switch x := e.(type) {
	case *And:
		return AndOf(arranged(x.Items, true)...)
	case *Or:
		return OrOf(arranged(x.Items, false)...)
	}
	return e
}

func arranged(in []Expr, and bool) []Expr {
	items := make([]Expr, len(in))
	for i, item := range in {
		items[i] = inOrder(item)
	}
	return sorted(listed(items, and))
}

// sorted returns the items in the order of their text, each once.
func sorted(in []Expr) []Expr {
	type keyed struct {
		key  string
		item Expr
	}
	all := make([]keyed, len(in))
	for i, item := range in {
		all[i] = keyed{DumpExpr(item), item}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].key < all[j].key })
	out := make([]Expr, 0, len(in))
	for i, k := range all {
		if i == 0 || k.key != all[i-1].key {
			out = append(out, k.item)
		}
	}
	return out
}

// listed joins the tests of one value against literals into one list test:
// in an Or the equalities and list tests, in an And their negations.
func listed(items []Expr, and bool) []Expr {
	type list struct {
		x          Expr
		ci, strict bool
		values     []Expr
		at         int
	}
	lists := map[string]*list{}
	var order []*list
	out := make([]Expr, 0, len(items))
	for _, item := range items {
		test, strict := item, false
		if and {
			not, ok := item.(*Not)
			if !ok {
				out = append(out, item)
				continue
			}
			test, strict = not.X, not.Strict
		}
		var x Expr
		var values []Expr
		var ci bool
		switch t := test.(type) {
		case *Cmp:
			if lit, ok := t.R.(*Lit); ok && t.Op == Eq && lit.Kind != Null {
				x, values, ci = t.L, []Expr{t.R}, t.CI
			}
		case *In:
			x, values, ci = t.X, t.Items, t.CI
		}
		if x == nil {
			out = append(out, item)
			continue
		}
		key := DumpExpr(x) + " " + strconv.FormatBool(ci) + strconv.FormatBool(strict)
		l := lists[key]
		if l == nil {
			l = &list{x: x, ci: ci, strict: strict, at: len(out)}
			lists[key] = l
			order = append(order, l)
			out = append(out, nil)
		}
		l.values = append(l.values, values...)
	}
	for _, l := range order {
		var test Expr
		if values := sorted(l.values); len(values) == 1 {
			test = &Cmp{Op: Eq, L: l.x, R: values[0], CI: l.ci}
		} else {
			test = &In{X: l.x, Items: values, CI: l.ci}
		}
		if and {
			test = &Not{X: test, Strict: l.strict}
		}
		out[l.at] = test
	}
	return out
}
