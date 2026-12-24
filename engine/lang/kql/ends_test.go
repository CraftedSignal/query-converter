package kql_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// Where Kusto keeps the order of rows (learn.microsoft.com/kusto/query/
// serialize-operator): the output of join, mv-expand, summarize and the other
// operators listed there is nonserialized, all others preserve the property;
// no page states an order between the inputs of a union. take: "There is no
// guarantee which records are returned, unless the source data is sorted";
// take_any(): "Arbitrarily chooses one record for each group".
func TestKustoEndsAnOrder(t *testing.T) {
	const (
		rightAny    = `(U | project TimeGenerated, k, v | sort by TimeGenerated desc | summarize take_any(*) by k)`
		rightNewest = `(U | project TimeGenerated, k, v | summarize arg_max(TimeGenerated, *) by k)`
		joinCount   = `index=a | join k [search index=z | fields k v] | stats count by k`
		numbered    = `T | sort by c asc nulls last | where isnotempty(b) | extend _row1 = row_number() | summarize arg_min(_row1, *) by b | sort by _row1 asc | project-away _row1 | take 2`
	)
	for _, c := range []struct {
		source, text, want string
	}{
		{`index=a | sort 0 c | mvexpand m | head 2`, `T | sort by c asc nulls last | mv-expand m | take 2`, translate.Differs},
		{`index=a | sort 0 c | join k [search index=z | fields k v] | head 2`, `T | sort by c asc nulls last | join kind=inner ` + rightAny + ` on k | take 2`, translate.Differs},
		{joinCount, `T | join kind=inner ` + rightAny + ` on k | where isnotempty(k) | summarize count = count() by k`, translate.Differs},
		{joinCount, `T | join kind=inner ` + rightNewest + ` on k | where isnotempty(k) | summarize count = count() by k`, translate.Same},
		{`index=a | join max=0 k [search index=z | fields k v] | stats count by k`, `T | join kind=inner (U | project k, v) on k | where isnotempty(k) | summarize count = count() by k`, translate.Same},
		{`index=a | sort 0 c | dedup b | head 2`, `T | sort by c asc nulls last | where isnotempty(b) | summarize take_any(*) by b | take 2`, translate.Differs},
		{`index=a | sort 0 c | dedup b | head 2`, numbered, translate.Same},
		{`index=a | sort 0 c | append [search index=z] | head 2`, `T | sort by c asc nulls last | union (U) | take 2`, translate.Differs},
	} {
		got, difference := translate.Agree(plan.SPL, c.source, plan.KQL, c.text)
		if got != c.want {
			t.Errorf("%s\n%s\n= %q, want %q\n%s", c.source, c.text, got, c.want, difference)
		}
	}
	// The other direction: a text that takes the first rows of a sort is one of
	// the answers of a source that takes any.
	for _, c := range [][2]string{
		{`T | sort by c asc nulls last | mv-expand m | take 2`, `index=a | sort 0 c | mvexpand m | head 2`},
		{`T | sort by c asc nulls last | summarize take_any(*) by b | take 2`, `index=a | sort 0 c | dedup b | head 2`},
	} {
		if got, difference := translate.Agree(plan.KQL, c[0], plan.SPL, c[1]); got != translate.Same {
			t.Errorf("%s\n%s\n= %q, want same\n%s", c[0], c[1], got, difference)
		}
	}
}

// The writer keeps an order the source keeps: the rows are numbered before an
// operator that ends it and set in that order behind it. A head there takes the
// first rows.
func TestOrderKeptThroughOperators(t *testing.T) {
	for _, c := range []struct {
		lang, query string
		want        []string
	}{
		{plan.SPL, `index=a | sort 0 c | mvexpand m | head 2`, []string{"| sort by c asc", "| extend _ord1 = row_number()", "| mv-expand with_itemindex=_item1 m", "| sort by _ord1 asc, _item1 asc", "| project-away _ord1, _item1", "| take 2"}},
		{plan.SPL, `index=a | sort 0 c | join k [search index=z | fields k v] | head 2`, []string{"| extend _ord1 = row_number()", "| join kind=inner (", "summarize arg_max(TimeGenerated, *) by k", "| sort by _ord1 asc", "| project-away _ord1", "| take 2"}},
		{plan.SPL, `index=a | sort 0 c | join k [search index=z | fields k v] | dedup k`, []string{"| sort by _ord1 asc", "| project-away _ord1", "arg_min(_row2, *) by k"}},
		{plan.SPL, `index=a | join k [search index=z | fields k v] | stats count by k`, []string{"summarize arg_max(TimeGenerated, *) by k", "| summarize count = count() by k"}},
		{plan.SPL, `index=a | sort 0 c | append [search index=z] | head 2`, []string{"| extend _side1 = 0, _ord1 = row_number()", "| union (", "_side1 = 1", "| sort by _side1 asc, _ord1 asc", "| project-away _side1, _ord1", "| take 2"}},
		{plan.SPL, `index=a | sort 0 c | append [search index=z | sort 0 d] | head 2`, []string{"| union (", "| sort by d asc", "_side1 = 1, _ord1 = row_number()", "| sort by _side1 asc, _ord1 asc"}},
		{plan.SPL, `index=a | append [search index=z] | head 2`, []string{"| extend _side1 = 0", "_side1 = 1", "| sort by _side1 asc", "| project-away _side1", "| take 2"}},
		{plan.SPL, `index=a | append [search index=z | sort 0 d] | head 2`, []string{"| extend _side1 = 0", "| sort by d asc", "| sort by _side1 asc, _ord1 asc", "| take 2"}},
		{plan.SPL, `index=a | sort 0 c | dedup 2 u keepempty=true | dedup b`, []string{"| sort by c asc", "arg_min(_row1, *) by b"}},
		{plan.SPL, `index=a | sort 0 c | dedup b | streamstats count | dedup u`, []string{"arg_min(_row1, *) by b", "row_number()", "arg_min(_row2, *) by u"}},
		{plan.SPL, `index=a | sort 0 c | join k [search index=z | fields k v] | streamstats count`, []string{"| project-away _ord1", "| serialize", "| extend count = row_number()"}},
	} {
		out := translate.Translate(c.lang, plan.KQL, c.query, nil)
		if out.SelfCheck != "" || out.Agreement == translate.Differs {
			t.Errorf("%s: self-check %q, agreement %q %s\n%s", c.query, out.SelfCheck, out.Agreement, out.Difference, out.Text)
		}
		wantInOrder(t, c.query, out.Text, c.want)
		if strings.Contains(c.query, "head") && strings.Contains(out.Text, "take_any") {
			t.Errorf("%s: any row\n%s", c.query, out.Text)
		}
	}
}

// Kusto's join returns "All columns from both tables, including the matching
// keys": the key of the right side is there again as k1 (learn.microsoft.com/
// kusto/query/join-operator), where the query reads it.
func TestJoinKeyCopy(t *testing.T) {
	const source = `T | join kind=leftouter (U | project k, v) on k | where isempty(k1)`
	out := translate.Translate(plan.KQL, plan.SPL, source, nil)
	if !strings.Contains(out.Text, "| eval k1=k") || out.Agreement != translate.Same {
		t.Errorf("%q %s\n%s", out.Agreement, out.Difference, out.Text)
	}
	const spl = `index=a | join type=left max=0 k [search index=b | table k v] | where isnull(k1) OR k1=""`
	if got, d := translate.Agree(plan.KQL, source, plan.SPL, spl); got != translate.Differs {
		t.Errorf("without the copy: %q %s", got, d)
	}
	with := strings.Replace(spl, "table k v]", "table k v | eval k1=k]", 1)
	if got, d := translate.Agree(plan.KQL, source, plan.SPL, with); got != translate.Same {
		t.Errorf("with the copy: %q %s", got, d)
	}
	for _, q := range []string{
		`T | join kind=leftouter (U | project k, v) on k | where isempty(v)`,
		`T | join kind=leftanti (U | project k, v) on k | where isempty(k1)`,
		`T | join kind=leftsemi (U | project k, v) on k | where isempty(k1)`,
	} {
		if dump := plan.Dump(translate.Read(plan.KQL, q)); strings.Contains(dump, "k1=") {
			t.Errorf("%s\n%s", q, dump)
		}
	}
	// The first join's k1 stays the column k1: a second join on k does not
	// write over it.
	const twice = `T | join kind=leftouter (U | project k, v) on k | join kind=leftouter (V | project k, w) on k | where isempty(k1)`
	if dump := plan.Dump(translate.Read(plan.KQL, twice)); strings.Count(dump, "k1=") != 1 {
		t.Errorf("%s\n%s", twice, dump)
	}
	// A left column keeps its name, and the page does not say which name the
	// copy takes where a column <key>1 is there already ("All columns from
	// both tables, including the matching keys"): no copy is stated over a
	// column the query made, on either side, and a note says so.
	const clash = `join kind=leftouter (B | project k, b) on k | join kind=leftouter (C | project k, c) on k`
	for _, c := range []struct {
		query  string
		copies []string // the copies in the plan, as the dump writes them
		notes  []string // the text of the join of each note
	}{
		{`T | project k, x | join kind=inner (U | project k, x | extend k1 = x) on k | project k, k1`,
			[]string{"extend k1=$x}"}, []string{`join kind=inner (U | project k, x | extend k1 = x) on k`}},
		{`A | ` + clash + ` | where isempty(k1)`,
			[]string{"project keep [k, b] | extend k1=$k}"}, []string{`join kind=leftouter (C | project k, c) on k`}},
		{`T | extend k1 = a | join kind=inner (U | project k, v) on k | project k, k1`,
			[]string{"extend k1=$a"}, []string{`join kind=inner (U | project k, v) on k`}},
		{`A | join kind=leftouter (B | project k, b) on k | where isempty(k1)`,
			[]string{"project keep [k, b] | extend k1=$k}"}, nil},
		{`A | ` + clash, nil, nil},
		{`A | join kind=inner (B | project k) on k | join kind=inner (C | project m) on m | project k1, m1`,
			[]string{"project keep [k] | extend k1=$k}", "project keep [m] | extend m1=$m}"}, nil},
		// A key is a column of both sides: its name is never that of a copy.
		{`T | join kind=inner (U) on k, k1 | project k, k1, v`, nil, nil},
		{`T | join kind=inner (U) on k, k1 | where k1 == "x"`, nil, nil},
		// The columns of rows written in the query are made by it.
		{`datatable(k:string, k1:string)["a","b"] | join kind=inner (U | project k, v) on k | project k, k1`,
			nil, []string{`join kind=inner (U | project k, v) on k`}},
		{`print k="a", k1="b" | join kind=inner (U | project k, v) on k | project k, k1`,
			nil, []string{`join kind=inner (U | project k, v) on k`}},
		// A name read on the left before the join is a column there, until a
		// step drops it.
		{`T | where k1 == "x" | join kind=inner (U | project k, v) on k | project k, k1`,
			nil, []string{`join kind=inner (U | project k, v) on k`}},
		{`T | where k1 == "x" | project k | join kind=inner (U | project k, v) on k | project k, k1`,
			[]string{"project keep [k, v] | extend k1=$k}"}, nil},
		// A string is not a name; a name in brackets is one.
		{`T | join kind=inner (U | project k, v) on k | where msg == "k1"`, nil, nil},
		{`T | join kind=inner (U | project k, v) on k | where msg in (dynamic(["k1"]))`, nil, nil},
		{`T | join kind=inner (U | project k, v) on k | where ["k1"] == "a"`,
			[]string{"project keep [k, v] | extend k1=$k}"}, nil},
		// The right key of an earlier join is a column there.
		{`T | join kind=inner (W) on $left.a == $right.k1 | join kind=inner (U | project k, v) on k | project k, k1`,
			nil, []string{`join kind=inner (U | project k, v) on k`}},
		// What this join's right side reads is a column of it.
		{`T | join kind=inner (U | where k1 == "z") on k | project k, k1`,
			nil, []string{`join kind=inner (U | where k1 == "z") on k`}},
		// The columns of a source the reader keeps as text are made by it.
		{`range k1 from 1 to 3 step 1 | extend k = "a" | join kind=inner (U | project k, v) on k | project k, k1`,
			nil, []string{`join kind=inner (U | project k, v) on k`}},
		{`print k1 = now(), k="a" | join kind=inner (U | project k, v) on k | project k, k1`,
			nil, []string{`join kind=inner (U | project k, v) on k`}},
		{`T | join kind=inner (range k1 from 1 to 3 step 1 | extend k = "a") on k | project k, k1`,
			nil, []string{`join kind=inner (range k1 from 1 to 3 step 1 | extend k = "a") on k`}},
	} {
		q := translate.Read(plan.KQL, c.query)
		dump := plan.Dump(q)
		made := strings.Count(dump, "k1=$") + strings.Count(dump, "m1=$") // columns set, not the keys of a join
		if made != len(c.copies) {
			t.Errorf("%s: %d columns k1, m1, want %d\n%s", c.query, made, len(c.copies), dump)
		}
		for _, want := range c.copies {
			if !strings.Contains(dump, want) {
				t.Errorf("%s: want %q\n%s", c.query, want, dump)
			}
		}
		var notes []string
		for _, note := range q.Notes {
			if note.Code == "assumed-definition" && strings.Contains(note.Message, "not documented") {
				// The column may be one the query only reads.
				if strings.Contains(note.Message, "the query made") {
					t.Errorf("%s: %s", c.query, note.Message)
				}
				notes = append(notes, c.query[note.Span.Start:note.Span.End])
			}
		}
		if !slices.Equal(notes, c.notes) {
			t.Errorf("%s: notes at %q, want %q", c.query, notes, c.notes)
		}
	}
	const copied = `index=a | join type=left max=0 k [search index=b | table k v | eval k1=k] | where isnull(k1)`
	back := translate.Translate(plan.SPL, plan.KQL, copied, nil)
	if strings.Contains(back.Text, "extend k1") || back.Agreement != translate.Same {
		t.Errorf("%q %s\n%s", back.Agreement, back.Difference, back.Text)
	}
}

// A step behind that takes rows by their place reads the order, whatever sorts
// or groups behind it: Splunk's head is "the first N number of specified
// results in search order", and of Kusto's take "There is no guarantee which
// records are returned, unless the source data is sorted".
func TestOrderTakenBeforeItEnds(t *testing.T) {
	const join, items = `index=a | sort 0 c | join k [search index=z | fields k v]`, `index=a | sort 0 c | mvexpand m`
	joined := []string{"| extend _ord1 = row_number()", "| join ", "| sort by _ord1 asc", "| project-away _ord1"}
	expanded := []string{"| extend _ord1 = row_number()", "| mv-expand with_itemindex=_item1 m", "| sort by _ord1 asc, _item1 asc", "| project-away _ord1, _item1"}
	appended := []string{"| extend _side1 = 0, _ord1 = row_number()", "_side1 = 1", "| sort by _side1 asc, _ord1 asc", "| project-away _side1, _ord1"}
	for _, c := range []struct {
		query       string
		block, then []string
	}{
		{join + ` | head 2 | sort 0 v`, joined, []string{"| take 2", "| sort by v asc"}},
		{join + ` | head 5 | stats count by v`, joined, []string{"| take 5", "summarize count = count() by v"}},
		{items + ` | head 2 | stats count by m`, expanded, []string{"| take 2", "summarize count = count() by m"}},
		{items + ` | streamstats count | stats sum(count) by m`, expanded, []string{"row_number()", "summarize"}},
		{join + ` | streamstats count | sort 0 - count | head 1`, joined, []string{"row_number()", "count desc"}},
		{`index=a | sort 0 c | append [search index=z] | head 3 | stats count by v`, appended, []string{"| take 3", "summarize count = count() by v"}},
		{`index=a | sort 0 c | append [search index=z] | head 2 | sort 0 v`, appended, []string{"| take 2", "| sort by v asc"}},
		// The step that would read the order is not written: the result still
		// reads back as itself.
		{items + ` | eventstats first(v) as f by u | sort 0 v`, expanded, []string{"NOT TRANSLATED (spl, not-mapped, fn:first)", "| sort by v asc"}},
	} {
		out := translate.Translate(plan.SPL, plan.KQL, c.query, nil)
		if out.SelfCheck != "" || out.Agreement == translate.Differs {
			t.Errorf("%s: self-check %q, agreement %q %s\n%s", c.query, out.SelfCheck, out.Agreement, out.Difference, out.Text)
		}
		wantInOrder(t, c.query, out.Text, slices.Concat(c.block, c.then))
	}
}

// All items of one row have its sort keys: a sort by the reversed keys would
// pick any of them as the last.
func TestTailBehindExpandIsNotATop(t *testing.T) {
	const text = `index=a | sort 0 c | mvexpand m | tail 2`
	q := &plan.Query{Lang: plan.SPL, Text: text, Root: &plan.Pipeline{
		Source: &plan.Source{Kind: plan.SourceNone},
		Stages: []plan.Stage{
			&plan.Sort{Span: plan.Span{Start: 10, End: 18}, Keys: []plan.SortKey{{Value: plan.F("c")}}},
			&plan.Expand{Span: plan.Span{Start: 21, End: 31}, Field: "m"},
			&plan.Limit{Span: plan.Span{Start: 34, End: 40}, N: "2", Tail: true},
		},
	}}
	out := kql.Write(q)
	if !strings.Contains(out.Text, "NOT TRANSLATED (spl, not-mapped, tail)") || strings.Contains(out.Text, "top ") || strings.Contains(out.Text, "take ") {
		t.Errorf("%s", out.Text)
	}
}

// A block that keeps the order reads back also behind the steps eventstats is
// written as. No query is left without its text.
func TestOrderKeptBehindEventStats(t *testing.T) {
	const stats = `| lookup kind=leftouter (_stats1 | where isnotempty(u) | summarize count = count() by u) on u`
	for _, c := range []struct {
		query string
		want  []string
	}{
		{`index=a | sort 0 c | eventstats count by u | mvexpand n | head 2`,
			[]string{stats, "| extend _ord1 = row_number()", "| mv-expand with_itemindex=_item1 n", "| sort by _ord1 asc, _item1 asc", "| take 2"}},
		{`index=a | sort 0 c | eventstats count by u | mvexpand n`,
			[]string{stats, "| extend _ord1 = row_number()", "| mv-expand with_itemindex=_item1 n", "| sort by _ord1 asc, _item1 asc"}},
		{`index=a | sort 0 c | mvexpand m | eventstats count by u | join k [search index=y | fields k w]`,
			[]string{"| mv-expand with_itemindex=_item1 m", stats, "| extend _ord2 = row_number()", "| join kind=inner", "| sort by _ord2 asc"}},
	} {
		out := translate.Translate(plan.SPL, plan.KQL, c.query, nil)
		if out.SelfCheck != "" || out.Agreement == translate.Differs {
			t.Errorf("%s: self-check %q, agreement %q %s\n%s", c.query, out.SelfCheck, out.Agreement, out.Difference, out.Text)
		}
		wantInOrder(t, c.query, out.Text, c.want)
	}
}

// "serialize" marks the rows as they are and changes none: what a test before
// it says of a column holds behind it, so a block written there reads back.
// No query is left without its text.
func TestBlockReadsBackBehindSerialize(t *testing.T) {
	for _, query := range []string{
		`index=a | mvexpand m | where m>1 | streamstats count | dedup 2 m`,
		`index=a | sort 0 c | mvexpand m | where m>1 | streamstats count | dedup 2 m`,
	} {
		out := translate.Translate(plan.SPL, plan.KQL, query, nil)
		if out.SelfCheck != "" || out.Agreement == translate.Differs {
			t.Errorf("%s: self-check %q, agreement %q %s\n%s", query, out.SelfCheck, out.Agreement, out.Difference, out.Text)
		}
		wantInOrder(t, query, out.Text, []string{"| where m > 1", "row_number()", "| partition hint.strategy=native by m", "take 2"})
		if strings.Contains(out.Text, "NOT TRANSLATED") {
			t.Errorf("%s:\n%s", query, out.Text)
		}
	}
}
