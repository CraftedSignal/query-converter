package converter

import (
	"reflect"
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// The public entry point:
//
//  1. The total translation answers every request that the checks of the
//     input do not settle, also the ones the proven subset translates: the
//     proven subset drops the lines of a rule that are not query, and what it
//     writes for some constructs is another query (see the read-back numbers
//     in the evidence). Ways to fail: the proven subset still answers; the
//     answer is not the translation that is returned beside it; Convert and
//     ConvertWith(Total) differ.
//  2. What the proven subset refuses is no "unsupported": the answer is a
//     partial result in which every part of the source is present.
//  3. Requests the checks of the input settle for good (empty, unknown
//     language, over the size limit) keep their answer.
//  4. ConvertWith(TotalOnly) is the total translation with nothing of the
//     proven subset but the checks of the input; ConvertWith(ProvenFirst) is
//     the order before point 1, kept to measure one engine against the
//     other. Ways it can go wrong: the proven tier answers after all; a
//     check of the input that needs no parse is skipped (an oversized text
//     reaches the translation); the translation returned is not the one the
//     answer was made from, or one is returned for an answer that is no
//     translation.
//  5. Only the checks of the input settle a request with a resource limit.
//     The proven tier's own parser also gives up with one: the pinned SPL
//     parser stops after a number of syntax errors, which lines of prose
//     above a search reach. That is no limit of the input, and the total
//     translation, which keeps such lines as comments, must still answer.
//  6. A partial result may be reported exactly when the shared completeness
//     check accepts the source: the report collector runs that same check
//     again and refuses what it does not accept. Ways to fail: reportable
//     for a source the collector refuses; not reportable for one it takes;
//     reportable without the check (TotalOnly).
//  7. A source whose own names contradict each other (the completeness check
//     says "invalid-source") is still translated, the answer repeats that
//     complaint word for word, and it is never graded exact: what such a
//     query means is not defined. A source that only the pinned parser
//     cannot read whole ("incomplete-source") is graded as it is translated:
//     that parser not reading a query is no fault of the query. Ways to
//     fail: the invalid source is refused; it is graded exact; the complaint
//     is missing or reworded; it comes for a valid source; a complaint of
//     the parser alone lowers a grade or shows up as a problem of the query.

func TestTotalTranslationAnswers(t *testing.T) {
	request := Request{ID: 7, Source: "kql", Target: "spl", Query: `T | where User == "admin"`}
	if old := convertProven(request); old.Status != "warning" || old.Output == "" {
		t.Fatalf("fixture is not a query the proven subset translates: %+v", old)
	}
	got, out := ConvertWith(request, Total)
	if got.Tier != 2 || got.ID != 7 || got.Status != "success" || got.Fidelity != translate.Exact {
		t.Errorf("tier %d status %q fidelity %q, want 2 success exact", got.Tier, got.Status, got.Fidelity)
	}
	if out == nil || out.Text != got.Output || !strings.Contains(got.Output, `where User = "admin"`) {
		t.Errorf("output %q with translation %+v; want the translation behind the answer, with the test in it", got.Output, out)
	}
	// The table the source reads is kept; the proven subset dropped it.
	table := false
	for _, c := range got.Carried {
		table = table || c.Text == "T" && c.Reason == string(plan.DataSource)
	}
	if !table {
		t.Errorf("the source's table is not kept: %+v", got.Carried)
	}
	if !reflect.DeepEqual(got, Convert(request)) {
		t.Errorf("Convert is not ConvertWith(Total):\n%+v\n%+v", Convert(request), got)
	}
}

func TestProvenFirstIsTheOldOrder(t *testing.T) {
	request := Request{ID: 7, Source: "kql", Target: "spl", Query: `T | where User == "admin"`}
	old := convertProven(request)
	now, none := ConvertWith(request, ProvenFirst)
	if old.Status != "warning" || old.Output == "" {
		t.Fatalf("fixture is not a proven translation: %+v", old)
	}
	if now.Output != old.Output || now.Status != old.Status || len(now.Diagnostics) != len(old.Diagnostics) || none != nil {
		t.Errorf("proven output changed:\n old %q\n now %q (translation %v)", old.Output, now.Output, none)
	}
	if now.Tier != 1 || now.Fidelity != "exact" {
		t.Errorf("tier and fidelity: got %d %q, want 1 exact", now.Tier, now.Fidelity)
	}
}

func TestPartialResultIsReportableWhenTheSourceIsComplete(t *testing.T) {
	cases := []struct{ name, source, target, query string }{
		{"a complete source", "spl", "kql", "index=main sourcetype=WinEventLog:Security EventCode=4688\n| transaction host maxspan=5m\n| where duration > 60"},
		{"a source the pinned parser does not read whole", "kql", "eql", "let base = materialize(T | where a == 1);\nbase | evaluate bag_unpack(d)"},
		{"a source that contradicts itself", "kql", "eql", "let n=1; let n=2; T | where x==n | summarize count() by x"},
	}
	accepted := map[bool]int{}
	for _, c := range cases {
		request := Request{Source: c.source, Target: c.target, Query: c.query}
		complete, _ := CheckCompleteness(c.source, c.query)
		accepted[complete]++
		got := Convert(request)
		if got.Status != "partial" {
			t.Fatalf("%s: fixture is no partial result: status %q", c.name, got.Status)
		}
		if got.Reportable != complete {
			t.Errorf("%s: reportable %v, but the completeness check says %v", c.name, got.Reportable, complete)
		}
		if alone, _ := ConvertWith(request, TotalOnly); alone.Status != "partial" || alone.Reportable {
			t.Errorf("%s: total only: status %q reportable %v, want partial and never reportable", c.name, alone.Status, alone.Reportable)
		}
	}
	if accepted[true] != 1 || accepted[false] != 2 {
		t.Fatalf("fixtures: the check accepts %d and refuses %d, want 1 and 2", accepted[true], accepted[false])
	}
}

func TestInvalidSourceIsTranslatedAndSaysSo(t *testing.T) {
	said := func(r Response, code string) (message string, n int) {
		for _, d := range r.Diagnostics {
			if d.Code == code {
				message, n = d.Message, n+1
			}
		}
		return message, n
	}
	for _, query := range []string{`let n=1; let n=2; T | where x==n`, `Events | project a | extend b=c`} {
		request := Request{Source: "kql", Target: "spl", Query: query}
		complete, problems := CheckCompleteness("kql", query)
		if complete || len(problems) != 1 || problems[0].Code != "invalid-source" {
			t.Fatalf("fixture %q: the check says %v %+v, want invalid-source", query, complete, problems)
		}
		got := Convert(request)
		if got.Status != "warning" || got.Fidelity != translate.Notes || got.Output == "" || got.Reportable {
			t.Errorf("%q: status %q fidelity %q output %q reportable %v; want a translation graded notes, not reportable", query, got.Status, got.Fidelity, got.Output, got.Reportable)
		}
		if message, n := said(got, "invalid-source"); n != 1 || message != problems[0].Message {
			t.Errorf("%q: %d complaint(s) %q, want the check's own once: %q", query, n, message, problems[0].Message)
		}
		noted := 0
		for _, n := range got.Notes {
			if n.Code == "invalid-source" && n.Message == problems[0].Message {
				noted++
			}
		}
		if noted != 1 {
			t.Errorf("%q: the complaint is in %d notes, want 1: %+v", query, noted, got.Notes)
		}
	}

	// The same language on both sides: the text comes back as it is, and
	// what the parser says of it comes with it.
	for _, query := range []string{`let n=1; let n=2; T | where x==n`, `Events | project a | extend b=c`} {
		_, problems := CheckCompleteness("kql", query)
		got := Convert(Request{Source: "kql", Target: "kql", Query: query})
		if got.Status != "warning" || got.Fidelity != translate.Notes || got.Output != query || got.Reportable {
			t.Errorf("same language, %q: status %q fidelity %q output %q reportable %v; want the text back, graded notes", query, got.Status, got.Fidelity, got.Output, got.Reportable)
		}
		if message, n := said(got, "invalid-source"); n != 1 || message != problems[0].Message {
			t.Errorf("same language, %q: %d complaint(s) %q, want the check's own once", query, n, message)
		}
		if len(got.Notes) != 1 || got.Notes[0].Code != "invalid-source" {
			t.Errorf("same language, %q: notes %+v, want the one complaint", query, got.Notes)
		}
	}
	same := Convert(Request{Source: "kql", Target: "kql", Query: `T | where User == "admin"`})
	if _, n := said(same, "invalid-source"); n != 0 || same.Status != "success" || same.Fidelity != translate.Exact || len(same.Notes) != 0 {
		t.Errorf("same language, a valid source: status %q fidelity %q notes %+v", same.Status, same.Fidelity, same.Notes)
	}

	valid := Convert(Request{Source: "kql", Target: "spl", Query: `T | where User == "admin"`})
	if _, n := said(valid, "invalid-source"); n != 0 || valid.Fidelity != translate.Exact {
		t.Errorf("a valid source: %d complaints, fidelity %q", n, valid.Fidelity)
	}

	// The pinned parser does not read materialize(); the query is a good one.
	query := "let base = materialize(T | where a == 1);\nbase | where b == 2"
	if complete, problems := CheckCompleteness("kql", query); complete || len(problems) != 1 || problems[0].Code != "incomplete-source" {
		t.Fatalf("fixture: the check says %v %+v, want incomplete-source", complete, problems)
	}
	got := Convert(Request{Source: "kql", Target: "spl", Query: query})
	_, invalid := said(got, "invalid-source")
	_, incomplete := said(got, "incomplete-source")
	if got.Status != "success" || got.Fidelity != translate.Exact || invalid+incomplete != 0 {
		t.Errorf("a source only the pinned parser does not read: status %q fidelity %q, %d complaints; want success exact and none", got.Status, got.Fidelity, invalid+incomplete)
	}
}

func TestRefusedQueryGetsEveryPartBack(t *testing.T) {
	query := "index=main sourcetype=WinEventLog:Security EventCode=4688\n| transaction host maxspan=5m\n| where duration > 60"
	for _, target := range []string{"kql", "sigma", "eql", "leql", "fql"} {
		request := Request{Source: "spl", Target: target, Query: query}
		if old := convertProven(request); old.Output != "" {
			t.Fatalf("fixture must be refused by the proven tier for %s", target)
		}
		got := Convert(request)
		if got.Status != "partial" || got.Tier != 2 || got.Fidelity != "partial" {
			t.Errorf("%s: status %q tier %d fidelity %q, want partial 2 partial", target, got.Status, got.Tier, got.Fidelity)
		}
		kept := got.Output
		for _, c := range got.Carried {
			kept += "\n" + c.Text
		}
		for _, part := range []string{"index=main", "sourcetype=WinEventLog:Security", "4688", "transaction host maxspan=5m", "duration", "60"} {
			if !strings.Contains(kept, part) {
				t.Errorf("%s: %q is neither in the output nor in a carried part", target, part)
			}
		}
	}
}

func TestSettledAnswersStay(t *testing.T) {
	if got := Convert(Request{Source: "kql", Target: "spl", Query: "  "}); got.Status != "empty" {
		t.Errorf("empty query: status %q", got.Status)
	}
	if got := Convert(Request{Source: "sql", Target: "spl", Query: "x"}); got.Status != "error" || got.Diagnostics[0].Code != "invalid-language" {
		t.Errorf("unknown language: %+v", got)
	}
	big := Request{Source: "kql", Target: "spl", Query: "T | where a == \"" + strings.Repeat("x", SourceByteLimit("kql")) + "\""}
	if got := Convert(big); got.Status != "error" || got.Diagnostics[0].Code != "resource-limit" || got.Output != "" {
		t.Errorf("oversized query: %+v", got.Diagnostics)
	}
	same := Request{Source: "kql", Target: "kql", Query: `T | where User == "admin"`}
	if got := Convert(same); got.Status != "success" || got.Output != same.Query {
		t.Errorf("same language: %+v", got)
	}
}

func TestParserLimitOfTheProvenTierIsNotFinal(t *testing.T) {
	prose := strings.Repeat("## Tuning: filter out known hosts (`src`) with the `my_filter` macro.\n", 20)
	request := Request{Source: "spl", Target: "kql", Query: prose + "index=main EventCode=4688\n| stats count by host\n"}
	if old := convertProven(request); old.Status != "error" || old.Diagnostics[0].Code != "resource-limit" {
		t.Fatalf("fixture: the proven tier must give up with a resource limit: %+v", old)
	}
	got, out := ConvertWith(request, ProvenFirst)
	if got.Tier != 2 || got.Status == "error" || out == nil {
		t.Fatalf("status %q tier %d (%+v); want the total translation's answer", got.Status, got.Tier, got.Diagnostics)
	}
	for _, part := range []string{"4688", "summarize", "host"} {
		if !strings.Contains(got.Output, part) {
			t.Errorf("%q is not in the translation:\n%s", part, got.Output)
		}
	}
	kept := got.Output
	for _, c := range got.Carried {
		kept += "\n" + c.Text
	}
	if !strings.Contains(kept, "my_filter") {
		t.Errorf("the lines above the search are neither in the output nor carried")
	}
}

func TestTotalOnly(t *testing.T) {
	request := Request{ID: 7, Source: "kql", Target: "spl", Query: `T | where User == "admin"`}
	proven, none := ConvertWith(request, ProvenFirst)
	if proven.Tier != 1 || none != nil {
		t.Errorf("proven first: tier %d, translation %v; want tier 1 and none", proven.Tier, none)
	}
	total, out := ConvertWith(request, TotalOnly)
	if total.Tier != 2 || total.ID != 7 || total.Output == "" || out == nil || out.Text != total.Output {
		t.Errorf("total only: tier %d, output %q, translation %+v; want tier 2 and the translation of the output", total.Tier, total.Output, out)
	}

	refused := Request{Source: "spl", Target: "kql", Query: "index=main | transaction host maxspan=5m"}
	both, behind := ConvertWith(refused, ProvenFirst)
	if both.Tier != 2 || behind == nil || behind.Text != both.Output || len(behind.Carried) != len(both.Carried) {
		t.Errorf("refused by the proven tier: tier %d, translation %+v; want the translation behind the answer", both.Tier, behind)
	}

	settled := map[string]Request{
		"no query":         {Source: "kql", Target: "spl", Query: "  "},
		"unknown language": {Source: "sql", Target: "spl", Query: "x"},
		"oversized":        {Source: "kql", Target: "spl", Query: "T | where a == \"" + strings.Repeat("x", SourceByteLimit("kql")) + "\""},
		"not UTF-8":        {Source: "kql", Target: "spl", Query: "T | where a == \"\xff\""},
	}
	for name, request := range settled {
		got, out := ConvertWith(request, TotalOnly)
		if want := Convert(request); !reflect.DeepEqual(got, want) || out != nil {
			t.Errorf("%s: total only answers %+v with translation %v; want Convert's answer %+v and none", name, got, out, want)
		}
	}
	if got := Convert(settled["not UTF-8"]); got.Status != "error" || got.Diagnostics[0].Code != "invalid-utf8" {
		t.Errorf("not UTF-8: %+v", got)
	}

	same := Request{Source: "kql", Target: "kql", Query: `T | where User == "admin"`}
	if got, _ := ConvertWith(same, TotalOnly); got.Status != "success" || got.Output != same.Query {
		t.Errorf("same language, total only: %+v", got)
	}
}

// A carried part says where it stands in the output, so that a page can show
// it there. The ways this could fail: a place holds other text than the
// carrier of its part; a part that is not in the text has a place; two equal
// parts share a place or stand in the wrong order; the place counts something
// else than bytes of the output; the places of a second query are those of
// its own text, not of the whole output; a target without comments does not
// get its parts beside the query.
func TestCarriedPartsHaveTheirPlace(t *testing.T) {
	placed := func(t *testing.T, got Response, text string) []string {
		t.Helper()
		var out []string
		for _, c := range got.Carried {
			if c.Text != text {
				continue
			}
			if c.Place == nil {
				t.Fatalf("%q has no place in\n%s", text, got.Output)
			}
			if c.Place.Start < 0 || c.Place.End > len(got.Output) || c.Place.Start >= c.Place.End {
				t.Fatalf("%q: place %d-%d is not in an output of %d bytes", text, c.Place.Start, c.Place.End, len(got.Output))
			}
			out = append(out, got.Output[c.Place.Start:c.Place.End])
		}
		if len(out) == 0 {
			t.Fatalf("%q is not carried: %+v", text, got.Carried)
		}
		return out
	}
	const step = "evaluate bag_unpack(d)"
	query := "SecurityEvent\n| where EventID == 4624\n| " + step

	for target, ends := range map[string][2]string{
		"eql": {"// NOT TRANSLATED (kql, ", "// > " + step},
		"spl": {"```NOT TRANSLATED (kql, ", "> " + step + "```"},
	} {
		got := ConvertTotalForTest(Request{Source: "kql", Target: target, Query: query})
		at := placed(t, got, step)
		if len(at) != 1 || !strings.HasPrefix(at[0], ends[0]) || !strings.HasSuffix(at[0], ends[1]) {
			t.Errorf("%s: the place of the step holds %q", target, at)
		}
		source := placed(t, got, "SecurityEvent")
		if len(source) != 1 || strings.Contains(source[0], step) || !strings.Contains(source[0], "DATA SOURCE (kql)") {
			t.Errorf("%s: the place of the data source holds %q", target, source)
		}
		if got.Beside != "" {
			t.Errorf("%s: the parts are in the text and beside it: %q", target, got.Beside)
		}
	}

	// A part says whether it makes the result partial, and why it is kept,
	// in the words its carrier has after the colon.
	eql := ConvertTotalForTest(Request{Source: "kql", Target: "eql", Query: query})
	for _, c := range eql.Carried {
		head, _, _ := strings.Cut(eql.Output[c.Place.Start:c.Place.End], "\n")
		_, why, _ := strings.Cut(head, "): ")
		switch c.Text {
		case "SecurityEvent":
			if c.Lossy || c.Why != "replace the placeholder with your data source." {
				t.Errorf("the data source: lossy %v, why %q", c.Lossy, c.Why)
			}
		case step:
			if !c.Lossy || c.Why == "" || c.Why != why {
				t.Errorf("the step: lossy %v, why %q, in its carrier %q", c.Lossy, c.Why, why)
			}
		}
	}

	sigma := ConvertTotalForTest(Request{Source: "kql", Target: "sigma", Query: query})
	if at := placed(t, sigma, step); len(at) != 1 || !strings.Contains(at[0], "language: kql") || !strings.Contains(at[0], "text: '"+step+"'") || strings.Contains(at[0], "SecurityEvent") {
		t.Errorf("sigma: the place of the step holds %q", at)
	}

	for _, target := range []string{"leql", "fql"} {
		got := ConvertTotalForTest(Request{Source: "kql", Target: target, Query: query})
		for _, c := range got.Carried {
			if c.Place != nil {
				t.Errorf("%s: %q has a place in a text that holds no carried parts", target, c.Text)
			}
		}
		if !strings.Contains(got.Beside, "NOT TRANSLATED (kql, ") || !strings.Contains(got.Beside, "> "+step) || !strings.Contains(got.Beside, "> SecurityEvent") {
			t.Errorf("%s: beside the query: %q", target, got.Beside)
		}
	}

	twice := ConvertTotalForTest(Request{Source: "kql", Target: "spl", Query: "T\n| " + step + "\n| where a == 1\n| " + step})
	var starts []int
	for _, c := range twice.Carried {
		if c.Text == step && c.Place != nil {
			starts = append(starts, c.Place.Start)
		}
	}
	if len(starts) != 2 || starts[0] >= starts[1] {
		t.Errorf("two equal steps stand at %v in\n%s", starts, twice.Output)
	}

	wide := ConvertTotalForTest(Request{Source: "kql", Target: "spl", Query: "T\n| where a == \"é→ü\"\n| " + step})
	if at := placed(t, wide, step); !strings.HasPrefix(at[0], "```NOT TRANSLATED (kql, ") || !strings.HasSuffix(at[0], "> "+step+"```") {
		t.Errorf("after text of several bytes a character, the place holds %q", at)
	}

	const second = "evaluate bag_unpack(e)"
	both := ConvertTotalForTest(Request{Source: "kql", Target: "eql", Query: "T\n| where a == 1\n| " + step + ";\nU\n| where b == 2\n| " + second})
	if at := placed(t, both, second); !strings.HasPrefix(at[0], "// NOT TRANSLATED (kql, ") || !strings.HasSuffix(at[0], "// > "+second) {
		t.Errorf("the second query's step stands at %q in\n%s", at, both.Output)
	}
	if at := placed(t, both, step); !strings.HasSuffix(at[0], "// > "+step) {
		t.Errorf("the first query's step stands at %q in\n%s", at, both.Output)
	}
}

// ConvertTotalForTest is the total translation alone.
func ConvertTotalForTest(request Request) Response {
	response, _ := ConvertWith(request, TotalOnly)
	return response
}
