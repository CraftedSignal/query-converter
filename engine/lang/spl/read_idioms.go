package spl

// Forms that stand for one node of the plan. The SPL writer spells what SPL
// has no word for with them; a query written by hand that uses one means the
// same and is read the same way.

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// rawField is the field that holds the text of the event.
const rawField = "_raw"

// event gives the subject a command reads when it names a field: the text of
// the event is the whole event.
func event(name string, at plan.Span) plan.Expr {
	if name == rawField {
		return &plan.AnyField{Span: at}
	}
	return &plan.Field{Span: at, Name: name}
}

// jsonMembers reads an spath path, "a.b{0}" or "a.b{@Name}", as the members it
// walks. An XML attribute is named with an @ symbol.
func jsonMembers(value plan.Expr, path string, at plan.Span) (plan.Expr, bool) {
	if path == "" || strings.ContainsAny(path, "*/") {
		return nil, false
	}
	member := func(kind plan.LitKind, text string) {
		value = &plan.Index{Span: at, X: value, Key: &plan.Lit{Span: at, Kind: kind, Text: text}}
	}
	for _, part := range strings.Split(path, ".") {
		name := indexStep.ReplaceAllString(part, "")
		if part == "" || !strings.HasPrefix(part, name) || strings.ContainsAny(name, "{}") {
			return nil, false
		}
		if name != "" {
			member(plan.String, name)
		}
		for _, m := range indexStep.FindAllStringSubmatch(part, -1) {
			if strings.HasPrefix(m[1], "@") {
				member(plan.String, m[1])
			} else {
				member(plan.Int, m[1])
			}
		}
	}
	return value, true
}

// escapedValue matches the expression that matches the text of a value: the
// value with a backslash before every character that could mean something.
func escapedValue(e plan.Expr) (plan.Expr, bool) {
	c, ok := e.(*plan.Call)
	if !ok || c.Fn != plan.FnReplaceRe || len(c.Args) != 3 {
		return nil, false
	}
	of, _ := stringLit(c.Args[1])
	by, _ := stringLit(c.Args[2])
	return c.Args[0], of == specialChars && by == `\\\1`
}

const (
	termStart = "(^|[^0-9A-Za-z])"
	termEnd   = "($|[^0-9A-Za-z])"
)

// valuePattern reads a regular expression joined around the text of a value:
// the value the test looks for, what is before and after it, and whether
// case is ignored.
func valuePattern(e plan.Expr) (value plan.Expr, before, after string, ci, ok bool) {
	// A value looked for as it is stands alone.
	if value, ok = escapedValue(e); ok {
		return value, "", "", false, true
	}
	c, is := e.(*plan.Call)
	if !is || c.Fn != plan.FnConcat {
		return nil, "", "", false, false
	}
	args := c.Args
	if s, lit := stringLit(args[0]); lit {
		before, args = s, args[1:]
	}
	if len(args) == 2 {
		if after, ok = stringLit(args[1]); !ok {
			return nil, "", "", false, false
		}
		args = args[:1]
	}
	if len(args) != 1 {
		return nil, "", "", false, false
	}
	value, ok = escapedValue(args[0])
	before, ci = strings.CutPrefix(before, "(?i)")
	return value, before, after, ci, ok
}

// valueMatch is match(x, pattern) where the pattern is made of a value.
func valueMatch(x, pattern plan.Expr, span plan.Span) (plan.Expr, plan.Expr, bool) {
	value, before, after, ci, ok := valuePattern(pattern)
	if !ok {
		return nil, nil, false
	}
	m := &plan.Match{Span: span, X: x, Pattern: value, CI: ci}
	switch [2]string{before, after} {
	case [2]string{"", ""}:
		m.Kind = plan.Contains
	case [2]string{"^", ""}:
		m.Kind = plan.Prefix
	case [2]string{"", "$"}:
		m.Kind = plan.Suffix
	case [2]string{termStart, termEnd}:
		m.Kind = plan.Term
	case [2]string{"^", "$"}:
		return &plan.Cmp{Span: span, Op: plan.Eq, L: x, R: value, CI: ci}, value, true
	default:
		return nil, nil, false
	}
	return m, value, true
}

// found reads mvfind(a, pattern), which has a value when the list holds a
// value that matches the pattern, as the test that it does. exact reports a
// pattern that asks for one value as it is: "^text$" or a value with no
// regular expression syntax.
func found(e plan.Expr) (plan.Expr, bool, bool) {
	c, ok := e.(*plan.Call)
	if !ok || !strings.EqualFold(c.Native, "mvfind") || len(c.Args) != 2 {
		return nil, false, false
	}
	if c.Fn != "" && c.Fn != plan.FnArrayIndexOf {
		return nil, false, false
	}
	var value plan.Expr
	exact := false
	if s, lit := stringLit(c.Args[1]); lit {
		middle, start := strings.CutPrefix(s, "^")
		middle, end := strings.CutSuffix(middle, "$")
		text := literalPattern.ReplaceAllString(middle, "$1")
		if regexp.QuoteMeta(text) != middle {
			return nil, false, false
		}
		exact = start && end
		value = &plan.Lit{Span: c.Args[1].Pos(), Kind: plan.String, Text: text}
	} else {
		v, before, after, ci, ok := valuePattern(c.Args[1])
		if !ok || ci || (before != "" && before != "^") || (after != "" && after != "$") {
			return nil, false, false
		}
		exact = before == "^" && after == "$"
		value = v
	}
	return call(plan.FnArrayHas, c.Native, c.Span, c.Args[0], value), true, exact
}

// literalPattern is a character written with a backslash.
var literalPattern = regexp.MustCompile(`\\([^A-Za-z0-9])`)

// anchoredLiteral reports a pattern that asks for one value as it is: "^text$"
// with no regular expression syntax in text.
func anchoredLiteral(e plan.Expr) bool {
	s, ok := stringLit(e)
	if !ok {
		return false
	}
	middle, start := strings.CutPrefix(s, "^")
	middle, end := strings.CutSuffix(middle, "$")
	text := literalPattern.ReplaceAllString(middle, "$1")
	return start && end && regexp.QuoteMeta(text) == middle
}

var isoInstant = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}(T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?)?(Z|[+-][0-9]{2}:?[0-9]{2})?$`)

// momentOf reads strptime of a written time with the format of its spelling
// as that moment.
func momentOf(args []plan.Expr, span plan.Span) (plan.Expr, bool) {
	text, a := stringLit(args[0])
	format, b := stringLit(args[1])
	m := isoInstant.FindStringSubmatch(text)
	if !a || !b || m == nil {
		return nil, false
	}
	want := "%Y-%m-%d"
	if m[1] != "" {
		want += "T%H:%M:%S"
	}
	if m[2] != "" {
		want += ".%N"
	}
	if m[3] != "" {
		want += "%Z"
	}
	if format != want {
		return nil, false
	}
	return &plan.Lit{Span: span, Kind: plan.Time, Text: text}, true
}

// timeOfText reads the ISO spellings of a time, tried one after the other and
// then as a number, as the conversion to a time.
func (r *reader) timeOfText(n *node) (plan.Expr, bool) {
	if len(n.kids) != len(isoFormats)+1 {
		return nil, false
	}
	named := func(k *node, name string, args int) bool {
		return k.op == "call" && strings.EqualFold(k.name, name) && len(k.kids) == args
	}
	number := n.kids[len(isoFormats)]
	if !named(number, "tonumber", 1) {
		return nil, false
	}
	of := r.value(number.kids[0])
	for i, format := range isoFormats {
		k := n.kids[i]
		if !named(k, "strptime", 2) || k.kids[1].op != "str" || k.kids[1].name != format || plan.DumpExpr(r.value(k.kids[0])) != plan.DumpExpr(of) {
			return nil, false
		}
	}
	return call(plan.FnToTime, n.name, n.span(), of), true
}

// capture reads if(match(x, r), replace(x, <the whole value around r>, "\n"),
// null()) as the text group n of r matches.
func (r *reader) capture(n *node) (plan.Expr, bool) {
	test, then, other := n.kids[0], n.kids[1], n.kids[2]
	named := func(k *node, name string, args int) bool {
		return k.op == "call" && strings.EqualFold(k.name, name) && len(k.kids) == args
	}
	if !named(test, "match", 2) || !named(then, "replace", 3) || !named(other, "null", 0) ||
		test.kids[1].op != "str" || then.kids[1].op != "str" || then.kids[2].op != "str" {
		return nil, false
	}
	x := r.value(test.kids[0])
	if plan.DumpExpr(x) != plan.DumpExpr(r.value(then.kids[0])) {
		return nil, false
	}
	pattern, whole := test.kids[1].name, then.kids[1].name
	group, err := strconv.Atoi(strings.TrimPrefix(then.kids[2].name, `\`))
	if err != nil || group < 1 || group > 9 {
		return nil, false
	}
	const around, rest = `^[\s\S]*?`, `[\s\S]*$`
	switch whole {
	case around + "(?:" + pattern + ")" + rest:
	case around + "(" + pattern + ")" + rest:
		if group != 1 {
			return nil, false
		}
		group = 0
	default:
		return nil, false
	}
	at := n.span()
	return call(plan.FnExtract, "replace", at, x, &plan.Lit{Span: test.kids[1].span(), Kind: plan.String, Text: pattern},
		&plan.Lit{Span: at, Kind: plan.Int, Text: strconv.Itoa(group)}), true
}

// truncated reads if(tonumber(x)<0, ceiling(tonumber(x)), floor(tonumber(x))),
// the number without its fraction, as the conversion to a whole number.
func truncated(args []plan.Expr, span plan.Span) (plan.Expr, bool) {
	test, ok := args[0].(*plan.Cmp)
	up, a := args[1].(*plan.Call)
	down, b := args[2].(*plan.Call)
	if !ok || !a || !b || test.Op != plan.Lt || up.Fn != plan.FnCeil || down.Fn != plan.FnFloor || len(up.Args) != 1 || len(down.Args) != 1 {
		return nil, false
	}
	number, ok := test.L.(*plan.Call)
	if zero, lit := intValue(test.R); !ok || !lit || zero != 0 || number.Fn != plan.FnToNumber || len(number.Args) != 1 {
		return nil, false
	}
	want := plan.DumpExpr(number)
	if plan.DumpExpr(up.Args[0]) != want || plan.DumpExpr(down.Args[0]) != want {
		return nil, false
	}
	return call(plan.FnToInt, "floor", span, number.Args[0]), true
}

// unitNames are the units whole numbers of which time_diff counts, by their
// seconds.
var unitNames = map[int]string{1: "second", 60: "minute", 3600: "hour", 86400: "day"}

// timeBetween reads if(a<b, -floor((b-a)/n), floor((a-b)/n)), the whole units
// of n seconds from b to a, as that difference.
func timeBetween(args []plan.Expr, span plan.Span) (plan.Expr, bool) {
	test, ok := args[0].(*plan.Cmp)
	back, a := args[1].(*plan.Neg)
	if !ok || !a || test.Op != plan.Lt {
		return nil, false
	}
	later, earlier := test.L, test.R
	units := func(e plan.Expr, from, to plan.Expr) (int, bool) {
		floor, ok := e.(*plan.Call)
		if !ok || floor.Fn != plan.FnFloor || len(floor.Args) != 1 {
			return 0, false
		}
		ratio, ok := floor.Args[0].(*plan.Arith)
		if !ok || ratio.Op != "/" {
			return 0, false
		}
		diff, ok := ratio.L.(*plan.Arith)
		size, lit := intValue(ratio.R)
		ok = ok && lit && diff.Op == "-" && plan.DumpExpr(diff.L) == plan.DumpExpr(from) && plan.DumpExpr(diff.R) == plan.DumpExpr(to)
		return size, ok && unitNames[size] != ""
	}
	n, forth := units(args[2], later, earlier)
	m, reverse := units(back.X, earlier, later)
	if !forth || !reverse || n != m {
		return nil, false
	}
	return call(plan.FnTimeDiff, "floor", span, &plan.Lit{Span: span, Kind: plan.String, Text: unitNames[n]}, later, earlier), true
}

// multipleBelow reads floor(x/n)*n, x rounded down to a multiple of n.
func multipleBelow(a *plan.Arith) (plan.Expr, bool) {
	down, ok := a.L.(*plan.Call)
	if a.Op != "*" || !ok || down.Fn != plan.FnFloor || len(down.Args) != 1 {
		return nil, false
	}
	ratio, ok := down.Args[0].(*plan.Arith)
	if !ok || ratio.Op != "/" {
		return nil, false
	}
	size, ok := a.R.(*plan.Lit)
	by, lit := ratio.R.(*plan.Lit)
	if !ok || !lit || size.Kind != plan.Int || by.Kind != plan.Int || size.Text != by.Text {
		return nil, false
	}
	return call(plan.FnBin, "floor", a.Span, ratio.L, size), true
}

// pieces reads the number of pieces a literal text cuts a value into, less
// one, as the number of times the text is in it.
func pieces(a *plan.Arith) (plan.Expr, bool) {
	one := func(e plan.Expr) bool { n, ok := intValue(e); return ok && n == 1 }
	args := func(e plan.Expr, fn string, n int) ([]plan.Expr, bool) {
		c, ok := e.(*plan.Call)
		if !ok || c.Fn != fn || len(c.Args) != n {
			return nil, false
		}
		return c.Args, true
	}
	or, ok := args(a.L, plan.FnCoalesce, 2)
	if a.Op != "-" || !one(a.R) || !ok || !one(or[1]) {
		return nil, false
	}
	count, ok := args(or[0], plan.FnArrayLen, 1)
	if !ok {
		return nil, false
	}
	cut, ok := args(count[0], plan.FnSplit, 2)
	if !ok {
		return nil, false
	}
	marked, ok := args(cut[0], plan.FnReplaceRe, 3)
	if !ok {
		return nil, false
	}
	mark, _ := stringLit(cut[1])
	with, _ := stringLit(marked[2])
	pattern, _ := stringLit(marked[1])
	text := literalPattern.ReplaceAllString(pattern, "$1")
	if mark != splitMark || with != splitMark || text == "" || regexp.QuoteMeta(text) != pattern {
		return nil, false
	}
	return call(plan.FnCountOf, "split", a.Span, marked[0], &plan.Lit{Span: a.Span, Kind: plan.String, Text: text}), true
}

// rowsSet reads makeresults followed by an eval of written values as the one
// row they make.
func rowsSet(p *plan.Pipeline) {
	s := p.Source
	if s == nil || s.Kind != plan.SourceOpaque || s.Origin == nil || s.Origin.Text != "makeresults" || len(p.Stages) == 0 {
		return
	}
	set, ok := p.Stages[0].(*plan.Extend)
	if !ok {
		return
	}
	out := &plan.Source{Span: plan.Span{Start: s.Start, End: set.End}, Kind: plan.SourceRows, Rows: [][]plan.Expr{nil}}
	for _, a := range set.Sets {
		if l, ok := a.Value.(*plan.Lit); !ok || l.Kind == plan.Null {
			return
		}
		out.Names, out.Rows[0] = append(out.Names, a.Name), append(out.Rows[0], a.Value)
	}
	p.Source, p.Stages = out, p.Stages[1:]
}

// idioms reads the steps the writer spells with several commands as one, and
// the tests of the raw event as tests of the event.
func idioms(q *plan.Query) {
	// The inner pipelines come first: reading a join copies its right side.
	for _, p := range slices.Backward(plan.Pipelines(q)) {
		rowsSet(p)
		p.Stages = plan.NormalizeCountCopies(p.Stages)
		p.Stages = helpers(lookups(listLimits(unmatched(p.Stages))))
		p.Stages = readSortTypes(p.Source, p.Stages)
		p.Stages = globalExtremals(q.Text, p.Source, p.Stages)
		p.Stages = groupedExtremals(p.Source, p.Stages)
		p.Stages = pickedRows(lastRows(filledTests(asAggregated(placedSorts(p.Stages)))))
	}
	// Mapping copies the sub-queries, which a writer then no longer finds in
	// the query, so it is done only where the raw event is named.
	if !strings.Contains(q.Text, rawField) {
		return
	}
	q.Root = plan.MapPipeline(q.Root, func(e plan.Expr) plan.Expr {
		if m, ok := e.(*plan.Match); ok {
			return wholeEvent(m)
		}
		return e
	})
}

// wholeEvent gives a test of the raw event as a test of the whole event; one
// of the raw event in lower or upper case, for a pattern in that case, ignores
// case.
func wholeEvent(m *plan.Match) plan.Expr {
	subject, fold := m.X, func(string) string { return "" }
	if c, ok := subject.(*plan.Call); ok && len(c.Args) == 1 {
		switch c.Fn {
		case plan.FnLower:
			subject, fold = c.Args[0], strings.ToLower
		case plan.FnUpper:
			subject, fold = c.Args[0], strings.ToUpper
		}
	}
	f, ok := subject.(*plan.Field)
	if !ok || f.Name != rawField {
		return m
	}
	out := *m
	out.X = &plan.AnyField{Span: f.Span}
	if subject != m.X {
		text, lit := stringLit(m.Pattern)
		for _, t := range m.Glob {
			text, lit = text+t.Lit, true
		}
		if !lit || fold(text) != text {
			return m
		}
		out.CI = true
	}
	return &out
}

// lastRows reads tail of sorted rows, which gives them "in reverse order",
// followed by the same sort as the last rows of that order.
// pickedRows reads "sort 0 -by | dedup keys", the writer's form of
// arg_max(by, *) by keys, as that aggregation: the first row of each key in
// the order by is the row where by is largest.
func pickedRows(stages []plan.Stage) []plan.Stage {
	for i := 0; i+1 < len(stages); i++ {
		sort, a := stages[i].(*plan.Sort)
		dedup, b := stages[i+1].(*plan.Dedup)
		if !a || !b || len(sort.Keys) != 1 || dedup.N != "" && dedup.N != "1" || len(dedup.Keys) == 0 {
			continue
		}
		// A sort the reader added in front of dedup has the dedup's span; a
		// sort written before dedup has its own.
		if sort.Span == dedup.Span {
			continue
		}
		if i+2 < len(stages) {
			switch stages[i+2].(type) {
			case *plan.Join, *plan.Extend, *plan.Project:
				continue
			}
		}
		key := sort.Keys[0]
		if !key.Desc || key.Nulls != plan.NullsLast {
			continue
		}
		var by plan.Expr
		switch x := key.Value.(type) {
		case *plan.EventTime:
			by = x
		case *plan.Field:
			if x.Name != timeField && x.Name != plan.TimeName {
				continue
			}
			by = &plan.EventTime{Span: x.Span}
		default:
			continue
		}
		name := plan.TimeName
		var keys []plan.Key
		ok := true
		for _, k := range dedup.Keys {
			f, isField := k.(*plan.Field)
			if !isField {
				ok = false
				break
			}
			keys = append(keys, plan.Key{Span: f.Span, Name: f.Name})
		}
		if !ok {
			continue
		}
		agg := &plan.Aggregate{Span: sort.Span, Keys: keys, Aggs: []plan.Agg{{Span: sort.Span, Name: name, Fn: plan.AggArgMax, Native: "latest", Args: []plan.Expr{by, &plan.Star{Span: sort.Span}}}}}
		agg.Span.End = dedup.End
		stages = append(append(stages[:i:i], agg), stages[i+2:]...)
	}
	return stages
}

func lastRows(stages []plan.Stage) []plan.Stage {
	for i := 0; i+2 < len(stages); i++ {
		first, a := stages[i].(*plan.Sort)
		top, b := stages[i+1].(*plan.Top)
		again, c := stages[i+2].(*plan.Sort)
		if !a || !b || !c || !sameKeys(top.Keys, reversed(first.Keys)) || !sameKeys(again.Keys, first.Keys) {
			continue
		}
		limit := &plan.Limit{Span: top.Span, N: top.N, Tail: true}
		limit.Span.End = again.End
		stages = append(append(stages[:i+1:i+1], limit), stages[i+3:]...)
	}
	return stages
}

// unmatched reads a left join that marks the rows with a match, followed by
// the test of the mark, as the semi or anti join.
func unmatched(stages []plan.Stage) []plan.Stage {
	for i := 0; i+2 < len(stages); i++ {
		join, a := stages[i].(*plan.Join)
		filter, b := stages[i+1].(*plan.Filter)
		drop, c := stages[i+2].(*plan.Project)
		if !a || !b || !c || join.Kind != plan.JoinLeftOuter || !join.FirstMatch || drop.Mode != plan.Drop || len(drop.Cols) != 1 {
			continue
		}
		mark := drop.Cols[0].Name
		kind, ok := markTest(filter.Cond, mark)
		right, marked := unmark(join, mark)
		if !ok || !marked {
			continue
		}
		copied := *join
		copied.Kind, copied.Right, copied.FirstMatch = kind, right, false
		copied.Span.End = drop.End
		stages = append(append(stages[:i:i], &copied), stages[i+3:]...)
	}
	return stages
}

func markTest(cond plan.Expr, mark string) (plan.JoinKind, bool) {
	kind := plan.JoinLeftAnti
	if n, ok := cond.(*plan.Not); ok {
		cond, kind = n.X, plan.JoinLeftSemi
	}
	test, ok := cond.(*plan.IsNull)
	if !ok {
		return kind, false
	}
	f, ok := test.X.(*plan.Field)
	return kind, ok && f.Name == mark
}

// unmark removes from the right side of a join the steps that set the mark
// and keep the keys beside it.
func unmark(join *plan.Join, mark string) (*plan.Pipeline, bool) {
	stages := join.Right.Stages
	n := len(stages)
	if n < 2 {
		return nil, false
	}
	set, a := stages[n-2].(*plan.Extend)
	keep, b := stages[n-1].(*plan.Project)
	if !a || !b || len(set.Sets) != 1 || set.Sets[0].Name != mark || keep.Mode != plan.Keep || len(keep.Cols) != len(join.Keys)+1 {
		return nil, false
	}
	for i, col := range keep.Cols {
		if i < len(join.Keys) && col.Name != join.Keys[i].Right || i == len(join.Keys) && col.Name != mark {
			return nil, false
		}
	}
	copied := *join.Right
	copied.Stages = stages[:n-2]
	return &copied, true
}

// listLimits reads a list cut to its first values right after it is collected
// as the limit of the aggregate.
func listLimits(stages []plan.Stage) []plan.Stage {
	var out []plan.Stage
	var collected *plan.Aggregate
	for _, st := range stages {
		if extend, ok := st.(*plan.Extend); ok && collected != nil && cut(collected, extend) {
			collected.Span.End = extend.End
			continue
		}
		collected = nil
		if a, ok := st.(*plan.Aggregate); ok && a.Scope == plan.PerGroup {
			copied := *a
			copied.Aggs = append([]plan.Agg(nil), a.Aggs...)
			collected, st = &copied, &copied
		}
		out = append(out, st)
	}
	return out
}

// cut moves every assignment of e into a, and reports whether all could.
func cut(a *plan.Aggregate, e *plan.Extend) bool {
	limits := map[int]string{}
	for _, set := range e.Sets {
		slice, ok := set.Value.(*plan.Call)
		if !ok || slice.Fn != plan.FnArraySlice || len(slice.Args) != 3 {
			return false
		}
		f, ok := slice.Args[0].(*plan.Field)
		start, b := intValue(slice.Args[1])
		end, c := intValue(slice.Args[2])
		if !ok || !b || !c || f.Name != set.Name || start != 0 {
			return false
		}
		at := -1
		for i, agg := range a.Aggs {
			if agg.Name == set.Name && agg.Max == "" && (agg.Fn == plan.AggValues || agg.Fn == plan.AggList) {
				at = i
			}
		}
		if at < 0 {
			return false
		}
		limits[at] = strconv.Itoa(end + 1)
	}
	for at, max := range limits {
		a.Aggs[at].Max = max
	}
	return true
}

// helpers reads columns that only carry a value from one step to the next, and
// are gone after it, as that value: a copy the aggregates read in place of a
// field that is cut to a bucket first, a computed sort key that is removed, and
// the copies that let one eval read its input.
func helpers(stages []plan.Stage) []plan.Stage {
	for i := 0; i < len(stages); i++ {
		if out, ok := dropped(stages[i:]); ok {
			stages = append(stages[:i:i], out...)
		} else if out, ok := aggregated(stages[i:]); ok {
			stages = append(stages[:i:i], out...)
		}
	}
	return stages
}

// copies reads the assignments of a step that sets one helper.
func definition(st plan.Stage) (plan.Assign, bool) {
	e, ok := st.(*plan.Extend)
	if !ok || len(e.Sets) != 1 {
		return plan.Assign{}, false
	}
	return e.Sets[0], true
}

func substitute(values map[string]plan.Expr) func(plan.Expr) plan.Expr {
	return func(e plan.Expr) plan.Expr {
		if f, ok := e.(*plan.Field); ok && values[f.Name] != nil {
			return values[f.Name]
		}
		return e
	}
}

// dropped reads helpers, the steps that read them, and their removal: one
// step of any kind, or a row of filters.
func dropped(stages []plan.Stage) ([]plan.Stage, bool) {
	values := map[string]plan.Expr{}
	for n := 0; n+2 < len(stages); n++ {
		set, ok := definition(stages[n])
		if !ok {
			break
		}
		values[set.Name] = plan.Map(set.Value, substitute(values))
		if out, ok := removed(stages, n+1, values); ok {
			return out, true
		}
	}
	return nil, false
}

// removed reads what follows the first n stages, which define values.
func removed(stages []plan.Stage, n int, values map[string]plan.Expr) ([]plan.Stage, bool) {
	at := n + 1
	for at < len(stages) {
		if drop, ok := stages[at].(*plan.Project); ok && drop.Mode == plan.Drop {
			break
		}
		if _, ok := stages[at-1].(*plan.Filter); !ok {
			return nil, false
		}
		if _, ok := stages[at].(*plan.Filter); !ok {
			return nil, false
		}
		at++
	}
	if at >= len(stages) {
		return nil, false
	}
	drop := stages[at].(*plan.Project)
	if len(drop.Cols) != len(values) || len(values) != n {
		return nil, false
	}
	for _, col := range drop.Cols {
		if col.Glob || values[col.Name] == nil {
			return nil, false
		}
	}
	span := plan.Span{Start: stages[0].Pos().Start, End: drop.End}
	var out []plan.Stage
	for i := n; i < at; i++ {
		s := stages[i].Pos()
		if i == n {
			s.Start = span.Start
		}
		if i == at-1 {
			s.End = span.End
		}
		body, ok := inlined(stages[i], values, s)
		if !ok {
			return nil, false
		}
		out = append(out, body)
	}
	return append(out, stages[at+1:]...), true
}

// unflagged reads a test for the 1 that if() gives where a condition holds as
// that condition. Behind a negation the two differ where it has no value.
func unflagged(e plan.Expr) plan.Expr {
	each := func(items []plan.Expr) []plan.Expr {
		out := make([]plan.Expr, len(items))
		for i, item := range items {
			out[i] = unflagged(item)
		}
		return out
	}
	number := func(e plan.Expr, want int) bool { n, ok := intValue(e); return ok && n == want }
	switch x := e.(type) {
	case *plan.And:
		return &plan.And{Span: x.Span, Items: each(x.Items)}
	case *plan.Or:
		return plan.OrOf(each(x.Items)...)
	case *plan.Cmp:
		if c, ok := x.L.(*plan.Call); ok && x.Op == plan.Eq && c.Fn == plan.FnIf && len(c.Args) == 3 &&
			number(x.R, 1) && number(c.Args[1], 1) && number(c.Args[2], 0) {
			return c.Args[0]
		}
	}
	return e
}

// inlined puts the values of the helpers into the step that reads them, which
// then stands for all of the text of span.
func inlined(body plan.Stage, helpers map[string]plan.Expr, span plan.Span) (plan.Stage, bool) {
	switch x := body.(type) {
	case *plan.Sort:
		out := plan.MapStage(x, substitute(helpers)).(*plan.Sort)
		out.Span = span
		return out, true
	case *plan.Top:
		out := plan.MapStage(x, substitute(helpers)).(*plan.Top)
		out.Span = span
		return out, true
	case *plan.Filter:
		out := plan.MapStage(x, substitute(helpers)).(*plan.Filter)
		out.Cond = unflagged(out.Cond)
		out.Span = span
		return out, true
	case *plan.Extend:
		// Every read of a field an earlier assignment sets goes through a
		// helper, so all of them read the input.
		written := map[string]bool{}
		for _, set := range x.Sets {
			direct := false
			plan.Walk(set.Value, func(e plan.Expr) {
				f, ok := e.(*plan.Field)
				direct = direct || ok && written[f.Name]
			})
			if direct || helpers[set.Name] != nil {
				return nil, false
			}
			written[set.Name] = true
		}
		out := plan.MapStage(x, substitute(helpers)).(*plan.Extend)
		out.Sequential = false
		out.Span = span
		return out, true
	}
	return nil, false
}

// aggregated reads a copy of a field made before the field is cut to the
// bucket the rows are grouped by: the aggregates read the field as it came.
func aggregated(stages []plan.Stage) ([]plan.Stage, bool) {
	copied, ok := definition(stages[0])
	if !ok {
		return nil, false
	}
	var of string
	switch v := copied.Value.(type) {
	case *plan.Field:
		of = v.Name
	case *plan.EventTime:
		of = timeField
	default:
		return nil, false
	}
	cuts := map[string]plan.Expr{}
	var between []plan.Stage
	for i := 1; i < len(stages); i++ {
		a, ok := stages[i].(*plan.Aggregate)
		if !ok {
			e, extends := stages[i].(*plan.Extend)
			if !extends {
				return nil, false
			}
			for _, set := range e.Sets {
				// A step that reassigns the copied field after it was cut
				// cannot move behind the cut.
				if set.Name == copied.Name || mentions(set.Value, copied.Name) || len(cuts) > 0 && set.Name == of {
					return nil, false
				}
			}
			if set, one := definition(e); one && (set.Name == of || of == timeField && set.Name == plan.TimeName) {
				cuts[set.Name] = set.Value
			} else {
				between = append(between, e)
			}
			continue
		}
		if a.Scope != plan.PerGroup {
			return nil, false
		}
		out := plan.MapStage(a, substitute(map[string]plan.Expr{copied.Name: copied.Value})).(*plan.Aggregate)
		for j, key := range out.Keys {
			if key.Name == copied.Name {
				return nil, false
			}
			if cut := cuts[key.Name]; cut != nil && key.Value == nil {
				out.Keys[j].Value = cut
				delete(cuts, key.Name)
			}
		}
		if len(cuts) != 0 || plan.DumpStage(out) == plan.DumpStage(a) {
			return nil, false
		}
		out.Span.Start = stages[0].Pos().Start
		return append(append(between, out), stages[i+1:]...), true
	}
	return nil, false
}

func mentions(e plan.Expr, name string) bool {
	found := false
	plan.Walk(e, func(x plan.Expr) {
		f, ok := x.(*plan.Field)
		found = found || ok && f.Name == name
	})
	return found
}

// lookups reads iplocation before the steps that ask for where an address is,
// with its columns removed or aggregated away after them, as those steps
// asking the function.
func lookups(stages []plan.Stage) []plan.Stage {
	for i := len(stages) - 1; i >= 0; i-- {
		if out, ok := lookedUpBy(stages[i:]); ok {
			stages = append(stages[:i:i], out...)
		}
	}
	return stages
}

// geoPrefix is how the writer names the columns of a lookup of an address.
var geoPrefix = regexp.MustCompile(`_geo(_[0-9]+)?_$`)

func lookedUpBy(stages []plan.Stage) ([]plan.Stage, bool) {
	prefix, _, ok := located(stages[0])
	if !ok || !geoPrefix.MatchString(prefix) {
		return nil, false
	}
	values := map[string]plan.Expr{}
	for _, set := range stages[0].(*plan.Extend).Sets {
		values[set.Name] = set.Value
	}
	read := func(e plan.Expr) plan.Expr {
		if f, ok := e.(*plan.Field); ok && values[f.Name] != nil {
			return values[f.Name]
		}
		return wholePlace(e)
	}
	out := []plan.Stage{}
	start := stages[0].Pos().Start
	for i := 1; i < len(stages); i++ {
		if drop, ok := stages[i].(*plan.Project); ok && drop.Mode == plan.Drop {
			rest := make([]plan.Col, 0, len(drop.Cols))
			for _, col := range drop.Cols {
				if !col.Glob || col.Name != prefix+"*" {
					rest = append(rest, col)
				}
			}
			if len(rest) == len(drop.Cols) || len(out) == 0 {
				return nil, false
			}
			after := stages[i+1:]
			if len(rest) > 0 {
				copied := *drop
				copied.Cols = rest
				after = append([]plan.Stage{&copied}, after...)
			} else {
				stretch(out[len(out)-1], start, drop.End)
			}
			return append(out, after...), true
		}
		step := plan.MapStage(stages[i], read)
		if project, ok := stages[i].(*plan.Project); ok && project.Mode == plan.Keep {
			return append(append(out, step), stages[i+1:]...), true
		}
		if len(out) == 0 {
			stretch(step, start, step.Pos().End)
		}
		out = append(out, step)
		if a, ok := stages[i].(*plan.Aggregate); ok && a.Scope == plan.PerGroup {
			return append(out, stages[i+1:]...), true
		}
	}
	return nil, false
}

// stretch makes a step stand for the text of the commands it was read from.
func stretch(st plan.Stage, start, end int) {
	switch x := st.(type) {
	case *plan.Filter:
		x.Start, x.End = min(start, x.Start), max(end, x.End)
	case *plan.Extend:
		x.Start, x.End = min(start, x.Start), max(end, x.End)
	case *plan.Aggregate:
		x.Start, x.End = min(start, x.Start), max(end, x.End)
	case *plan.Sort:
		x.Start, x.End = min(start, x.Start), max(end, x.End)
	case *plan.Project:
		x.Start, x.End = min(start, x.Start), max(end, x.End)
	}
}

// wholePlace reads an object of everything iplocation tells about an address
// as what the function says of it.
func wholePlace(e plan.Expr) plan.Expr {
	c, ok := e.(*plan.Call)
	if !ok || c.Fn != plan.FnBag || len(c.Args) != 2*len(geoMembers) {
		return e
	}
	var place plan.Expr
	for i, m := range geoMembers {
		key, _ := stringLit(c.Args[2*i])
		x, ok := c.Args[2*i+1].(*plan.Index)
		if !ok || key != m.member {
			return e
		}
		at, field, read := geoRead(x)
		if !read || field != m.field || i > 0 && !sameExpr(at, place.(*plan.Call).Args[0]) {
			return e
		}
		place = x.X
	}
	return place
}

// placedSorts reads a key that says whether a field is there, before the field
// itself, as the place of the rows without it.
func placedSorts(stages []plan.Stage) []plan.Stage {
	for i, st := range stages {
		sorted, ok := st.(*plan.Sort)
		if !ok {
			continue
		}
		var keys []plan.SortKey
		for j := 0; j < len(sorted.Keys); j++ {
			k := sorted.Keys[j]
			if j+1 < len(sorted.Keys) && placeOf(k, sorted.Keys[j+1]) {
				k = sorted.Keys[j+1]
				k.Nulls = plan.NullsFirst
				j++
			}
			keys = append(keys, k)
		}
		if len(keys) < len(sorted.Keys) {
			copied := *sorted
			copied.Keys = keys
			stages[i] = &copied
		}
	}
	return stages
}

// placeOf reports whether the first key puts the rows without the field of the
// second before the others.
func placeOf(place, k plan.SortKey) bool {
	call, ok := place.Value.(*plan.Call)
	if !ok || call.Fn != plan.FnIf || len(call.Args) != 3 || place.Desc != k.Desc {
		return false
	}
	test, ok := call.Args[0].(*plan.IsNull)
	if !ok {
		return false
	}
	missing, a := intValue(call.Args[1])
	there, b := intValue(call.Args[2])
	if k.Desc {
		missing, there = there, missing
	}
	return a && b && missing == 0 && there == 1 && plan.DumpExpr(test.X) == plan.DumpExpr(k.Value)
}

// asAggregated reads the form the writer gives the any value of the rows that
// pass a test: the first value of if(test, x, null()).
func asAggregated(stages []plan.Stage) []plan.Stage {
	var out []plan.Stage
	for _, st := range stages {
		if x, ok := st.(*plan.Aggregate); ok {
			copied := *x
			copied.Aggs = append([]plan.Agg(nil), x.Aggs...)
			for i, a := range copied.Aggs {
				if a.Fn == plan.AggAny && a.Cond == nil && len(a.Args) == 1 {
					if c, ok := a.Args[0].(*plan.Call); ok && c.Fn == plan.FnIf && len(c.Args) == 3 && isNull(c.Args[2]) {
						copied.Aggs[i].Cond, copied.Aggs[i].Args = c.Args[0], []plan.Expr{c.Args[1]}
					}
				}
			}
			out = append(out, &copied)
			continue
		}
		out = append(out, st)
	}
	return out
}

func isNull(e plan.Expr) bool {
	l, ok := e.(*plan.Lit)
	return ok && l.Kind == plan.Null
}

// filledTests reads a negation of fields that an earlier step filled as the
// plain one: they have a value, so both forms say the same.
func filledTests(stages []plan.Stage) []plan.Stage {
	for i, st := range stages {
		x, ok := st.(*plan.Filter)
		if !ok {
			continue
		}
		filled := func(e plan.Expr) bool {
			n, ok := e.(*plan.Not)
			if !ok || !n.Strict {
				return false
			}
			reads := plan.Reads(n.X)
			return len(reads) > 0 && !slices.ContainsFunc(reads, func(name string) bool {
				return !filledBefore(stages[:i], name) || !plan.Present(stages, i, name)
			})
		}
		if has(x.Cond, filled) {
			copied := *x
			copied.Cond = plan.Map(x.Cond, func(e plan.Expr) plan.Expr {
				if filled(e) {
					return &plan.Not{Span: e.Pos(), X: e.(*plan.Not).X}
				}
				return e
			})
			stages[i] = &copied
		}
	}
	return stages
}
