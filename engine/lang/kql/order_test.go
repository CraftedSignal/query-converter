package kql_test

import (
	"slices"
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
