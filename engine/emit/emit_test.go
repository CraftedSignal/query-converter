package emit

import (
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
)

// Ways taking the time range out of a query can fail, each pinned below:
//
//  1. A test that is not at the start is taken out (after an aggregation, a
//     row limit, or a step that sets the time of the event): the search's
//     time range applies before that step, so the result changes.
//  2. A test is taken out but its text is not carried (the reader gave it no
//     place in the source): it is lost.
//  3. The other tests of the same filter are lost, or the filter keeps the
//     time test as well and is then refused whole.
//  4. A filter that held only time tests stays behind as an empty step.
//  5. Two tests read from one expression (between) are carried twice.
//  6. The carried text holds other tests of the filter, because the reader's
//     place for the time test is wider than the test.
//  7. A time test on a join side or in a union branch is taken out of the
//     query: the range of the search is not the range of that side.
//  8. A step that is more than one stage is split.
//  9. A test that names a binding which stays text is taken out.
//  10. The plan that was passed in is changed: the driver still counts and
//     checks with it.
//  11. Taking it out twice gives something else than once.
//
// Ways a step that is not written can go missing without a word:
//
//  12. A join side holds a step of another language that only changes how
//     results are shown. The whole join is then carried with the reason
//     "display", so the result counts as complete although the join is gone.
//  13. A step that was read as several stages, one of them display-only
//     text, is carried whole with that reason.
//  14. A time range inside a join side is treated like one of the search.
//
// Ways a filter that a fixed shape can only write in part can fail:
//
//  15. Nothing of it is written, although the tests that can be written
//     would narrow the rows.
//  16. The tests that can be written are written and the step is no longer
//     carried: the test that cannot be written is gone without a word.
//  17. A later step that needs exactly the rows of the filter (a count) is
//     still written, and counts rows the source would have dropped.
//  18. A filter whose tests are joined by "or" is written in part: that
//     keeps fewer rows than the source, not more.
//  19. The note that says how much is translated is missing or doubled.
//
// Ways rows that are written in the query itself can go missing:
//
//  20. A language without words for them writes its data-source placeholder
//     in their place: the rows are gone without a word (at the start of the
//     query, in a join side, in a fixed shape).
//  21. The rows get a placeholder number, as if the user had a data source
//     to fill in for them.
//
// Ways a step that is carried can be listed wrongly:
//
//  22. A reader states a stage of a step apart from it, with the place of
//     that step in the text (the order that a limit reads, in front of an
//     expansion). The step is listed once for every stage, and a reader of
//     the result gets the step twice.
//  23. The one part says the reason of the stage that was stated for the
//     step, not the step's own.
//  24. Two steps without a place in the text are taken for one, and one of
//     them is gone without a word.

const timeQuery = `T | where Timestamp > ago(1d) and User == "a" | extend Day = 1 | where Timestamp between (ago(7d) .. now()) | summarize count() by User | where Timestamp < now()`

// at returns the place of the n-th occurrence (from 0) of part in timeQuery.
func at(t *testing.T, part string, n int) plan.Span {
	t.Helper()
	from := 0
	for ; ; n-- {
		i := strings.Index(timeQuery[from:], part)
		if i < 0 {
			t.Fatalf("%q is not in the test query", part)
		}
		if n == 0 {
			return plan.Span{Start: from + i, End: from + i + len(part)}
		}
		from += i + len(part)
	}
}

func ago(d string) plan.Expr {
	return &plan.Call{Fn: plan.FnAgo, Args: []plan.Expr{&plan.Lit{Kind: plan.Duration, Text: d}}}
}

func bound(span plan.Span, op plan.CmpOp, value plan.Expr) plan.Expr {
	return &plan.Cmp{Span: span, Op: op, L: &plan.EventTime{}, R: value}
}

func query(stages ...plan.Stage) *plan.Query {
	return &plan.Query{Lang: plan.KQL, Text: timeQuery, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: stages}}
}

func TestTimeRange(t *testing.T) {
	first := at(t, `Timestamp > ago(1d)`, 0)
	user := &plan.Cmp{Span: at(t, `User == "a"`, 0), Op: plan.Eq, L: plan.F("User"), R: plan.Str("a")}
	mixed := at(t, `where Timestamp > ago(1d) and User == "a"`, 0)
	between := at(t, `Timestamp between (ago(7d) .. now())`, 0)
	betweenStep := at(t, `where Timestamp between (ago(7d) .. now())`, 0)
	last := at(t, `Timestamp < now()`, 0)
	lastStep := at(t, `where Timestamp < now()`, 0)
	extend := &plan.Extend{Span: at(t, `extend Day = 1`, 0), Sets: []plan.Assign{{Name: "Day", Value: &plan.Lit{Kind: plan.Int, Text: "1"}}}}
	count := &plan.Aggregate{Span: at(t, `summarize count() by User`, 0), Keys: []plan.Key{{Name: "User"}}, Aggs: []plan.Agg{{Name: "count_", Fn: plan.AggCount}}}
	now := &plan.Call{Fn: plan.FnNow}

	cases := []struct {
		name string
		q    *plan.Query
		kept map[string]bool
		// want is the plan that is left; parts are the carried texts in order.
		want  string
		parts []string
	}{
		{"a test beside another, a range after a step that sets another field, a test after counting",
			query(
				&plan.Filter{Span: mixed, Cond: plan.AndOf(bound(first, plan.Gt, ago("1d")), user)},
				extend,
				&plan.Filter{Span: betweenStep, Cond: plan.AndOf(bound(between, plan.Ge, ago("7d")), bound(between, plan.Le, now))},
				count,
				&plan.Filter{Span: lastStep, Cond: bound(last, plan.Lt, now)},
			), nil,
			"source none\nfilter (eq $User \"a\")\nextend Day=1\naggregate by [User] [count_=count()]\nfilter (lt $@time now())\n",
			[]string{`Timestamp > ago(1d)`, `Timestamp between (ago(7d) .. now())`}},
		{"not after a step that sets the time of the event",
			query(
				&plan.Extend{Span: extend.Span, Sets: []plan.Assign{{Name: plan.TimeName, Value: plan.F("Other")}}},
				&plan.Filter{Span: lastStep, Cond: bound(last, plan.Lt, now)},
			), nil,
			"source none\nextend @time=$Other\nfilter (lt $@time now())\n", nil},
		{"not after a row limit",
			query(
				&plan.Limit{Span: extend.Span, N: "5"},
				&plan.Filter{Span: lastStep, Cond: bound(last, plan.Lt, now)},
			), nil,
			"source none\nlimit 5\nfilter (lt $@time now())\n", nil},
		{"not a test without a place in the text",
			query(&plan.Filter{Span: mixed, Cond: plan.AndOf(bound(plan.Span{}, plan.Gt, ago("1d")), user)}), nil,
			"source none\nfilter (and (gt $@time ago(span(1d))) (eq $User \"a\"))\n", nil},
		{"not a test whose place is the whole condition",
			query(&plan.Filter{Span: mixed, Cond: plan.AndOf(bound(at(t, `Timestamp > ago(1d) and User == "a"`, 0), plan.Gt, ago("1d")), user)}), nil,
			"source none\nfilter (and (gt $@time ago(span(1d))) (eq $User \"a\"))\n", nil},
		{"not one side of an or",
			query(&plan.Filter{Span: mixed, Cond: plan.OrOf(bound(first, plan.Gt, ago("1d")), user)}), nil,
			"source none\nfilter (or (gt $@time ago(span(1d))) (eq $User \"a\"))\n", nil},
		{"not out of a step of two stages",
			query(
				&plan.Filter{Span: mixed, Cond: bound(first, plan.Gt, ago("1d"))},
				&plan.Limit{Span: mixed, N: "5"},
			), nil,
			"source none\nfilter (gt $@time ago(span(1d)))\nlimit 5\n", nil},
		{"not a test that names a binding which stays text",
			query(&plan.Filter{Span: mixed, Cond: plan.AndOf(bound(first, plan.Gt, &plan.Call{Fn: plan.FnAgo, Args: []plan.Expr{plan.F("lookback")}}), user)}),
			map[string]bool{"lookback": true},
			"source none\nfilter (and (gt $@time ago($lookback)) (eq $User \"a\"))\n", nil},
		{"not on a join side",
			query(&plan.Join{Span: mixed, Kind: plan.JoinInner, Keys: []plan.JoinKey{{Left: "User", Right: "User"}},
				Right: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: []plan.Stage{&plan.Filter{Span: lastStep, Cond: bound(last, plan.Lt, now)}}}}), nil,
			"source none\njoin inner on [User=User] {source none | filter (lt $@time now())}\n", nil},
	}
	for _, c := range cases {
		before := plan.Dump(c.q)
		got, parts := timeRange(c.q, c.kept)
		if dump := plan.Dump(got); dump != "kql\n"+c.want {
			t.Errorf("%s: plan left\n got\n%s want\nkql\n%s", c.name, dump, c.want)
		}
		var texts []string
		for _, part := range parts {
			texts = append(texts, part.Text)
			if part.Reason != plan.TimeRange || part.Lang != plan.KQL || part.Span.Empty() || timeQuery[part.Span.Start:part.Span.End] != part.Text {
				t.Errorf("%s: carried part %+v is not a time range of the source at its place", c.name, part)
			}
		}
		if strings.Join(texts, " | ") != strings.Join(c.parts, " | ") {
			t.Errorf("%s: carried %q, want %q", c.name, texts, c.parts)
		}
		if after := plan.Dump(c.q); after != before {
			t.Errorf("%s: the plan passed in was changed\n before\n%s after\n%s", c.name, before, after)
		}
		again, more := timeRange(got, c.kept)
		if plan.Dump(again) != plan.Dump(got) || len(more) != 0 {
			t.Errorf("%s: taking the time range out a second time changes the plan or carries %d more parts", c.name, len(more))
		}
	}
	// A filter that held only time tests is gone, with its step.
	got, parts := timeRange(query(&plan.Filter{Span: lastStep, Cond: bound(last, plan.Lt, now)}), nil)
	if len(got.Root.Stages) != 0 || len(parts) != 1 {
		t.Errorf("a filter of time tests alone: %d stages left and %d parts, want 0 and 1", len(got.Root.Stages), len(parts))
	}
}

// testPipe is a pipeline language that can write a filter and a join.
var testPipe = Dialect{
	Lang:        "test",
	Source:      func(*plan.Source, *plan.Filter, *Writer) (string, bool, *Cannot) { return "rows", false, nil },
	Placeholder: func(int, int) string { return "rows" },
	Step: func(group []plan.Stage, w *Writer) (string, *Cannot) {
		if len(group) != 1 {
			return "", No(plan.NotMapped, "step")
		}
		switch x := group[0].(type) {
		case *plan.Filter:
			return "filter", nil
		case *plan.Join:
			right, no := w.Sub(x.Right)
			if no != nil {
				return "", no
			}
			return "join(" + right + ")", nil
		}
		return "", No(plan.NotMapped, "step")
	},
}

// testShape is a fixed-shape language that takes every step it is offered.
var testShape = Shape{
	Lang:   "test",
	Accept: func([]plan.Stage, [][]plan.Stage) *Cannot { return nil },
	Render: func(_ *plan.Query, taken [][]plan.Stage, _ []plan.Carried, _ *Writer) (string, int, *Cannot) {
		return strings.Repeat("step ", len(taken)), 0, nil
	},
}

func TestUnwrittenStepIsNeverOnlyDisplay(t *testing.T) {
	const text = `rows | join k [rows | fieldformat x=1] | where a=1 fieldformat y=2`
	place := func(part string) plan.Span {
		i := strings.Index(text, part)
		return plan.Span{Start: i, End: i + len(part)}
	}
	display := func(part string) *plan.Opaque {
		return &plan.Opaque{Span: place(part), Lang: plan.SPL, Text: part, Reason: plan.Display, What: "fieldformat"}
	}
	side := func(stages ...plan.Stage) *plan.Join {
		return &plan.Join{Span: place(`join k [rows | fieldformat x=1]`), Kind: plan.JoinInner, Keys: []plan.JoinKey{{Left: "k", Right: "k"}},
			Right: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: stages}}
	}
	q := func(stages ...plan.Stage) *plan.Query {
		return &plan.Query{Lang: plan.SPL, Text: text, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: stages}}
	}
	lossy := func(res plan.Result, part string) bool {
		for _, c := range res.Carried {
			if c.Reason.Lossy() && strings.Contains(c.Text, part) {
				return true
			}
		}
		return false
	}
	kept := func(res plan.Result, part string) bool {
		for _, c := range res.Carried {
			if strings.Contains(c.Text, part) {
				return true
			}
		}
		return false
	}

	// 12: the join is written; the display step is carried beside it.
	res := WritePipe(testPipe, q(side(display(`fieldformat x=1`))))
	if !strings.Contains(res.Text, "join(rows)") || res.Lossy() || !kept(res, `fieldformat x=1`) {
		t.Errorf("a display step in a join side: text %q, lossy %v, carried %+v; want the join written and the display step carried", res.Text, res.Lossy(), res.Carried)
	}
	// 14: a time range in a join side is not the search's: the join is lost.
	inner := &plan.Opaque{Span: place(`fieldformat x=1`), Lang: plan.KQL, Text: "Timestamp > ago(1d)", Reason: plan.TimeRange, Carrier: true}
	res = WritePipe(testPipe, q(side(inner)))
	if strings.Contains(res.Text, "join(") || !res.Lossy() {
		t.Errorf("a time range in a join side: text %q, lossy %v; want the join carried as lost", res.Text, res.Lossy())
	}
	// 13: a step of two stages, one of them display-only text.
	mixed := place(`where a=1 fieldformat y=2`)
	two := []plan.Stage{
		&plan.Filter{Span: mixed, Cond: &plan.Cmp{Op: plan.Eq, L: plan.F("a"), R: plan.Str("1")}},
		&plan.Opaque{Span: mixed, Lang: plan.SPL, Text: `where a=1 fieldformat y=2`, Reason: plan.Display, What: "fieldformat"},
	}
	if res = WritePipe(testPipe, q(two...)); !lossy(res, `where a=1`) {
		t.Errorf("pipeline: a step of a filter and display text is carried as %+v; want a lost part", res.Carried)
	}
	if res = WriteShape(testShape, q(two...)); !lossy(res, `where a=1`) {
		t.Errorf("shape: a step of a filter and display text is carried as %+v; want a lost part", res.Carried)
	}
}

func TestStepIsCarriedOnce(t *testing.T) {
	const text = `rows | expand m | head 2`
	place := func(part string) plan.Span {
		i := strings.Index(text, part)
		return plan.Span{Start: i, End: i + len(part)}
	}
	// A shape with words for a filter alone.
	shape := Shape{
		Lang: "test",
		Accept: func(group []plan.Stage, _ [][]plan.Stage) *Cannot {
			switch group[0].(type) {
			case *plan.Filter:
				return nil
			case *plan.Sort:
				return No(plan.NoEquivalent, "sort")
			case *plan.Limit:
				return No(plan.NoEquivalent, "limit")
			}
			return No(plan.NoEquivalent, "step")
		},
		Render: testShape.Render,
	}
	q := func(stages ...plan.Stage) *plan.Query {
		return &plan.Query{Lang: plan.SPL, Text: text, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: stages}}
	}
	parts := func(res plan.Result) string {
		var out []string
		for _, c := range res.Carried {
			out = append(out, c.What+": "+c.Text)
		}
		return strings.Join(out, "; ")
	}
	newest := func(span plan.Span) plan.Stage {
		return &plan.Sort{Span: span, Keys: []plan.SortKey{{Value: &plan.EventTime{}, Desc: true}}}
	}
	// 22, 23: the order that head reads, stated in front of the expansion.
	head := place(`head 2`)
	res := WriteShape(shape, q(newest(head), &plan.Expand{Span: place(`expand m`), Field: "m"}, &plan.Limit{Span: head, N: "2"}))
	if got, want := parts(res), "step: expand m; limit: head 2"; got != want {
		t.Errorf("a step with a stage stated apart from it is carried as %q, want %q", got, want)
	}
	// 24: two steps that have no place in the text are two steps.
	res = WriteShape(shape, q(newest(plan.Span{}), &plan.Expand{Field: "m"}, &plan.Limit{N: "2"}))
	if n := len(res.Carried); n != 3 {
		t.Errorf("three steps without a place are carried as %d parts (%s), want 3", n, parts(res))
	}
}

// pickyShape writes filters and counts; it has no words for a function call.
// Like FQL it keeps carried parts out of its text.
var pickyShape = Shape{
	Lang:   plan.FQL,
	Accept: func([]plan.Stage, [][]plan.Stage) *Cannot { return nil },
	Render: func(_ *plan.Query, taken [][]plan.Stage, _ []plan.Carried, _ *Writer) (string, int, *Cannot) {
		var parts []string
		for i, group := range taken {
			switch x := group[0].(type) {
			case *plan.Filter:
				call := false
				plan.Walk(x.Cond, func(n plan.Expr) {
					if _, ok := n.(*plan.Call); ok {
						call = true
					}
				})
				if call {
					return "", i, No(plan.NoEquivalent, "fn")
				}
				parts = append(parts, "filter "+plan.DumpExpr(x.Cond))
			case *plan.Aggregate:
				parts = append(parts, "count")
			default:
				return "", i, No(plan.NotMapped, "step")
			}
		}
		return strings.Join(parts, " | "), 0, nil
	},
}

func TestShapeWritesTheTestsItCan(t *testing.T) {
	const text = `rows | where a=1 f(x)=2 b=3 | stats count | where c=4`
	place := func(part string) plan.Span {
		i := strings.Index(text, part)
		return plan.Span{Start: i, End: i + len(part)}
	}
	is := func(field, value string) plan.Expr {
		return &plan.Cmp{Op: plan.Eq, L: plan.F(field), R: plan.Str(value)}
	}
	fn := func(field, value string) plan.Expr {
		return &plan.Cmp{Op: plan.Eq, L: &plan.Call{Native: "f", Lang: plan.SPL, Args: []plan.Expr{plan.F(field)}}, R: plan.Str(value)}
	}
	first := place(`where a=1 f(x)=2 b=3`)
	count := &plan.Aggregate{Span: place(`stats count`), Aggs: []plan.Agg{{Name: "count", Fn: plan.AggCount}}}
	last := &plan.Filter{Span: place(`where c=4`), Cond: is("c", "4")}
	q := func(stages ...plan.Stage) *plan.Query {
		return &plan.Query{Lang: plan.SPL, Text: text, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: stages}}
	}
	cases := []struct {
		name   string
		stages []plan.Stage
		want   string // the text
		lost   []string
		notes  int
	}{
		{"one test of three has no words",
			[]plan.Stage{&plan.Filter{Span: first, Cond: plan.AndOf(is("a", "1"), fn("x", "2"), is("b", "3"))}},
			`filter (and (eq $a "1") (eq $b "3"))`, []string{`where a=1 f(x)=2 b=3`}, 1},
		{"a count after it is not written, a filter after it is",
			[]plan.Stage{&plan.Filter{Span: first, Cond: plan.AndOf(is("a", "1"), fn("x", "2"))}, count, last},
			`filter (eq $a "1")`, []string{`where a=1 f(x)=2 b=3`, `stats count`, `where c=4`}, 1},
		{"a second filter right after it is written",
			[]plan.Stage{&plan.Filter{Span: first, Cond: plan.AndOf(is("a", "1"), fn("x", "2"))}, last},
			`filter (eq $a "1") | filter (eq $c "4")`, []string{`where a=1 f(x)=2 b=3`}, 1},
		{"no test has words",
			[]plan.Stage{&plan.Filter{Span: first, Cond: plan.AndOf(fn("x", "2"), fn("y", "3"))}},
			``, []string{`where a=1 f(x)=2 b=3`}, 0},
		{"tests joined by or",
			[]plan.Stage{&plan.Filter{Span: first, Cond: plan.OrOf(is("a", "1"), fn("x", "2"))}},
			``, []string{`where a=1 f(x)=2 b=3`}, 0},
	}
	for _, c := range cases {
		res := WriteShape(pickyShape, q(c.stages...))
		if res.Text != c.want {
			t.Errorf("%s: text %q, want %q", c.name, res.Text, c.want)
		}
		var lost []string
		for _, part := range res.Carried {
			if part.Reason.Lossy() {
				lost = append(lost, part.Text)
			}
		}
		if strings.Join(lost, " ; ") != strings.Join(c.lost, " ; ") {
			t.Errorf("%s: lost parts %q, want %q", c.name, lost, c.lost)
		}
		notes := 0
		for _, note := range res.Notes {
			if note.Code == "missing-condition" {
				notes++
			}
		}
		if notes != c.notes {
			t.Errorf("%s: %d missing-condition notes, want %d (%+v)", c.name, notes, c.notes, res.Notes)
		}
	}
}

// rowsPipe is testPipe for a language that can write rows.
var rowsPipe = Dialect{
	Lang: "test",
	Rows: true,
	Source: func(s *plan.Source, _ *plan.Filter, w *Writer) (string, bool, *Cannot) {
		if s.Kind == plan.SourceRows {
			return "table", false, nil
		}
		return w.Placeholders(s)[0], false, nil
	},
	Placeholder: func(n, total int) string {
		if total == 1 {
			return "rows"
		}
		return "rows" + string(rune('0'+n))
	},
	Step: testPipe.Step,
}

func TestRowsInTheQuery(t *testing.T) {
	const text = `datatable(a:long)[1, 2] | where a == 1 | join (datatable(a:long)[1]) on a`
	place := func(part string, n int) plan.Span {
		i := -1
		for ; n >= 0; n-- {
			i += 1 + strings.Index(text[i+1:], part)
		}
		return plan.Span{Start: i, End: i + len(part)}
	}
	one := &plan.Lit{Kind: plan.Int, Text: "1"}
	table := func(span plan.Span) *plan.Source {
		return &plan.Source{Span: span, Kind: plan.SourceRows, Names: []string{"a"}, Rows: [][]plan.Expr{{one}}}
	}
	filter := &plan.Filter{Span: place("where a == 1", 0), Cond: &plan.Cmp{Op: plan.Eq, L: plan.F("a"), R: one}}
	join := &plan.Join{Span: place("join (datatable(a:long)[1]) on a", 0), Kind: plan.JoinInner, Keys: []plan.JoinKey{{Left: "a", Right: "a"}},
		Right: &plan.Pipeline{Source: table(place("datatable(a:long)[1]", 1))}}
	first := place("datatable(a:long)[1, 2]", 0)
	lost := func(res plan.Result, part string) bool {
		for _, c := range res.Carried {
			if c.Reason.Lossy() && strings.Contains(c.Text, part) {
				return true
			}
		}
		return false
	}

	// 20, at the start: carried as lost, never just a placeholder.
	atStart := &plan.Query{Lang: plan.KQL, Text: text, Root: &plan.Pipeline{Source: table(first), Stages: []plan.Stage{filter}}}
	if res := WritePipe(testPipe, atStart); !lost(res, "datatable(a:long)[1, 2]") {
		t.Errorf("pipeline, rows at the start: text %q, carried %+v; want the rows carried as lost", res.Text, res.Carried)
	}
	if res := WriteShape(testShape, atStart); !lost(res, "datatable(a:long)[1, 2]") {
		t.Errorf("shape, rows at the start: text %q, carried %+v; want the rows carried as lost", res.Text, res.Carried)
	}
	// 20, in a join side: the join is lost with them.
	inJoin := &plan.Query{Lang: plan.KQL, Text: text, Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNone}, Stages: []plan.Stage{join}}}
	if res := WritePipe(testPipe, inJoin); strings.Contains(res.Text, "join(") || !lost(res, "datatable(a:long)[1]") {
		t.Errorf("pipeline, rows in a join side: text %q, carried %+v; want the join carried as lost", res.Text, res.Carried)
	}
	// A language that has words for them writes them, and nothing is lost.
	res := WritePipe(rowsPipe, atStart)
	if !strings.Contains(res.Text, "table") || res.Lossy() {
		t.Errorf("a language with rows: text %q, lossy %v; want the rows written", res.Text, res.Lossy())
	}
	res = WritePipe(rowsPipe, inJoin)
	if !strings.Contains(res.Text, "join(table)") || !strings.HasPrefix(res.Text, "rows\n") {
		t.Errorf("a join with rows: text %q; want the rows written beside the placeholder", res.Text)
	}
	// 21: rows at the start and one named data source in a join side: that
	// one is the only placeholder, so it has no number.
	named := &plan.Source{Span: place("datatable(a:long)[1]", 1), Kind: plan.SourceNamed, Names: []string{"T"},
		Origin: &plan.Opaque{Span: place("datatable(a:long)[1]", 1), Lang: plan.KQL, Text: "T", Reason: plan.DataSource}}
	withTable := &plan.Query{Lang: plan.KQL, Text: text, Root: &plan.Pipeline{Source: table(first), Stages: []plan.Stage{
		&plan.Join{Span: join.Span, Kind: plan.JoinInner, Keys: join.Keys, Right: &plan.Pipeline{Source: named}}}}}
	res = WritePipe(rowsPipe, withTable)
	if !strings.HasPrefix(res.Text, "table\n") || !strings.Contains(res.Text, "join(rows)") {
		t.Errorf("rows and one data source: text %q; want the rows written and the one placeholder without a number", res.Text)
	}
}
