package kql_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// A summarize does not keep the order of its input (learn.microsoft.com/kusto/
// query/summarize-operator): a dedup after a stated order keeps the first row
// of each key in that order (arg_min, arg_max) and states the order again for
// the steps after it.
func TestOrderThroughDedup(t *testing.T) {
	for _, c := range []struct {
		lang, query string
		want        []string // in this order
	}{
		{plan.SPL, `index=a | dedup host | head 3`, []string{"| sort by TimeGenerated desc", "| summarize arg_max(TimeGenerated, *) by host", "| sort by TimeGenerated desc", "| take 3"}},
		{plan.SPL, `index=a | sort 0 c | dedup b | head 2`, []string{"| sort by c asc", "| extend _row1 = row_number()", "| summarize arg_min(_row1, *) by b", "| sort by _row1 asc", "| project-away _row1", "| take 2"}},
		// The rows without a key stay, and in that order too.
		{plan.EQL, `process where true | sort c | unique b | head 2`, []string{"| extend _row1 = row_number()", "| as _dedup1", "| summarize arg_min(_row1, *) by b", "| union (_dedup1 | where isempty(b))", "| sort by _row1 asc", "| take 2"}},
		{plan.SPL, `index=a | sort 0 c | dedup b | dedup 2 u`, []string{"| summarize arg_min(_row1, *) by b", "| sort by _row1 asc", "| extend _row2 = row_number()", "(sort by _row2 asc | take 2)"}},
		// The first of each key among sequences is the one that ended first,
		// and the limit after it still takes the first sequences.
		{plan.EQL, `sequence by host.id [process where a == 1] [file where b == 2] | unique host.id | head 2`, []string{"summarize seq_time = max(", "| summarize arg_min(seq_time, *) by ", "| top 2 by seq_time asc"}},
	} {
		out := translate.Translate(c.lang, plan.KQL, c.query, nil)
		if out.SelfCheck != "" || out.Agreement == translate.Differs || strings.Contains(out.Text, "take_any") || strings.Contains(out.Text, "NOT TRANSLATED") {
			t.Errorf("%s: self-check %q, agreement %q %s\n%s", c.query, out.SelfCheck, out.Agreement, out.Difference, out.Text)
		}
		rest := out.Text
		for _, part := range c.want {
			i := strings.Index(rest, part)
			if i < 0 {
				t.Errorf("%s: want %q in order in\n%s", c.query, part, out.Text)
				break
			}
			rest = rest[i+len(part):]
		}
		if slices.ContainsFunc(out.Notes, func(n plan.Note) bool { return n.Code == "row-order" }) {
			t.Errorf("%s: row-order note in %v", c.query, out.Notes)
		}
	}
}

// A number with zeros in front is the number: Kusto lists no other reading of
// an integer literal (learn.microsoft.com/kusto/query/scalar-data-types/long).
func TestNumberLiteralWithoutZeros(t *testing.T) {
	const query = `where(service=0365 AND result=FAILED_BAD_LOGIN)groupby(source_ip)`
	out := translate.Translate(plan.LEQL, plan.KQL, query, nil)
	if out.SelfCheck != "" || strings.Contains(out.Text, "0365") && !strings.Contains(out.Text, `"0365"`) {
		t.Errorf("self-check %q\n%s", out.SelfCheck, out.Text)
	}
}

// The streamstats page says nothing about events without a by field: that they
// get no running value is said in a note.
func TestRunningByKeyNotesRowsWithoutKey(t *testing.T) {
	for _, query := range []string{`index=a | sort 0 t | streamstats count by k`, `index=a | sort 0 t | streamstats current=f last(x) as p by k`} {
		out := translate.Translate(plan.SPL, plan.KQL, query, nil)
		if !slices.ContainsFunc(out.Notes, func(n plan.Note) bool { return n.Code == "missing-values" }) {
			t.Errorf("%s: want a missing-values note in %v", query, out.Notes)
		}
	}
}

// Splunk and Elastic keep the order of the rows through the steps that only
// change or add columns. On the rows (c, b, u)
//
//	r1 (3, x, p)  r2 (1, y, q)  r3 (1, x, q)  r4 (2, -, p)  r5 (4, y, p)
//
// "sort 0 c | dedup b" leaves r2, r3 in that order (they tie on c; r4 has no
// b), whatever columns are kept, dropped, renamed or added in between. Kusto's
// project, extend, parse and lookup keep a serialized row set serialized
// (learn.microsoft.com/kusto/query/serialize-operator), so the rows are
// numbered before the summarize and set in that order after it.
func TestOrderThroughColumnSteps(t *testing.T) {
	first := []string{"| extend _row1 = row_number()", "| summarize arg_min(_row1, *) by b", "| sort by _row1 asc", "| project-away _row1"}
	head := append(slices.Clone(first), "| take 2")
	for _, c := range []struct {
		query string
		want  []string
	}{
		{`index=a | sort 0 c | fields b c | dedup b | head 2`, append([]string{"| sort by c asc", "| project b, c"}, head...)},
		{`index=a | sort 0 c | fields b | dedup b | head 2`, append([]string{"| sort by c asc", "| project b"}, head...)},
		{`index=a | sort 0 c | fields - c | dedup b | head 2`, append([]string{"| sort by c asc", "| project-away c"}, head...)},
		{`index=a | sort 0 c | table u b | dedup b | head 2`, append([]string{"| sort by c asc", "| project u, b"}, head...)},
		{`index=a | sort 0 c | rename c as q | dedup b | head 2`, append([]string{"| sort by c asc", "| project-rename q = c"}, head...)},
		{`index=a | sort 0 c | rename b as k | dedup k | head 2`, []string{"| project-rename k = b", "| extend _row1 = row_number()", "| summarize arg_min(_row1, *) by k", "| take 2"}},
		{`index=a | sort 0 c | eval c=0 | dedup b | head 2`, append([]string{"| sort by c asc", "| extend c = 0"}, head...)},
		{`index=a | sort 0 c | rex field=u "(?<v>\w)" | dedup b | head 2`, append([]string{"| sort by c asc", "extract("}, head...)},
		{`index=a | sort 0 c | lookup owners b OUTPUT owner | dedup b | head 2`, append([]string{"| sort by c asc", "| lookup kind=leftouter"}, head...)},
		{`index=a | sort 0 c | fields b c | dedup b`, first},
		{`index=a | sort 0 c | fields b c | dedup b | tail 2`, append(slices.Clone(first), "| top 2 by c desc")},
		// The second dedup keeps the first of the first: r2 of r2 and r3.
		{`index=a | sort 0 c | dedup b | fields b c u | dedup u | head 1`, []string{"arg_min(_row1, *) by b", "| sort by _row1 asc", "| project b, c, u", "| extend _row2 = row_number()", "| summarize arg_min(_row2, *) by u", "| sort by _row2 asc", "| take 1"}},
		{`index=a | sort 0 c | table b c | dedup 2 b`, []string{"| project b, c", "| extend _row1 = row_number()", "(sort by _row1 asc | take 2)", "| sort by _row1 asc"}},
		{`index=a | sort 0 - _time | table _time k | dedup k | head 2`, []string{"| summarize arg_max(TimeGenerated, *) by k", "| sort by TimeGenerated desc", "| take 2"}},
		// The time is not kept: the rows are numbered in the order they have.
		{`index=a | table k | dedup k | head 2`, []string{"| project k", "| extend _row1 = row_number()", "arg_min(_row1, *) by k", "| take 2"}},
	} {
		out := translate.Translate(plan.SPL, plan.KQL, c.query, nil)
		if out.SelfCheck != "" || out.Agreement == translate.Differs || strings.Contains(out.Text, "take_any") || strings.Contains(out.Text, "NOT TRANSLATED") {
			t.Errorf("%s: self-check %q, agreement %q %s\n%s", c.query, out.SelfCheck, out.Agreement, out.Difference, out.Text)
		}
		wantInOrder(t, c.query, out.Text, c.want)
	}
}

// A join and append keep the order in a block of the writer's own, so the
// dedup behind them takes the first rows of it.
func TestOrderThroughJoinAndAppend(t *testing.T) {
	for _, c := range []struct {
		query string
		want  []string
	}{
		{`index=a | sort 0 c | join k [search index=b | fields k v] | dedup k`, []string{"| extend _ord1 = row_number()", "| sort by _ord1 asc", "arg_min(_row2, *) by k"}},
		{`index=a | sort 0 c | append [search index=b] | dedup k`, []string{"| extend _side1 = 0, _ord1 = row_number()", "| sort by _side1 asc, _ord1 asc", "arg_min(_row1, *) by k"}},
	} {
		out := translate.Translate(plan.SPL, plan.KQL, c.query, nil)
		if out.SelfCheck != "" || out.Agreement == translate.Differs || strings.Contains(out.Text, "take_any") {
			t.Errorf("%s: self-check %q, agreement %q %s\n%s", c.query, out.SelfCheck, out.Agreement, out.Difference, out.Text)
		}
		wantInOrder(t, c.query, out.Text, c.want)
	}
}

// The block has one test per key: it reads back whatever their number.
func TestFirstRowOfManyKeys(t *testing.T) {
	for _, n := range []int{1, 3, 4, 6, 10} {
		keys := make([]string, n)
		for i := range keys {
			keys[i] = "k" + strconv.Itoa(i)
		}
		list := strings.Join(keys, ",")
		for _, c := range [][2]string{
			{plan.SPL, "index=a | dedup " + list + " keepempty=true"},
			{plan.SPL, "index=a | sort 0 c | dedup " + list + " keepempty=true"},
			{plan.SPL, "index=a | sort 0 c | dedup " + list},
			{plan.EQL, "process where true | unique " + strings.Join(keys, ", ")},
			{plan.EQL, "process where true | sort c | unique " + strings.Join(keys, ", ") + " | head 2"},
		} {
			out := translate.Translate(c[0], plan.KQL, c[1], nil)
			if out.SelfCheck != "" || strings.Contains(out.Text, "NOT TRANSLATED") || !strings.Contains(out.Text, "summarize arg_m") {
				t.Errorf("%s: self-check %q\n%s", c[1], out.SelfCheck, out.Text)
			}
		}
	}
}

// The note on the name of the time column is for a text that names it.
func TestNoTimeNoteWithoutTheTime(t *testing.T) {
	out := translate.Translate(plan.SPL, plan.KQL, `index=a | sort 0 c | dedup b | head 2`, nil)
	for _, n := range out.Notes {
		if strings.Contains(n.Message, "TimeGenerated") {
			t.Errorf("%v\n%s", n, out.Text)
		}
	}
}

func wantInOrder(t *testing.T, query, text string, want []string) {
	t.Helper()
	rest := text
	for _, part := range want {
		i := strings.Index(rest, part)
		if i < 0 {
			t.Errorf("%s: want %q in order in\n%s", query, part, text)
			return
		}
		rest = rest[i+len(part):]
	}
}
