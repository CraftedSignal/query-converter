package spl_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// The number of a truth column: proven, and possible (a column that only one
// side of a join computes).
func flag(name string) string {
	return "n=case(" + name + ` = "true", 1, ` + name + ` = "false", 0)`
}

func maybeFlag(name string) string {
	return "n=case(" + name + ` = "true", 1, ` + name + ` = "false", 0, true(), if(tonumber(` + name + ")<0, ceiling(tonumber(" + name + ")), floor(tonumber(" + name + "))))"
}

// TestWriteRoutes follows a truth value, JSON and a number from where they are
// made to where a later step reads them: from the right side of a join or a
// lookup, and through every function that gives its argument's kind.
func TestWriteRoutes(t *testing.T) {
	const own = `T | extend f = a == "x" | `
	const right = `T | join kind=inner (U | extend score = a == "x") on k | `
	for _, c := range []struct{ name, query, want, note string }{
		// The right side of a join or a lookup.
		{"join flag", right + `extend n = toint(score)`, maybeFlag("score"), "assumed-definition"},
		{"lookup flag", `T | lookup (U | extend score = a == "x") on k | extend n = toint(score)`, maybeFlag("score"), "assumed-definition"},
		{"join coalesce", right + `extend h = coalesce(score, false) | extend n = toint(h)`, maybeFlag("h"), "assumed-definition"},
		{"join iff", right + `extend h = iff(b == 1, score, false) | extend n = toint(h)`, maybeFlag("h"), "assumed-definition"},
		{"join case", right + `extend h = case(b == 1, score, true) | extend n = toint(h)`, maybeFlag("h"), "assumed-definition"},
		{"join list", right + `summarize l = make_list(score) | mv-expand l | extend n = toint(l)`, maybeFlag("l"), "assumed-definition"},
		{"join set", right + `summarize l = make_set(score) | mv-expand l | extend n = toint(l)`, maybeFlag("l"), "assumed-definition"},
		{"join any", right + `summarize h = take_any(score) | extend n = toint(h)`, maybeFlag("h"), "assumed-definition"},
		{"join text", right + `extend s = tostring(score)`, "s=tostring(score)", "assumed-definition"},
		{"join strcat", right + `extend m = strcat("is:", score)`, `m="is:" . score`, "assumed-definition"},
		{"join lower", right + `extend m = tolower(score)`, "m=lower(score)", "assumed-definition"},
		{"join parsed text", `T | join kind=inner (U | extend arr = parse_json(y)) on k | extend u = arr[0]`, "u=mvindex(json_array_to_mv(arr), 0)", ""},
		{"join number key", `T | join kind=inner (U | summarize i = count() by k) on k | extend u = parse_json(x)[i]`, "u=mvindex(json_array_to_mv(x), i)", ""},
		{"join text key", `T | join kind=inner (U | extend i = tostring(b)) on k | extend u = parse_json(x)[i]`, "u=json_extract_exact(x, i)", ""},
		// Functions that give the kind of their arguments.
		{"coalesce", own + `extend h = coalesce(f, false) | extend n = toint(h)`, flag("h"), ""},
		{"iff", own + `extend h = iff(b == 1, f, false) | extend n = toint(h)`, flag("h"), ""},
		{"case", own + `extend h = case(b == 1, f, b == 2, true, false) | extend n = toint(h)`, flag("h"), ""},
		{"list", own + `summarize l = make_list(f) | mv-expand l | extend n = toint(l)`, flag("l"), ""},
		{"set", own + `summarize l = make_set(f) | mv-expand l | extend n = toint(l)`, flag("l"), ""},
		{"slice", own + `summarize l = make_list(f) | extend m = array_slice(l, 0, 1) | mv-expand m | extend n = toint(m)`, flag("m"), ""},
		{"sort", own + `summarize l = make_list(f) | extend m = array_sort_asc(l) | mv-expand m | extend n = toint(m)`, flag("m"), ""},
		{"concat of lists", own + `summarize l = make_list(f) | extend m = array_concat(l, l) | mv-expand m | extend n = toint(m)`, flag("m"), ""},
		{"item of a list", own + `summarize l = make_list(f) | extend h = l[0] | extend n = toint(h)`, flag("h"), ""},
		{"tostring", own + `extend s = tostring(f)`, "s=tostring(f)", "assumed-definition"},
		{"strcat", own + `extend m = strcat("is:", f)`, `m="is:" . f`, "assumed-definition"},
		// A function nothing is known of gives no kind.
		{"unknown function", own + `extend h = md5(f) | extend n = toint(h)`, "n=if(tonumber(h)<0", ""},
	} {
		out := translate.Translate(plan.KQL, plan.SPL, c.query, nil)
		if out.SelfCheck != "" {
			t.Errorf("%s: self-check %s", c.name, out.SelfCheck)
		}
		if !strings.Contains(out.Text, c.want) {
			t.Errorf("%s: want %s\n got:\n%s", c.name, c.want, out.Text)
		}
		noted := c.note == ""
		for _, n := range out.Notes {
			noted = noted || n.Code == c.note
		}
		if !noted {
			t.Errorf("%s: no note %s", c.name, c.note)
		}
	}
}

// TestWriteEQLOwnReading checks forms whose first writing held a test that a
// reading of it drops or says another way.
func TestWriteEQLOwnReading(t *testing.T) {
	for _, query := range []string{
		`any where not event.type[3] : "start"`,
		`any where source.ip and not source.ip[2] in~ ("4624", "lsass.exe") or user.id : "a"`,
		`driver where ?user.name and user.name`,
		`any where startsWith(network.direction[0], "")`,
		`process where p == 1 | sort r | tail 5`,
		`process where not (p == 1 and @timestamp > "2024-01-01T00:00:00Z")`,
	} {
		out := translate.Translate(plan.EQL, plan.SPL, query, nil)
		if out.SelfCheck != "" {
			t.Errorf("%s: self-check %s\n%s", query, out.SelfCheck, out.Text)
		}
	}
}

// TestWriteMirroredJoins checks that a join from the right side is written as
// the join from the left with the sides changed, which keeps the same rows.
func TestWriteMirroredJoins(t *testing.T) {
	for right, left := range map[string]string{
		`T | where a == 1 | join kind=rightanti (U | where b == 2) on k | where c == 3`:     `U | where b == 2 | join kind=leftanti (T | where a == 1) on k | where c == 3`,
		`T | where a == 1 | join kind=rightsemi (U | where b == 2) on k`:                    `U | where b == 2 | join kind=leftsemi (T | where a == 1) on k`,
		`T | where a == 1 | join kind=rightouter (U | where b == 2) on $left.k == $right.j`: `U | where b == 2 | join kind=leftouter (T | where a == 1) on $left.j == $right.k`,
	} {
		steps := func(q string) string {
			var out []string
			for _, line := range strings.Split(translate.Translate(plan.KQL, plan.SPL, q, nil).Text, "\n") {
				if !strings.HasPrefix(line, "```") && !strings.HasPrefix(line, ">") {
					out = append(out, strings.NewReplacer("INDEX_1", "INDEX", "INDEX_2", "INDEX").Replace(line))
				}
			}
			return strings.Join(out, "\n")
		}
		got, want := steps(right), steps(left)
		if got != want || !strings.Contains(got, "join") {
			t.Errorf("%s\n got:\n%s\nwant:\n%s", right, got, want)
		}
	}
	// A step kept as text stays at its place: the join is then kept too.
	kept := translate.Translate(plan.KQL, plan.SPL, `T | evaluate bag_unpack(d) | join kind=rightanti (U) on k`, nil)
	if kept.SelfCheck != "" {
		t.Errorf("kept step before a right join: %s", kept.SelfCheck)
	}
	out := translate.Translate(plan.KQL, plan.SPL, `T | extend x = dynamic({})`, nil)
	if !strings.Contains(out.Text, "| eval x=json_object()") {
		t.Errorf("empty object:\n%s", out.Text)
	}
}

// TestWriteJoinColumns checks the columns of a join where both sides name
// theirs: Kusto keeps the left side's column under its name and the right
// side's under that name with 1 behind it, and a row without a match has no
// value in the columns of the other side
// (https://learn.microsoft.com/en-us/kusto/query/join-rightouter).
func TestWriteJoinColumns(t *testing.T) {
	const sides = `T | project k, x | join kind=%s (U | project k, x) on k`
	for kind, want := range map[string][]string{
		// The rows are U's: its x is x1, and k is T's, without a value where
		// T has no row.
		"rightouter": {"| rename x AS x1\n| eval k1=k", "[search index=YOUR_INDEX_2 | table k x | eval ", "k=if(isnull(", "| table k x k1 x1"},
		"leftouter":  {"[search index=YOUR_INDEX_2 | table k x | rename x AS x1 | eval k1=k", "| table k x k1 x1"},
		"inner":      {"[search index=YOUR_INDEX_2 | table k x | rename x AS x1 | eval k1=k", "| table k x k1 x1"},
	} {
		out := translate.Translate(plan.KQL, plan.SPL, fmt.Sprintf(sides, kind)+` | project k, x, k1, x1`, nil)
		if out.SelfCheck != "" {
			t.Errorf("%s: self-check %s", kind, out.SelfCheck)
		}
		for _, part := range want {
			if !strings.Contains(out.Text, part) {
				t.Errorf("%s: want %s\n%s", kind, part, out.Text)
			}
		}
	}
	// Where the columns are not named, the note says which side's value a
	// column of both holds, in the words of the query.
	for kind, side := range map[string]string{
		"rightouter": "the left side's value in a matched row and the right side's in one without a match",
		"leftouter":  "the right side's value in a matched row and the left side's in one without a match",
		"inner":      "the right side's value",
	} {
		out := translate.Translate(plan.KQL, plan.SPL, `T | join kind=`+kind+` (U) on k`, nil)
		said := false
		for _, n := range out.Notes {
			said = said || strings.Contains(n.Message, side)
		}
		if !said {
			t.Errorf("%s: no note about %s: %v", kind, side, out.Notes)
		}
	}
}

// TestWriteOrderStable checks plans whose first writing a reading of it would
// arrange another way.
func TestWriteOrderStable(t *testing.T) {
	for _, query := range []string{
		`T | project a | take 5`,
		`T | extend TimeGenerated = Other | take 5`,
		`T | extend TimeGenerated = Other | where a == 1 | take 5`,
		`T | project a | summarize make_list(a)`,
		`T | project a | where a == 1 | summarize take_any(*) by a`,
		`T | project a | serialize | extend n = row_number()`,
		`T | take 5 | summarize make_list(a)`,
		`T | where a == 1 | summarize arg_max(TimeGenerated, *) by b | where c == 2`,
	} {
		out := translate.Translate(plan.KQL, plan.SPL, query, nil)
		if out.SelfCheck != "" {
			t.Errorf("%s: self-check %s\n%s", query, out.SelfCheck, out.Text)
		}
	}
}

// TestWriteColumnWithStar checks that a column whose name holds an asterisk is
// noted where it is listed: table and fields read it as a wildcard.
func TestWriteColumnWithStar(t *testing.T) {
	out := translate.Translate(plan.KQL, plan.SPL, "T | project a, ['b[*].c']", nil)
	noted := false
	for _, n := range out.Notes {
		noted = noted || strings.Contains(n.Message, "wildcard")
	}
	if !noted {
		t.Errorf("not noted:\n%s", out.Text)
	}
}

// TestWriteEQLSequenceLimits checks that a sequence with a head or a tail
// behind it is written and read back.
func TestWriteEQLSequenceLimits(t *testing.T) {
	for limit, want := range map[string]string{"head 2": "| head 2", "tail 2": "| tail 2"} {
		out := translate.Translate(plan.EQL, plan.SPL, "sequence by host [any where x == 1] [any where y == 2] | "+limit, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, "| transaction host") || !strings.Contains(out.Text, want) {
			t.Errorf("%s: self-check %q\n%s", limit, out.SelfCheck, out.Text)
		}
	}
}

// TestWriteFieldNeedle checks that the test for the text a field holds is read
// back as that test.
func TestWriteFieldNeedle(t *testing.T) {
	for _, q := range []string{"any where stringContains(a, b)", "any where startsWith(a, b)", "any where endsWith(a, b)"} {
		out := translate.Translate(plan.EQL, plan.SPL, q, nil)
		for _, n := range out.Notes {
			if n.Code == "not-confirmed" {
				t.Errorf("%s: %s %+v\n%s", q, n.Message, out.Difference, out.Text)
			}
		}
		if out.SelfCheck != "" || !strings.Contains(out.Text, "replace(b, ") {
			t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
		}
	}
}

// TestWriteJoinStarColumns checks a join with a side whose columns are those of
// the row an arg_max picks: they are not known, so what a column of both sides
// holds is still said.
func TestWriteJoinStarColumns(t *testing.T) {
	for _, q := range []string{
		`T | summarize arg_max(t, *) by k | join kind=inner (U | project k, x) on k | where x == 1`,
		`T | summarize arg_max(t, *) by k | join kind=leftouter (U | project k, x) on k | project k, x, x1`,
		`T | project k, x | join kind=inner (U | summarize arg_max(t, *) by k) on k | project k, x, x1`,
		`T | summarize take_any(*) by k | join kind=inner (U | project k, x) on k`,
	} {
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		said := false
		for _, n := range out.Notes {
			said = said || strings.Contains(n.Message, "right side's value")
		}
		if !said || strings.Contains(out.Text, "k1=k") {
			t.Errorf("%s: noted %v\n%s", q, said, out.Text)
		}
	}
}

// TestWriteJoinMarker checks that the column that marks a match takes a name
// the query does not use.
func TestWriteJoinMarker(t *testing.T) {
	for _, q := range []string{
		`T | project k, matched | join kind=rightouter (U | project k, x) on k`,
		`T | join kind=leftanti (U) on k | where matched == 1`,
		`T | join kind=leftsemi (U) on k | project k, matched`,
	} {
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, "eval matched_2=1") || strings.Contains(out.Text, "eval matched=1") || strings.Contains(out.Text, "fields - matched\n") {
			t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
		}
	}
}

// TestWriteLatestRow checks queries that read on behind the row an arg_max or
// arg_min picks.
func TestWriteLatestRow(t *testing.T) {
	for _, q := range []string{
		`T | where a == 1 | summarize arg_max(TimeGenerated, *) by k | top 5 by TimeGenerated`,
		`T | summarize arg_max(TimeGenerated, x) by k | top 5 by TimeGenerated asc`,
		`T | project-rename seen = TimeGenerated | summarize arg_max(seen, *) by k`,
		`T | summarize arg_min(TimeGenerated, *) by k | top 5 by TimeGenerated`,
		`T | summarize arg_min(TimeGenerated, x) by k | sort by TimeGenerated asc | take 5`,
		`T | summarize arg_max(a, *) by k | top 5 by a asc`,
		`T | summarize m = arg_max(TimeGenerated, *) by k | top 5 by TimeGenerated`,
		`T | sort by a desc | summarize arg_max(TimeGenerated, x) by k | summarize make_list(x) by k`,
		`T | extend TimeGenerated = d | summarize arg_max(TimeGenerated, *) by k | top 5 by TimeGenerated`,
	} {
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || out.Text == "" || !strings.Contains(out.Text, "dedup k") {
			t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
		}
	}
}

// TestWriteSequenceLimitOrder checks the order a limit behind a sequence counts
// in. A sequence takes its first and last by the time of its last event, and
// _time of a transaction is that of "the earliest member", duration "the
// difference between the timestamps for the first and last events"
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/transaction).
func TestWriteSequenceLimitOrder(t *testing.T) {
	const two = "sequence by host [any where x == 1] [any where y == 2] "
	const order = "| where eventcount>1\n| eval sequence_end=_time + duration\n| sort 0 sequence_end\n"
	for limits, want := range map[string]string{
		"| head 2":          order + "| head 2\n| fields - sequence_end",
		"| tail 2":          order + "| tail 2\n| fields - sequence_end",
		"| head 2 | tail 1": order + "| head 2\n| tail 1\n| fields - sequence_end",
		"| tail 3 | head 2": order + "| tail 3\n| sort 0 sequence_end\n| head 2\n| fields - sequence_end",
	} {
		out := translate.Translate(plan.EQL, plan.SPL, two+limits, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, want) {
			t.Errorf("%s: self-check %q\n%s", limits, out.SelfCheck, out.Text)
		}
	}
	// Another order by the time is not the one a sequence counts in: the
	// limit is kept as text.
	for _, q := range []string{
		`index=a | transaction h startswith=eval(x="1") endswith=eval(y="2") | head 2`,
		`index=a | transaction h startswith=eval(x="1") endswith=eval(y="2") | sort 0 _time | head 2`,
	} {
		for _, st := range spl.Read(q).Root.Stages {
			if _, ok := st.(*plan.Limit); ok {
				t.Errorf("%s: read as a limit on a sequence", q)
			}
		}
	}
}

// TestWriteAnyAfterSort checks an any row of rows that a sort or a pick
// ordered, written with first, dedup or list.
func TestWriteAnyAfterSort(t *testing.T) {
	for _, q := range []string{
		`T | sort by TimeGenerated desc | summarize take_any(x) by k`,
		`T | sort by TimeGenerated desc | summarize take_any(x) by k | top 5 by TimeGenerated asc`,
		`T | summarize arg_max(TimeGenerated, *) | summarize make_list(x) by k`,
		`T | summarize arg_max(TimeGenerated, *) | summarize take_any(*) by a`,
		`T | sort by TimeGenerated desc | take 1 | summarize make_list(x) by k`,
	} {
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || out.Text == "" {
			t.Errorf("%s: self-check %q", q, out.SelfCheck)
		}
	}
}

// TestWriteAfterSequence checks that a step behind a sequence that cannot be
// written is kept by itself, beside the written sequence.
func TestWriteAfterSequence(t *testing.T) {
	const two = "sequence by host [any where x == 1] [any where y == 2] "
	for _, after := range []string{
		"| sort b | tail 2", "| sort b | head 2", "| filter b == 1 | head 2", "| unique host | head 2", "| count host | head 2",
		"| head 2 | sort b", "| filter b == 1 and host == \"a\"",
	} {
		out := translate.Translate(plan.EQL, plan.SPL, two+after, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, "| transaction host") || !strings.Contains(out.Text, "NOT TRANSLATED") {
			t.Errorf("%s: self-check %q\n%s", after, out.SelfCheck, out.Text)
		}
		// A step behind a carried one would take other rows.
		for _, line := range strings.Split(out.Text, "\n") {
			if (strings.HasPrefix(line, "| head ") || strings.HasPrefix(line, "| tail ")) && after != "| head 2 | sort b" {
				t.Errorf("%s: written behind a carried step\n%s", after, out.Text)
			}
		}
	}
}

// TestWriteRenamedLatest checks a latest row under another name, with a limit
// behind it.
func TestWriteRenamedLatest(t *testing.T) {
	for _, q := range []string{
		`T | summarize h = arg_max(TimeGenerated, x) by k | take 5`,
		`T | where a == 1 | summarize h = arg_max(TimeGenerated, x) by k | take 5`,
		`T | summarize h = arg_min(TimeGenerated, x) by k | take 5`,
		`T | summarize h = arg_max(TimeGenerated, x, y) by k | where x == 1 | take 5`,
	} {
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, "dedup k") || !strings.Contains(out.Text, "head 5") {
			t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
		}
	}
}

// TestWriteAntiJoinComputedKey checks a semi or anti join whose right side
// computes its key: its matched rows are all alike, so no order is stated.
func TestWriteAntiJoinComputedKey(t *testing.T) {
	for _, kind := range []string{"leftanti", "leftsemi"} {
		q := `T | join kind=` + kind + ` (U | extend k = tostring(j), t = TimeGenerated | project k, t) on k`
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || strings.Contains(out.Text, "sort 0 -_time") {
			t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
		}
	}
}

// TestWriteAfterSequenceCount checks the steps behind a count of transactions.
// The count is one row, no transaction any more: the steps are written as they
// are behind any other count.
func TestWriteAfterSequenceCount(t *testing.T) {
	const transaction = `index=x (a=1) OR (a=2) | transaction h startswith=eval(a=1) endswith=eval(a=2) | stats count | `
	for _, steps := range []string{
		"where count>1", "eval x=count", "where x=1", "rename count as n", "sort count", "table count", "where count>1 | head 2",
		"head 2 | where count>1", "eval x=count | stats sum(x) as s | where s>1",
		// A step kept as text there is kept by itself, as behind any count.
		"unknowncommand z", "unknowncommand z | where count>1",
	} {
		_, want, _ := strings.Cut(spl.Write(spl.Read("index=x | stats count | "+steps)).Text, "stats count")
		out := translate.Translate(plan.SPL, plan.SPL, transaction+steps, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, "| transaction h ") || !strings.HasSuffix(out.Text, want) {
			t.Errorf("%s: self-check %q, want at the end %s\n%s", steps, out.SelfCheck, want, out.Text)
		}
	}
	// The same from a sequence of EQL.
	const two = "sequence by host [any where x == 1] [any where y == 2] "
	for steps, want := range map[string]string{
		"| count | filter count > 1":          "| where count > 1",
		"| head 5 | count | filter count > 1": "| where count > 1",
		"| count | filter count > 1 | head 2": "| where count > 1\n| head 2",
	} {
		out := translate.Translate(plan.EQL, plan.SPL, two+steps, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, "| transaction host") || !strings.HasSuffix(out.Text, want) {
			t.Errorf("%s: self-check %q, want at the end %s\n%s", steps, out.SelfCheck, want, out.Text)
		}
	}
}

// TestWriteUnreadBehindTransaction checks a step that cannot be read behind a
// transaction from an event to a later one: it is carried, and the steps behind
// it are written as they are behind any other step that cannot be read.
func TestWriteUnreadBehindTransaction(t *testing.T) {
	const transaction = `index=a | transaction h startswith=eval(a=1) endswith=eval(a=2) | unknowncmd z`
	for _, steps := range []string{
		"", " | stats count", " | stats count | head 1", " | stats count | where count>1", " | stats count | sort count",
		" | unknowncmd y | stats count | head 1", " | stats count | unknowncmd y | where count>1", " | head 2", " | where duration>1",
	} {
		out := translate.Translate(plan.SPL, plan.SPL, transaction+steps, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, "| transaction h ") {
			t.Errorf("%s: self-check %q\n%s", steps, out.SelfCheck, out.Text)
		}
		carried := false
		for _, c := range out.Carried {
			carried = carried || c.Text == "unknowncmd z" && c.Reason == plan.Unreadable
		}
		if !carried {
			t.Errorf("%s: unknowncmd z is not carried: %v", steps, out.Carried)
		}
		if strings.HasPrefix(steps, " | stats count") {
			_, want, _ := strings.Cut(spl.Write(spl.Read("index=a | unknowncmd z"+steps)).Text, "unknowncmd z")
			if !strings.HasSuffix(out.Text, want) {
				t.Errorf("%s: want at the end %s\n%s", steps, want, out.Text)
			}
		}
	}
	// The same step in the text of an earlier translation.
	const sequence = "sequence by h [any where a == 1] [any where a == 2]\n" +
		"// NOT TRANSLATED (spl, unreadable, unknown-command): this part could not be read.\n// > unknowncmd z\n"
	for _, steps := range []string{"", "| head 2", "| count", "| count | head 2", "| filter a == 1", "| sort a | head 2"} {
		if out := translate.Translate(plan.EQL, plan.SPL, sequence+steps, nil); out.SelfCheck != "" || out.Text == "" {
			t.Errorf("EQL %s: self-check %q\n%s", steps, out.SelfCheck, out.Text)
		}
	}
}

// TestWriteJoinKeyCopy checks the copy of the right side's key that a plan of a
// Kusto join states where the query reads it: "All columns from both tables,
// including the matching keys"
// (https://learn.microsoft.com/en-us/kusto/query/join-operator). The leftouter
// page names it Key1 and shows it empty in a row without a match: it is made in
// the subsearch, once.
func TestWriteJoinKeyCopy(t *testing.T) {
	field := func(name string) plan.Expr { return &plan.Field{Name: name} }
	keep := func(names ...string) plan.Stage {
		x := &plan.Project{Mode: plan.Keep}
		for _, name := range names {
			x.Cols = append(x.Cols, plan.Col{Name: name})
		}
		return x
	}
	copied := func(names ...string) plan.Stage {
		x := &plan.Extend{}
		for _, name := range names {
			x.Sets = append(x.Sets, plan.Assign{Name: name + "1", Value: field(name)})
		}
		return x
	}
	side := func(name string, stages ...plan.Stage) *plan.Pipeline {
		return &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNamed, Names: []string{name}, Origin: &plan.Opaque{Lang: plan.KQL, Text: name, Reason: plan.DataSource}}, Stages: stages}
	}
	type sides struct {
		kind        plan.JoinKind
		keys        []string
		left, right []plan.Stage
	}
	query := func(s sides) *plan.Query {
		join := &plan.Join{Kind: s.kind, Right: side("U", s.right...)}
		for _, k := range s.keys {
			join.Keys = append(join.Keys, plan.JoinKey{Left: k, Right: k})
		}
		empty := &plan.Filter{Cond: &plan.IsEmpty{X: field("k1")}}
		return &plan.Query{Lang: plan.KQL, Root: side("T", append(s.left, join, empty)...)}
	}
	k := []string{"k"}
	for name, c := range map[string]struct {
		sides
		want []string
	}{
		// The columns of the left side are not known.
		"bare left": {sides{plan.JoinLeftOuter, k, nil, []plan.Stage{keep("k", "v"), copied("k")}},
			[]string{"| join type=left max=0 k [search index=YOUR_INDEX_2 | table k v | eval k1=k]\n"}},
		"bare sides": {sides{plan.JoinInner, k, nil, []plan.Stage{copied("k")}},
			[]string{"| join max=0 k [search index=YOUR_INDEX_2 | eval k1=k]\n"}},
		// Both sides name their columns.
		"named sides": {sides{plan.JoinLeftOuter, k, []plan.Stage{keep("k", "x")}, []plan.Stage{keep("k", "v"), copied("k")}},
			[]string{"| join type=left max=0 k [search index=YOUR_INDEX_2 | table k v | eval k1=k]\n"}},
		// Another column of both sides is still renamed.
		"named sides, a column of both": {sides{plan.JoinLeftOuter, k, []plan.Stage{keep("k", "x")}, []plan.Stage{keep("k", "x"), copied("k")}},
			[]string{"eval k1=k", "rename x AS x1"}},
		// A key the plan does not copy is copied here.
		"one key of two": {sides{plan.JoinInner, []string{"k", "j"}, []plan.Stage{keep("k", "j")}, []plan.Stage{keep("k", "j", "v"), copied("k")}},
			[]string{"eval k1=k", "eval j1=j"}},
		// The reader states one step per key.
		"a step per key": {sides{plan.JoinInner, []string{"k", "j"}, []plan.Stage{keep("k", "j", "x")}, []plan.Stage{keep("k", "j", "x"), copied("k"), copied("j")}},
			[]string{"| table k j x | rename x AS x1 | eval k1=k | eval j1=j]\n"}},
		"a step per key, bare left": {sides{plan.JoinLeftOuter, []string{"k", "j"}, nil, []plan.Stage{keep("k", "j"), copied("k"), copied("j")}},
			[]string{"| table k j | eval k1=k | eval j1=j]\n"}},
		// The rows of a right join are the right side's; k is the left side's,
		// without a value where that has no row.
		"right join": {sides{plan.JoinRightOuter, k, []plan.Stage{keep("k", "x")}, []plan.Stage{keep("k", "v"), copied("k")}},
			[]string{"| table k v\n| eval k1=k\n", "| join type=left max=0 k [search index=YOUR_INDEX_2 | table k x | eval matched=1]", "k=if(isnull(matched)"}},
		// No copy in the plan: the text is what it was.
		"no copy": {sides{plan.JoinLeftOuter, k, []plan.Stage{keep("k", "x")}, []plan.Stage{keep("k", "v")}},
			[]string{"| join type=left max=0 k [search index=YOUR_INDEX_2 | table k v | eval k1=k]\n"}},
	} {
		text := translate.Write(plan.SPL, query(c.sides)).Text
		for _, part := range c.want {
			if !strings.Contains(text, part) {
				t.Errorf("%s: want %s\n%s", name, part, text)
			}
		}
		if n := strings.Count(text, "k1=k"); n != 1 || strings.Contains(text, "k2") || strings.Contains(text, "k11") {
			t.Errorf("%s: %d copies of the key\n%s", name, n, text)
		}
		if again := translate.Write(plan.SPL, translate.Read(plan.SPL, text)).Text; again != text {
			t.Errorf("%s: written again:\n%s\nfirst:\n%s", name, again, text)
		}
	}
}

// TestWriteJoinRenameOrder checks where the right side's columns get their new
// names beside a last step that copies its key: in front of the copy, but
// behind a step that reads or makes a column to rename.
func TestWriteJoinRenameOrder(t *testing.T) {
	for q, want := range map[string]string{
		`T | project k, x | join kind=inner (U | project k, x) on k | project k, x, k1, x1`:                          "| table k x | rename x AS x1 | eval k1=k]",
		`T | project k, x | join kind=inner (U | project k, x | extend z = x) on k | project k, x, x1, z`:            "| table k x | eval z=x | rename x AS x1 | eval k1=k]",
		`T | project k, k1, x | join kind=inner (U | project k, x | extend k1 = k) on k | project k, k1, k11, x, x1`: "| table k x | eval k1=k | rename x AS x1, k1 AS k11",
	} {
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, want) {
			t.Errorf("%s: self-check %q, want %s\n%s", q, out.SelfCheck, want, out.Text)
		}
	}
}

// TestWriteTwoKeyCopies checks a Kusto join on two keys: "All columns from both
// tables, including the matching keys"
// (https://learn.microsoft.com/en-us/kusto/query/join-operator). Each key the
// query names has one copy, made behind the renames.
func TestWriteTwoKeyCopies(t *testing.T) {
	for q, want := range map[string]string{
		`T | project k, j | join kind=leftouter (U | project k, j) on k, j | where k1 == j1`:                          "| table k j | eval k1=k | eval j1=j]",
		`T | project k, j, x | join kind=inner (U | project k, j, x) on k, j | project k1, j1, x1, k, j, x`:           "| table k j x | rename x AS x1 | eval k1=k | eval j1=j]",
		`T | project k, j, i, x | join kind=inner (U | project k, j, i, x) on k, j, i | project k1, j1, i1, x1, k, x`: "| table k j i x | rename x AS x1 | eval k1=k | eval j1=j | eval i1=i]",
		`T | join kind=leftouter (U | project k, j) on k, j | where k1 == j1`:                                         "| table k j | eval k1=k | eval j1=j]",
	} {
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, want) || strings.Contains(out.Text, "k2") || strings.Contains(out.Text, "j2") {
			t.Errorf("%s: self-check %q, want %s\n%s", q, out.SelfCheck, want, out.Text)
		}
	}
	// A right join: the copies are made on the rows of the right side.
	out := translate.Translate(plan.KQL, plan.SPL, `T | project k, j | join kind=rightouter (U | project k, j) on k, j | where k1 == j1`, nil)
	if out.SelfCheck != "" || strings.Count(out.Text, "k1=k") != 1 || strings.Count(out.Text, "j1=j") != 1 || strings.Contains(out.Text, "k2") || strings.Contains(out.Text, "j2") {
		t.Errorf("rightouter: self-check %q\n%s", out.SelfCheck, out.Text)
	}
}

// TestWriteCarrierBehindSequence checks an EQL sequence with an SPL step that an
// earlier translation kept, and a count or a limit behind it: each query gets a
// text with the sequence and the kept step, and what is behind the kept step is
// written or carried, never lost.
func TestWriteCarrierBehindSequence(t *testing.T) {
	const two = "sequence by h [any where a == 1] [any where a == 2]\n"
	for _, before := range []string{"", "| head 5\n"} {
		for _, kept := range []struct{ reason, name, text string }{
			{"not-mapped", "sort", "sort 0 x"}, {"not-mapped", "eventstats", "eventstats count as n"}, {"not-mapped", "map", `map search="x"`},
			{"no-equivalent", "table", "table h duration"}, {"not-mapped", "head", "head 3"}, {"unreadable", "unknown-command", "unknowncmd z"},
			{"display", "fieldformat", "fieldformat n=tostring(n)"}, {"not-mapped", "dedup", "dedup h"},
		} {
			carrier := "// NOT TRANSLATED (spl, " + kept.reason + ", " + kept.name + "): no translation rule for this step yet.\n// > " + kept.text + "\n"
			if kept.reason == "display" {
				carrier = "// DISPLAY ONLY (spl, " + kept.name + "): it only changes how results are shown.\n// > " + kept.text + "\n"
			}
			for _, steps := range [][]string{nil, {"count"}, {"count", "head 2"}, {"head 2"}, {"tail 2"}, {"sort a", "head 2"}, {"head 2", "count"}} {
				q := two + before + carrier
				for _, step := range steps {
					q += "| " + step + "\n"
				}
				out := translate.Translate(plan.EQL, plan.SPL, q, nil)
				if out.SelfCheck != "" || !strings.Contains(out.Text, "| transaction h ") || !strings.Contains(out.Text, kept.text) {
					t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
					continue
				}
				// A limit that takes other rows than the source's is not written.
				_, rest, _ := strings.Cut(out.Text, kept.text)
				for i, step := range steps {
					carried := false
					for _, c := range out.Carried {
						carried = carried || strings.Contains(c.Text, step)
					}
					live := strings.Contains(rest, "\n| "+strings.Replace(step, "count", "stats count", 1))
					if carried == live || live && !(kept.reason == "unreadable" && slices.Contains(steps[:i+1], "count")) {
						t.Errorf("%s: %s carried %v, written %v\n%s", q, step, carried, live, out.Text)
					}
				}
			}
		}
	}
}

// TestWriteExpandedTail checks that SPL's tail behind an expansion is written
// back as it stands, and that a top of Kusto there, which names the order of a
// column, is not written as tail.
func TestWriteExpandedTail(t *testing.T) {
	for _, q := range []string{
		"index=a | sort 0 c | mvexpand m | tail 2", "index=a | mvexpand m | tail 2", "index=a | mvexpand m | where m>1 | tail 2 | head 1",
		"index=a | sort 0 c | mvexpand m | eval c=0 | tail 2", "index=a | sort 0 c | mvexpand m | tail 2 | sort 0 c",
	} {
		out := translate.Translate(plan.SPL, plan.SPL, q, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, "| tail 2") || out.Agreement == translate.Differs {
			t.Errorf("%s: self-check %q, %s\n%s", q, out.SelfCheck, out.Difference, out.Text)
		}
		if out := translate.Translate(plan.SPL, plan.KQL, q, nil); out.SelfCheck != "" || out.Text == "" || out.Fidelity == "exact" {
			t.Errorf("%s into KQL: %s, self-check %q\n%s", q, out.Fidelity, out.SelfCheck, out.Text)
		}
	}
	for _, q := range []string{"T | sort by c asc | mv-expand m | top 2 by c desc", "T | mv-expand m | top 2 by TimeGenerated asc"} {
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || out.Text == "" || strings.Contains(out.Text, "| tail") {
			t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
		}
	}
}

// TestWriteExpandedOrder checks the steps that read the order behind an
// expansion: SPL reads the events in search order and the items of each in
// their own order, so an order by the time behind the expansion is another one
// and is written.
func TestWriteExpandedOrder(t *testing.T) {
	for _, step := range []string{
		"head 2", "dedup h", "streamstats count", "streamstats count | tail 2", "dedup x | tail 2", "head 5 | tail 2", "eval _time=0 | head 2",
		"mvexpand n | head 2", "stats list(m) by h", "reverse", "reverse | head 1", "head 3 | reverse",
	} {
		q := "index=a | mvexpand m | " + step
		out := translate.Translate(plan.SPL, plan.SPL, q, nil)
		if out.SelfCheck != "" || out.Text == "" || out.Agreement == translate.Differs {
			t.Errorf("%s: self-check %q, %s\n%s", q, out.SelfCheck, out.Difference, out.Text)
		}
		out = translate.Translate(plan.SPL, plan.KQL, q, nil)
		if out.SelfCheck != "" || out.Text == "" || strings.Contains(step, "reverse") && out.Fidelity != "partial" {
			t.Errorf("%s into KQL: %s, self-check %q\n%s", q, out.Fidelity, out.SelfCheck, out.Text)
		}
	}
	for q, want := range map[string]string{
		"T | mv-expand m | sort by TimeGenerated desc | extend n = row_number()": "| mvexpand m\n| sort 0 -_time\n| streamstats count AS n",
		"T | sort by TimeGenerated desc | mv-expand m | extend n = row_number()": "| mvexpand m\n| streamstats count AS n",
		"T | mv-expand m | top 2 by TimeGenerated desc":                          "| mvexpand m\n| sort 2 -_time",
		"T | sort by TimeGenerated desc | mv-expand m | take 2":                  "| mvexpand m\n| head 2",
		"T | mv-expand m | summarize arg_max(TimeGenerated, *) by h":             "| dedup h",
		"T | mv-expand m | take 2":                                               "| mvexpand m\n| head 2",
	} {
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, want) || out.Agreement == translate.Differs {
			t.Errorf("%s: self-check %q, %s, want %s\n%s", q, out.SelfCheck, out.Difference, want, out.Text)
		}
	}
}

// TestWriteExpandedOrderPlace checks a sort by the time that does not stand
// where SPL's own reading of the text has it: it is written.
func TestWriteExpandedOrderPlace(t *testing.T) {
	q := "T | sort by TimeGenerated desc | extend z = 1 | mv-expand m | take 2"
	out := translate.Translate(plan.KQL, plan.SPL, q, nil)
	if want := "| sort 0 -_time\n| eval z=1\n| mvexpand m\n| head 2"; out.SelfCheck != "" || out.Agreement == translate.Differs || !strings.Contains(out.Text, want) {
		t.Errorf("self-check %q, %s\n%s", out.SelfCheck, out.Difference, out.Text)
	}
}

// home sends an SPL query to another language and back.
func home(t *testing.T, mid, q string) translate.Outcome {
	t.Helper()
	out := translate.Translate(plan.SPL, mid, q, nil)
	if out.SelfCheck != "" || out.Text == "" {
		t.Errorf("%s into %s: self-check %q", q, mid, out.SelfCheck)
	}
	return translate.Translate(mid, plan.SPL, out.Text, nil)
}

// TestWriteOwnStepsHome checks that a step of SPL which another language keeps
// as text comes home: the text written for it is the one written again once it
// was read.
func TestWriteOwnStepsHome(t *testing.T) {
	for _, mid := range []string{plan.KQL, plan.EQL} {
		for _, before := range []string{"", "mvexpand m | ", "table h m x | mvexpand m | ", "sort 0 c | mvexpand m | "} {
			for _, step := range []string{
				"tail 2", "stats first(m)", "stats first(m) as f by h", "stats list(m) by h", "accum x", "streamstats count", "streamstats sum(x) as x",
				"streamstats count | tail 2", "accum x | tail 2", "tail 2 | accum x", "eval z=x+1 | where z>3", "rename x as y | table y", "timechart count by h",
				"stats count by h | where count>3", "unknowncmd z | accum x", "addtotals | accum x",
			} {
				q := "index=a a=1 | " + before + step
				if out := home(t, mid, q); out.SelfCheck != "" || out.Text == "" {
					t.Errorf("%s through %s: self-check %q", q, mid, out.SelfCheck)
				}
			}
		}
	}
	// What comes home is the same query.
	for q, want := range map[string]string{
		"index=a a=1 | mvexpand m | tail 2":         "| mvexpand m\n| tail 2",
		"index=a a=1 | mvexpand m | accum x":        "| mvexpand m\n| accum x",
		"index=a a=1 | mvexpand m | stats first(m)": "| mvexpand m\n| stats first(m)",
	} {
		if out := home(t, plan.EQL, q); !strings.HasSuffix(out.Text, want) {
			t.Errorf("%s: want %s\n%s", q, want, out.Text)
		}
	}
}

// TestWriteOwnStepsNamed checks that a kept step written in other words is
// still named beside the result.
func TestWriteOwnStepsNamed(t *testing.T) {
	out := home(t, plan.EQL, "index=a a=1 | mvexpand m | streamstats sum(x) as x")
	named := 0
	for _, c := range out.Carried {
		if c.Text == "streamstats sum(x) as x" {
			named++
		}
	}
	if named != 1 || out.Fidelity == "partial" {
		t.Errorf("named %d times, %s\n%s", named, out.Fidelity, out.Text)
	}
}

// TestWriteSortNotStatedAgain checks a sort by the time that SPL's reader does
// not state by itself: behind head, whose rows are ordered already, and in
// front of head 0, which asks for no order.
func TestWriteSortNotStatedAgain(t *testing.T) {
	for q, want := range map[string]string{
		"T | take 7 | sort by TimeGenerated desc | mv-expand m | take 2":                "| head 7\n| sort 0 -_time\n| mvexpand m\n| head 2",
		"T | sort by TimeGenerated desc | mv-expand m | take 0":                         "| sort 0 -_time\n| mvexpand m\n| head 0",
		"T | take 7 | sort by TimeGenerated desc | extend n = row_number()":             "| head 7\n| sort 0 -_time\n| streamstats count AS n",
		"T | sort by TimeGenerated desc | mv-expand m | take 2":                         "INDEX\n| mvexpand m\n| head 2",
		"T | sort by TimeGenerated desc | extend n = row_number()":                      "INDEX\n| streamstats count AS n",
		"T | take 0 | sort by TimeGenerated desc | extend n = row_number()":             "| head 0\n| streamstats count AS n",
		"T | take 7 | where a == 1 | sort by TimeGenerated desc | mv-expand m | take 2": "| sort 0 -_time\n| mvexpand m\n| head 2",
	} {
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || out.Agreement == translate.Differs || !strings.Contains(out.Text, want) {
			t.Errorf("%s: self-check %q, %s, want %s\n%s", q, out.SelfCheck, out.Difference, want, out.Text)
		}
	}
}

// TestWriteTwoSubsearches checks two tests of one field over the results of two
// sub-queries. "The subsearch is in square brackets and is run first"; each
// stays, with its own placeholder.
// (https://help.splunk.com/en/splunk-enterprise/search/search-manual/9.4/subsearches/about-subsearches)
func TestWriteTwoSubsearches(t *testing.T) {
	for _, op := range []string{"or", "and"} {
		for _, test := range []string{"has_any", "in", "in~"} {
			for _, third := range []string{"", " " + op + " RemoteUrl " + test + " ((W | project Domain))", " " + op + " a == 1"} {
				q := "T | where RemoteUrl " + test + " ((U | project Domain)) " + op + " RemoteUrl " + test + " ((V | project Domain))" + third
				out := translate.Translate(plan.KQL, plan.SPL, q, nil)
				if out.SelfCheck != "" || !strings.Contains(out.Text, "[search index=YOUR_INDEX_2 ") || !strings.Contains(out.Text, "[search index=YOUR_INDEX_3 ") {
					t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
				}
			}
		}
	}
	// The same sub-query twice is one test.
	if out := translate.Translate(plan.KQL, plan.SPL, "T | where a in ((U | project b)) or a in ((U | project b))", nil); out.SelfCheck != "" || out.Text == "" {
		t.Errorf("one sub-query: self-check %q\n%s", out.SelfCheck, out.Text)
	}
}

// TestWriteUniqueJoinOrder checks Kusto's default join behind a sort: the
// deduplication "keeps only the first record" and the join "randomly selected
// the first key that appears in t1"
// (https://learn.microsoft.com/en-us/kusto/query/join-innerunique); dedup
// "retains" "only the first occurring event" in search order
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/dedup).
func TestWriteUniqueJoinOrder(t *testing.T) {
	for _, before := range []string{"", "| where a == 1 ", "| mv-expand m ", "| extend z = 1 ", "| take 5 ", "| project h, TimeGenerated "} {
		for _, key := range []string{"TimeGenerated desc", "TimeGenerated asc", "c desc"} {
			for _, q := range []string{
				"T | sort by " + key + " " + before + "| join kind=innerunique U on h", "T " + before + "| sort by " + key + " | join U on h",
				"T | sort by " + key + " " + before + "| join kind=innerunique (U | mv-expand z) on h | sort by TimeGenerated desc | join V on h",
			} {
				out := translate.Translate(plan.KQL, plan.SPL, q, nil)
				if out.SelfCheck != "" || !strings.Contains(out.Text, "| dedup h\n") {
					t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
				}
			}
		}
	}
}

// TestWriteOrderSetAgain checks that a sort behind a step kept as text sets the
// order anew, and that a reversed order is written as reverse, which "reverses
// the order of the results".
func TestWriteOrderSetAgain(t *testing.T) {
	for _, q := range []string{
		"index=a | unknowncmd z | sort 0 x | tail 2", "index=a | unknowncmd | sort x | tail", "index=a | unknowncmd | sort 0 x | head 2 | dedup h",
		"index=a | sort 0 c | reverse | tail 2", "index=a | sort 0 c | where b=1 | reverse | tail 2", "index=a | sort 0 - c, d | reverse | head 2 | dedup h",
		"index=a | sort 0 c | reverse | table h", "index=a | unknowncmd | sort 0 x | unknowncmd | tail 2", "index=a | reverse | tail 2",
	} {
		for _, target := range []string{plan.SPL, plan.KQL} {
			if out := translate.Translate(plan.SPL, target, q, nil); out.SelfCheck != "" || out.Text == "" {
				t.Errorf("%s into %s: self-check %q\n%s", q, target, out.SelfCheck, out.Text)
			}
		}
	}
}

// TestWriteCarriedBehindLimitedSequence checks steps kept as text behind a
// limit on an EQL sequence.
func TestWriteCarriedBehindLimitedSequence(t *testing.T) {
	for _, limit := range []string{"", "| head 3\n", "| tail 3\n", "| head 3\n| tail 2\n"} {
		for _, kept := range [][]string{{"reverse"}, {"reverse", "head 2"}, {"reverse", "stats count"}, {"stats count", "where x>1"}, {"stats count", "stats count by h"}, {"tail 2"}, {"dedup h", "reverse"}, {"sort 0 x", "tail 2"}} {
			for _, end := range []string{"", "| head 2\n", "| count\n"} {
				q := "sequence by h [any where a == 1] [any where a == 2]\n" + limit
				for _, step := range kept {
					q += "// NOT TRANSLATED (spl, not-mapped, x): no translation rule for this step yet.\n// > " + step + "\n"
				}
				q += end
				out := translate.Translate(plan.EQL, plan.SPL, q, nil)
				if out.SelfCheck != "" || !strings.Contains(out.Text, "| transaction h ") {
					t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
				}
			}
		}
	}
}

// TestWriteSequenceOwnKeys checks a sequence whose steps name their join keys
// themselves: "Use the by keyword in a sequence query to only match events that
// share the same values, even if those values are in different fields. These
// shared values are called join keys", "a join key must be a non-null field
// value"
// (https://www.elastic.co/guide/en/elasticsearch/reference/8.17/eql-syntax.html).
// transaction groups by fields of one name, so an event gets a row per step it
// fits, with the key it has there: mvexpand "expands the values of a multivalue
// field into separate events, one event for each value in the
// multivalue field"
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/mvexpand).
func TestWriteSequenceOwnKeys(t *testing.T) {
	for q, want := range map[string]string{
		`sequence by h with maxspan=30s [any where a == 1] by x [any where a == 2] by y`: `
| where (a = 1) OR (a = 2)
| eval sequence_key=mvdedup(mvappend(if(a = 1, x, null()), if(a = 2, y, null())))
| mvexpand sequence_key
| search h=* sequence_key=*
| transaction h sequence_key startswith=eval((a = 1) AND sequence_key=x) endswith=eval((a = 2) AND sequence_key=y) maxspan=30s
| where eventcount>1`,
		`sequence [any where a == 1] by p.id [any where a == 2] by p.parent.id | head 3`: `
| where (a = 1) OR (a = 2)
| eval sequence_key=mvdedup(mvappend(if(a = 1, 'p.id', null()), if(a = 2, 'p.parent.id', null())))
| mvexpand sequence_key
| search sequence_key=*
| transaction sequence_key startswith=eval((a = 1) AND sequence_key='p.id') endswith=eval((a = 2) AND sequence_key='p.parent.id')
| where eventcount>1
| eval sequence_end=_time + duration
| sort 0 sequence_end
| head 3
| fields - sequence_end`,
		`sequence with maxspan=1m [any where a == 1 and b == 2] by h, x [any where a == 2 or c == 3] by k, y`: `
| where (a = 1 AND b = 2) OR (a = 2 OR c = 3)
| eval sequence_key=mvdedup(mvappend(if(a = 1 AND b = 2, h."|".x, null()), if(a = 2 OR c = 3, k."|".y, null())))
| mvexpand sequence_key
| search sequence_key=*
| transaction sequence_key startswith=eval((a = 1 AND b = 2) AND sequence_key=h."|".x) endswith=eval((a = 2 OR c = 3) AND sequence_key=k."|".y) maxspan=1m
| where eventcount>1`,
	} {
		out := translate.Translate(plan.EQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || !strings.HasSuffix(out.Text, want) || out.Agreement != translate.Same || out.Fidelity != "notes" {
			t.Errorf("%s: %s, self-check %q, %s\n%s", q, out.Fidelity, out.SelfCheck, out.Difference, out.Text)
		}
	}
}

// TestWriteSequenceMissingEnd checks a last step that must not happen: "events
// in a timespan-constrained sequence that do not meet a given condition", such
// as "logon events that are not followed within 5 seconds by a logoff event"
// (same page). Search lists the latest events first, so streamstats without the
// current event has seen the later ones. The package writes an OR filter without
// parentheses around its tests (testdata/write.txt: "where code = 1 OR _time >
// relative_time(now(), \"-30d\")").
func TestWriteSequenceMissingEnd(t *testing.T) {
	for q, want := range map[string]string{
		`sequence by h with maxspan=5m [any where a == 1] ![any where a == 2]`: ` h=*
| where a = 1 OR a = 2
| eval sequence_next=if(a = 2, _time, null())
| streamstats current=f last(sequence_next) AS sequence_next BY h
| where a = 1 AND (isnull(sequence_next) OR sequence_next - _time > 300)`,
		`sequence with maxspan=1m [any where a == 1] ![any where a == 2]`: ` a=1 OR a=2
| eval sequence_next=if(a = 2, _time, null())
| streamstats current=f last(sequence_next) AS sequence_next
| where a = 1 AND (isnull(sequence_next) OR sequence_next - _time > 60)`,
	} {
		out := translate.Translate(plan.EQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || !strings.HasSuffix(out.Text, want) || out.Fidelity != "notes" {
			t.Errorf("%s: %s, self-check %q\n%s", q, out.Fidelity, out.SelfCheck, out.Text)
		}
	}
}

// TestWriteSample checks "a chronologically unordered series of events" that
// "share the same value for one or more fields" (same page): one row per key
// under which each test has an event, as one sample is returned per key. The
// package writes an OR filter without parentheses around its tests
// (testdata/write.txt: "where code = 1 OR _time > relative_time(now(), \"-30d\")").
func TestWriteSample(t *testing.T) {
	q := `sample by h, i [any where a == 1] [any where a == 2] [any where b == 3]`
	want := ` h=* i=*
| where a = 1 OR a = 2 OR b = 3
| stats count(eval(a = 1)) AS sample_step1, count(eval(a = 2)) AS sample_step2, count(eval(b = 3)) AS sample_step3 BY h i
| where sample_step1 > 0 AND sample_step2 > 0 AND sample_step3 > 0`
	out := translate.Translate(plan.EQL, plan.SPL, q, nil)
	if out.SelfCheck != "" || !strings.HasSuffix(out.Text, want) || out.Fidelity != "notes" {
		t.Errorf("%s, self-check %q\n%s", out.Fidelity, out.SelfCheck, out.Text)
	}
}

// writtenFromKQL checks the last lines of what KQL steps are written as.
func writtenFromKQL(t *testing.T, cases map[string]string) {
	t.Helper()
	for q, want := range cases {
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || !strings.HasSuffix(out.Text, want) || out.Fidelity == "partial" {
			t.Errorf("%s: %s, self-check %q\nwant %s\n%s", q, out.Fidelity, out.SelfCheck, want, out.Text)
		}
	}
}

// TestWriteSubsearchBesideTest checks a subsearch joined by OR with a test the
// search command cannot say. Only search takes a subsearch
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/search),
// and only eval and where take a regular expression by match(), so the test is
// computed first and searched for by its result. The package brackets the OR
// inside a search with other terms (testdata/write.txt: "where f = \"true\" AND
// (isnull(f) OR f != \"false\")").
func TestWriteSubsearchBesideTest(t *testing.T) {
	writtenFromKQL(t, map[string]string{
		`T | where a in ((U | where z == 1 | project b)) or c matches regex "^x.*y$"`: `
| eval match_value=if(match(c, "^x.*y$"), 1, 0)
| search [search index=YOUR_INDEX_2 z=1 | table b | rename b AS a] OR match_value=1
| fields - match_value`,
		`T | where d == 3 and (a in ((U | project a)) or tolower(c) == d or b == 2)`: `
| eval match_value=if(lower(c) = d, 1, 0)
| search d=3 ([search index=YOUR_INDEX_2 | table a] OR match_value=1 OR b=2)
| fields - match_value`,
	})
}

// TestWritePickPerSpan checks arg_max per span of the event time: "returns a row
// in the table that maximizes the specified expression"
// (https://learn.microsoft.com/en-us/kusto/query/arg-max-aggregation-function),
// one per span. bin writes the span to a field of its own by "<field> [AS
// <newfield>]"
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/bin),
// and the events of a search come latest first, so dedup keeps the latest.
func TestWritePickPerSpan(t *testing.T) {
	writtenFromKQL(t, map[string]string{
		`T | summarize n = count(), arg_max(TimeGenerated, *) by bin(TimeGenerated, 5m)`: `
| bin span=5m _time AS time_span
| eventstats count AS n BY time_span
| dedup time_span
| eval _time=time_span
| fields - time_span`,
		`T | where isnotempty(a) | summarize arg_max(TimeGenerated, *) by a, bin(TimeGenerated, 15m)`: `
| bin span=15m _time AS time_span
| dedup a time_span
| eval _time=time_span
| fields - time_span`,
	})
}

// TestWriteFullOuterJoin checks "All records from both tables with unmatched
// cells populated with null"
// (https://learn.microsoft.com/en-us/kusto/query/join-fullouter). join has
// "type=(inner | outer | left)", "Use either outer or left to specify a left
// outer join", so the rows only the right side has are added by append, which "appends the
// results of a subsearch to the current results".
func TestWriteFullOuterJoin(t *testing.T) {
	writtenFromKQL(t, map[string]string{
		`T | project a, b | join kind=fullouter (U | project a, c) on a`: `
| join type=left max=0 a [search index=YOUR_INDEX_2 | table a c]
| append [search index=YOUR_INDEX_2 | table a c | join type=left a [search index=YOUR_INDEX_1 | table a b | eval matched=1 | table a matched] | where isnull(matched) | fields - matched]`,
		`T | project a, b | join kind=fullouter (U | project d, c) on $left.a == $right.d`: `
| join type=left max=0 a [search index=YOUR_INDEX_2 | table d c | eval a=d]
| append [search index=YOUR_INDEX_2 | table d c | eval a=d | join type=left a [search index=YOUR_INDEX_1 | table a b | eval matched=1 | table a matched] | where isnull(matched) | fields - matched a]`,
	})
}

// TestWriteMatchesOfValue checks extract_all over a computed text, with one
// group chosen by number or name, and one of its matches: "If number of
// captureGroups is 1: The returned array has a single dimension of matched
// values", "Named capture groups are allowed as well"
// (https://learn.microsoft.com/en-us/kusto/query/extract-all-function). rex
// reads a field, and with max_match=0 "unlimited matches" make "multivalued
// fields"
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/rex).
func TestWriteMatchesOfValue(t *testing.T) {
	writtenFromKQL(t, map[string]string{
		`T | extend l = extract_all(@"(a)([a-z]+)x", dynamic([2]), tolower(f))`: `
| eval match_text=lower(f)
| rex field=match_text max_match=0 "(a)(?<l>[a-z]+)x"
| fields - match_text`,
		`T | extend l = tostring(extract_all(@"(a)?(?P<ip>[a-z]+)x", dynamic(["ip"]), f)[0])`: `
| rex field=f max_match=0 "(a)?(?<matches>[a-z]+)x"
| eval l=tostring(mvindex(matches, 0))
| fields - matches`,
	})
}

// TestWritePrevInValue checks prev() inside an expression: the value of a column
// in the row at "the offset to go back in rows. The default is 1"
// (https://learn.microsoft.com/en-us/kusto/query/prev-function), which
// streamstats gives with "current=f", "the field value from the previous event",
// and a window of one. The package writes Kusto's != with null guards
// (testdata/write.txt: "where f = \"true\" AND (isnull(f) OR f != \"false\")").
func TestWritePrevInValue(t *testing.T) {
	writtenFromKQL(t, map[string]string{
		`T | sort by a asc nulls last | extend d = iif(prev(b) != b, 0, prev(c, 1))`: `
| streamstats current=f window=1 last(b) AS prev_b
| streamstats current=f window=1 last(c) AS prev_c
| eval d=if(isnull(b) OR isnull(prev_b) OR prev_b != b, 0, prev_c)
| fields - prev_b prev_c`,
		`T | sort by a asc nulls last | where b == prev(b, 1)`: `
| streamstats current=f window=1 last(b) AS prev_b
| where b = prev_b
| fields - prev_b`,
	})
}

// TestWriteXMLMember checks members of parse_xml, where o.e["#text"] is the text
// of an element, o.e["@name"] an attribute and o.e.a[0] the first of several
// (https://learn.microsoft.com/en-us/kusto/query/parse-xml-function). spath()
// "extracts information from the structured data formats XML and JSON"; "In XML,
// this same path [product.desc{3}] refers to the third desc child of product",
// so positions count from one, and an attribute is named "with an @ symbol"
// (https://help.splunk.com/en/splunk-enterprise/spl-search-reference/9.4/search-commands/spath).
// The spath command takes input, output and path: "spath [input=<field>]
// [output=<field>] [path=<datapath> | <datapath>]"; "To extract the attribute
// of the 4th locDesc (ca), use: ... | spath path=vendorProductSet.product.desc.locDesc{4}{@locale}".
func TestWriteXMLMember(t *testing.T) {
	writtenFromKQL(t, map[string]string{
		`T | extend p = parse_xml(E) | extend s = tostring(p.EventData.Data[4]["#text"])`: `
| eval p=E
| eval s=tostring(spath(p, "EventData.Data{5}"))`,
		`T | extend s = tostring(parse_xml(E).a.b["@Name"])`: `
| eval s=tostring(spath(E, "a.b{@Name}"))`,
		`T | extend p = parse_xml(E).Event.EventData.Data | extend s = tostring(p[0])`: `
| spath input=E path="Event.EventData.Data" output=p
| eval s=tostring(mvindex(p, 0))`,
		// The member of a field is written with the spath command, which reads
		// the XML attribute path back.
		`T | extend s = parse_xml(E).a.b["@Name"]`: `
| spath input=E path="a.b{@Name}" output=s`,
		`T | extend s = parse_xml(E).a["@Name"]`: `
| spath input=E path="a{@Name}" output=s`,
		`T | extend s = parse_xml(E).a.b[0]["@Name"]`: `
| spath input=E path="a.b{1}{@Name}" output=s`,
	})
	// An element expanded to rows keeps its attributes only as XML.
	if out := translate.Translate(plan.KQL, plan.SPL, `T | mv-expand d = parse_xml(E).a.b | extend n = d["@Name"]`, nil); out.Fidelity != "partial" {
		t.Errorf("%s\n%s", out.Fidelity, out.Text)
	}
}

// TestWriteURLMembers checks the members of parse_url: "Scheme, Host, Port,
// Path, Username, Password, Query Parameters, Fragment"
// (https://learn.microsoft.com/en-us/kusto/query/parse-url-function), and of
// parse_path: "Scheme, RootPath, DirectoryPath, DirectoryName, Filename,
// Extension, AlternateDataStreamName"
// (https://learn.microsoft.com/en-us/kusto/query/parse-path-function). A member
// that is not among them has no value.
func TestWriteURLMembers(t *testing.T) {
	writtenFromKQL(t, map[string]string{
		`T | extend q = tostring(parse_url(u).Query)`: `
| eval q=tostring(null())`,
		`T | extend q = tostring(parse_path(u).filename)`: `
| eval q=tostring(null())`,
		`T | extend q = tostring(parse_url(u).Fragment)`: `
| eval q=tostring(if(match(u, "^[A-Za-z][A-Za-z0-9+.\\-]*://[^#]*#([\\s\\S]*)"), replace(u, "^[A-Za-z][A-Za-z0-9+.\\-]*://[^#]*#([\\s\\S]*)[\\s\\S]*$", "\\1"), null()))`,
	})
}

// TestWriteTermsOfJoinedLists checks has_any over lists put together:
// array_concat "concatenates many dynamic arrays to a single array"
// (https://learn.microsoft.com/en-us/kusto/query/array-concat-function), so the
// test is the one over all their values.
func TestWriteTermsOfJoinedLists(t *testing.T) {
	one := translate.Translate(plan.KQL, plan.SPL, `T | where a has_any ("x", "y", "z")`, nil)
	both := translate.Translate(plan.KQL, plan.SPL, `T | where a has_any (array_concat(dynamic(["x", "y"]), dynamic(["z"])))`, nil)
	last := func(s string) string { return s[strings.LastIndex(s, "search index"):] }
	if both.Fidelity == "partial" || both.SelfCheck != "" || last(both.Text) != last(one.Text) {
		t.Errorf("%s, self-check %q\nwant %s\n%s", both.Fidelity, both.SelfCheck, one.Text, both.Text)
	}
}

// TestWriteAntiJoinInAntiJoin checks a leftanti whose right side holds another
// one: both are written with a mark, and both read back as the anti join.
func TestWriteAntiJoinInAntiJoin(t *testing.T) {
	out := translate.Translate(plan.KQL, plan.SPL,
		`T | join kind=leftanti (U | join kind=leftanti (V | where a == 1) on k | where c == 2) on k`, nil)
	if out.SelfCheck != "" || out.Agreement != translate.Same || strings.Count(out.Text, "where isnull(matched)") != 2 {
		t.Errorf("%s, self-check %q, %s\n%s", out.Fidelity, out.SelfCheck, out.Difference, out.Text)
	}
}
