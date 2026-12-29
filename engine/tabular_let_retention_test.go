package converter

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	kqlread "github.com/craftedsignal/query-converter/engine/lang/kql"
	"github.com/craftedsignal/query-converter/engine/lang/spl"
	"github.com/craftedsignal/query-converter/engine/plan"
)

// Kusto resolves row-scope columns before local let variables. Here Events
// has a rows:dynamic property-bag column: the table source names the binding,
// while the where expression reads a member of that row's column. project
// selects the existing column; it does not assign a new value to it.
//
// Independent vendor expectations:
// https://github.com/microsoft/Kusto-Query-Language/blob/328e05d10d6c73654e416675fc75af7ed0e05ffd/src/Kusto.Language/Binder/Binder_Names.cs#L500-L528
// https://learn.microsoft.com/en-us/kusto/query/project-operator
// https://learn.microsoft.com/en-us/kusto/query/scalar-data-types/dynamic
// https://help.splunk.com/en/splunk-enterprise/search/spl-search-reference/9.3/evaluation-functions/json-functions
//
// A regression that retains the tabular binding for this scalar row read
// carries the predicate instead of writing the documented JSON extraction.
func TestTabularLetRetentionPublicColumnMember(t *testing.T) {
	const wantOutput = "```DATA SOURCE (kql): replace the placeholder with your data source.\n" +
		"> Events```\nsearch index=YOUR_INDEX\n| table rows\n| where json_extract(rows, \"foo\") = 1"
	for _, c := range []struct {
		name, query                                string
		sourceStart, sourceEnd, noteStart, noteEnd int
	}{
		{"same name", "let rows = Events;\nrows | project rows | where rows.foo == 1", 11, 17, 47, 55},
		{"distinct binding name", "let selected = Events;\nselected | project rows | where rows.foo == 1", 15, 21, 55, 63},
	} {
		t.Run(c.name, func(t *testing.T) {
			response, outcome := ConvertWith(Request{Source: plan.KQL, Target: plan.SPL, Query: c.query}, Total)
			if response.Output != wantOutput || response.Status != "warning" || response.Fidelity != "notes" {
				t.Errorf("public translation: status=%s fidelity=%s\n%s\nwant warning/notes:\n%s", response.Status, response.Fidelity, response.Output, wantOutput)
			}
			wantCarried := []CarriedPart{{Language: plan.KQL, Text: "Events", Reason: "source",
				Why: "replace the placeholder with your data source.", Start: c.sourceStart, End: c.sourceEnd,
				Place: &Place{Start: 0, End: 80}}}
			if !reflect.DeepEqual(response.Carried, wantCarried) {
				t.Errorf("complete carried accounting: got %+v; want %+v", response.Carried, wantCarried)
			}
			wantNotes := []Note{{Code: "function-nuance", Message: "SPL keeps JSON as text; json_extract reads its members.", Start: c.noteStart, End: c.noteEnd}}
			if !reflect.DeepEqual(response.Notes, wantNotes) {
				t.Errorf("representation notes: got %+v; want %+v", response.Notes, wantNotes)
			}
			if outcome == nil || outcome.SelfCheck != "" || outcome.Agreement != "same" || outcome.Difference != "" || response.Tier != 2 || response.Reportable {
				t.Errorf("public checks: tier=%d reportable=%t outcome=%+v", response.Tier, response.Reportable, outcome)
			}
		})
	}
}

// The role inventory is authored independently of the inliner. A source is a
// table, row comparisons are scalar, and a membership list or unknown-call
// argument can be tabular. Unreadable bindings and functions with tabular
// parameters retain the definition needed by their unresolved uses. Scalar
// collisions keep their existing conservative behavior. These controls reject
// fixing the member case by dropping all dependencies or changing assignments.
func TestTabularLetRetentionRoles(t *testing.T) {
	from := func(name string, stages ...plan.Stage) *plan.Pipeline {
		return &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceNamed, Names: []string{name}}, Stages: stages}
	}
	bound := func(name string, stages ...plan.Stage) *plan.Pipeline {
		return &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceLet, Names: []string{name}}, Stages: stages}
	}
	one := func() plan.Expr { return &plan.Lit{Kind: plan.Int, Text: "1"} }
	comparison := func(name string) *plan.Filter {
		return &plan.Filter{Cond: &plan.Cmp{Op: plan.Eq, L: plan.F(name), R: one()}}
	}
	member := func() *plan.Filter {
		return &plan.Filter{Cond: &plan.Cmp{Op: plan.Eq, L: &plan.Index{X: plan.F("rows"), Key: plan.Str("foo")}, R: one()}}
	}
	project := func() *plan.Project { return &plan.Project{Mode: plan.Keep, Cols: []plan.Col{{Name: "rows"}}} }
	for _, c := range []struct {
		name string
		q    *plan.Query
		want string
	}{
		{"row member of selected column", &plan.Query{Lang: plan.KQL,
			Lets: []*plan.Let{{Name: "rows", Table: from("Events")}}, Root: bound("rows", project(), member())},
			"kql\nsource named [Events]\nproject keep [rows]\nfilter (eq (index $rows \"foo\") 1)\n"},
		{"ordinary scalar column shares table name", &plan.Query{Lang: plan.KQL,
			Lets: []*plan.Let{{Name: "rows", Table: from("Events")}}, Root: bound("rows", comparison("rows"))},
			"kql\nsource named [Events]\nfilter (eq $rows 1)\n"},
		{"distinct declarations retain source dependency", &plan.Query{Lang: plan.KQL,
			Lets: []*plan.Let{{Name: "raw", Table: from("Events", comparison("n"))}, {Name: "rows", Table: bound("raw")}},
			Root: bound("rows", project(), member())},
			"kql\nsource named [Events]\nfilter (eq $n 1)\nproject keep [rows]\nfilter (eq (index $rows \"foo\") 1)\n"},
		{"membership table becomes subquery", &plan.Query{Lang: plan.KQL,
			Lets: []*plan.Let{{Name: "rows", Table: from("Events")}},
			Root: from("Other", &plan.Filter{Cond: &plan.In{X: plan.F("key"), Items: []plan.Expr{plan.F("rows")}}})},
			"kql\nsource named [Other]\nfilter (inquery $key {source named [Events]})\n"},
		{"unknown call retains possible table argument", &plan.Query{Lang: plan.KQL,
			Lets: []*plan.Let{{Name: "rows", Table: from("Events")}},
			Root: from("Other", &plan.Filter{Cond: &plan.Call{Lang: plan.KQL, Native: "unknown", Args: []plan.Expr{plan.F("rows")}}})},
			"kql\nlet rows = {source named [Events]}\nsource named [Other]\nfilter ?kql:unknown($rows)\n"},
		{"scalar binding collision stays conservative", &plan.Query{Lang: plan.KQL,
			Lets: []*plan.Let{{Name: "n", Value: one()}},
			Root: from("Events", &plan.Extend{Sets: []plan.Assign{{Name: "n", Value: plan.F("score")}}}, comparison("n"))},
			"kql\nlet n = 1\nsource named [Events]\nextend n=$score\nfilter (eq $n 1)\n"},
		{"opaque binding stays with scalar reference", &plan.Query{Lang: plan.KQL,
			Lets: []*plan.Let{{Name: "n", Opaque: &plan.Opaque{Lang: plan.KQL, Text: "let n = unknown", Reason: plan.NotMapped, What: "let"}}},
			Root: from("Events", comparison("n"))},
			"kql\nlet n = opaque not-mapped kql let \"let n = unknown\"\nsource named [Events]\nfilter (eq $n 1)\n"},
		// An unknown zero-argument function may actually be scalar. The reader
		// represents it as an opaque table until its definition is available;
		// neither that binding nor a scalar reference may vanish as unused.
		{"bare opaque invocation may be scalar", &plan.Query{Lang: plan.KQL,
			Lets: []*plan.Let{{Name: "n", Table: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceOpaque,
				Origin: &plan.Opaque{Lang: plan.KQL, Text: "unknown()", Reason: plan.External, What: "fn:unknown"}}}}},
			Root: from("Events", comparison("n"))},
			"kql\nlet n = {source opaque origin external kql fn:unknown \"unknown()\"}\nsource named [Events]\nfilter (eq $n 1)\n"},
		{"a chained opaque invocation may be scalar", &plan.Query{Lang: plan.KQL,
			Lets: []*plan.Let{{Name: "n", Table: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceOpaque,
				Origin: &plan.Opaque{Lang: plan.KQL, Text: "unknown()", Reason: plan.External, What: "fn:unknown"}}}},
				{Name: "later", Table: bound("n")}},
			Root: from("Events", comparison("later"))},
			"kql\nlet later = {source opaque origin external kql fn:unknown \"unknown()\"}\nsource named [Events]\nfilter (eq $later 1)\n"},
		{"real pipeline stage establishes tabular result", &plan.Query{Lang: plan.KQL,
			Lets: []*plan.Let{{Name: "rows", Table: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceOpaque,
				Origin: &plan.Opaque{Lang: plan.KQL, Text: "unknown()", Reason: plan.External, What: "fn:unknown"}},
				Stages: []plan.Stage{comparison("n")}}}}, Root: bound("rows", comparison("rows"))},
			"kql\nsource opaque origin external kql fn:unknown \"unknown()\"\nfilter (eq $n 1)\nfilter (eq $rows 1)\n"},
		{"tabular parameter function remains a dependency", &plan.Query{Lang: plan.KQL,
			Lets: []*plan.Let{{Name: "f", Params: []plan.Param{{Name: "T", Type: "(key:string)"}}, Table: from("T")}},
			Root: &plan.Pipeline{Source: &plan.Source{Kind: plan.SourceLet, Names: []string{"f"}, Args: []plan.Expr{plan.F("Events")}}}},
			"kql\nlet f(T:(key:string)) = {source named [T]}\nsource let f args [$Events]\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := tabularLetRetentionSnapshot(t, c.q)
			in := plan.InlineLets(c.q)
			if got := plan.Dump(in.Query); got != c.want {
				t.Errorf("inlined plan:\n%s\nwant:\n%s", got, c.want)
			}
			if len(in.Unused) != 0 {
				t.Errorf("used binding lost its source ownership: %+v", in.Unused)
			}
			if got := tabularLetRetentionSnapshot(t, c.q); got != before {
				t.Errorf("inlining mutated its input:\n%s\nwant original:\n%s", got, before)
			}
		})
	}
}

func TestTabularLetRetentionPlanOwnership(t *testing.T) {
	q := kqlread.Read("let rows = Events;\nrows | project rows | where rows.foo == 1")
	before := tabularLetRetentionSnapshot(t, q)
	in := plan.InlineLets(q)
	_ = spl.Write(q)
	if got := tabularLetRetentionSnapshot(t, q); got != before {
		t.Fatalf("inlining/writing mutated the reader's plan:\n%s\nwant original:\n%s", got, before)
	}
	// Mutate independently returned semantic nodes one at a time: the original
	// query owns its source names, projection columns and member expressions.
	for _, mutate := range []func(){
		func() { in.Query.Root.Source.Names[0] = "ChangedSource" },
		func() { in.Query.Root.Stages[0].(*plan.Project).Cols[0].Name = "changedColumn" },
		func() {
			in.Query.Root.Stages[1].(*plan.Filter).Cond.(*plan.Cmp).L.(*plan.Index).X.(*plan.Field).Name = "changedMember"
		},
	} {
		mutate()
		if got := tabularLetRetentionSnapshot(t, q); got != before {
			t.Fatalf("returned inlined nodes alias the reader's plan:\n%s\nwant original:\n%s", got, before)
		}
	}
}

func tabularLetRetentionSnapshot(t *testing.T, q *plan.Query) string {
	t.Helper()
	data, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Kusto permits a zero-argument scalar UDF to be invoked by bare name. Without
// its definition a named source may therefore be scalar, even though the
// reader initially stores it in Let.Table. An alias in an unused definition
// must not provide proof that the emitted query used that name as a table.
// https://learn.microsoft.com/en-us/kusto/query/functions/user-defined-functions#invoke-a-udf-without-arguments
func TestTabularLetRetentionBareScalarInvocation(t *testing.T) {
	const header = "```PARTIAL TRANSLATION: 2 parts are not translated (let). Each is kept below in a NOT TRANSLATED comment at its place.```\n"
	const notMapped = "NOT TRANSLATED (kql, not-mapped, let): no translation rule for this step yet.\n> "
	const source = "DATA SOURCE (kql): replace the placeholder with your data source.\n> Events"
	for _, c := range []struct {
		name, query string
		parts       []CarriedPart
	}{
		{"bare stored scalar", "let n = ExternalScalar; Events | where n == 1", []CarriedPart{
			{Language: plan.KQL, Text: "let n = ExternalScalar", Reason: "not-mapped", What: "let", Lossy: true, Start: 0, End: 22},
			{Language: plan.KQL, Text: "Events", Reason: "source", Start: 24, End: 30},
			{Language: plan.KQL, Text: "where n == 1", Reason: "not-mapped", What: "let", Lossy: true, Start: 33, End: 45},
		}},
		{"parenthesized stored scalar", "let n = ExternalScalar(); Events | where n == 1", []CarriedPart{
			{Language: plan.KQL, Text: "let n = ExternalScalar()", Reason: "not-mapped", What: "let", Lossy: true, Start: 0, End: 24},
			{Language: plan.KQL, Text: "Events", Reason: "source", Start: 26, End: 32},
			{Language: plan.KQL, Text: "where n == 1", Reason: "not-mapped", What: "let", Lossy: true, Start: 35, End: 47},
		}},
		{"stored scalar alias chain", "let n = ExternalScalar; let alias = n; Events | where alias == 1", []CarriedPart{
			{Language: plan.KQL, Text: "let n = ExternalScalar", Reason: "comment", What: "let", Start: 0, End: 22},
			{Language: plan.KQL, Text: "let alias = n", Reason: "not-mapped", What: "let", Lossy: true, Start: 24, End: 37},
			{Language: plan.KQL, Text: "Events", Reason: "source", Start: 39, End: 45},
			{Language: plan.KQL, Text: "where alias == 1", Reason: "not-mapped", What: "let", Lossy: true, Start: 48, End: 64},
		}},
		{"unused alias is no table proof", "let n = ExternalScalar; let unused = n; Events | where n == 1", []CarriedPart{
			{Language: plan.KQL, Text: "let n = ExternalScalar", Reason: "not-mapped", What: "let", Lossy: true, Start: 0, End: 22},
			{Language: plan.KQL, Text: "let unused = n", Reason: "comment", What: "unused-let", Start: 24, End: 38},
			{Language: plan.KQL, Text: "Events", Reason: "source", Start: 40, End: 46},
			{Language: plan.KQL, Text: "where n == 1", Reason: "not-mapped", What: "let", Lossy: true, Start: 49, End: 61},
		}},
		{"bare local scalar function", "let f = () { 1 }; Events | where f == 1", []CarriedPart{
			{Language: plan.KQL, Text: "let f = () { 1 }", Reason: "not-mapped", What: "let", Lossy: true, Start: 0, End: 16},
			{Language: plan.KQL, Text: "Events", Reason: "source", Start: 18, End: 24},
			{Language: plan.KQL, Text: "where f == 1", Reason: "not-mapped", What: "let", Lossy: true, Start: 27, End: 39},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			// These full carriers and their order are the source-authored
			// expectation. The source selector precedes the search; the other
			// declarations precede it, and the carried predicate follows it.
			wantOutput := header
			wantParts := append([]CarriedPart(nil), c.parts...)
			for i := range wantParts {
				part := &wantParts[i]
				var carrier string
				switch part.Reason {
				case "source":
					part.Why = "replace the placeholder with your data source."
					carrier = "```" + source + "```"
				case "not-mapped":
					part.Why = "no translation rule for this step yet."
					carrier = "```" + notMapped + part.Text + "```"
				case "comment":
					carrier = "```" + part.Text + "```"
				}
				// Comment carriers intentionally have no highlighted Place;
				// their complete text still remains in the output/accounting.
				if part.Reason != "comment" {
					part.Place = &Place{Start: len(wantOutput), End: len(wantOutput) + len(carrier)}
				}
				wantOutput += carrier
				if part.Reason == "source" {
					wantOutput += "\nsearch index=YOUR_INDEX"
				}
				if i+1 < len(wantParts) {
					wantOutput += "\n"
				}
			}
			response, outcome := ConvertWith(Request{Source: plan.KQL, Target: plan.SPL, Query: c.query}, Total)
			if response.Output != "" || response.Status != "error" || response.Fidelity != "partial" || outcome == nil || outcome.Text != wantOutput {
				t.Errorf("ambiguous scalar invocation: status=%s fidelity=%s public=%q outcome=%+v; want error with no public output and preserved engine candidate:\n%s", response.Status, response.Fidelity, response.Output, outcome, wantOutput)
			}
			for i := range wantParts {
				wantParts[i].Place = nil
			}
			if !reflect.DeepEqual(response.Carried, wantParts) {
				t.Errorf("source-local accounting: got %+v; want %+v", response.Carried, wantParts)
			}
			if len(response.Notes) != 0 || outcome == nil || outcome.SelfCheck != "" || outcome.Agreement != "same" || outcome.Difference != "" {
				t.Errorf("ambiguous invocation lost source or checks: notes=%+v outcome=%+v", response.Notes, outcome)
			}
			if outcome != nil && (strings.Contains(outcome.Text, " n=1") || strings.Contains(outcome.Text, " alias=1") || strings.Contains(outcome.Text, " f=1")) {
				t.Error("an unknown scalar calculation became an event-field predicate")
			}
		})
	}
}

func TestTabularLetRetentionMixedScalarMembership(t *testing.T) {
	// in accepts a scalar or a table. Its conversion must not prove that the
	// bare stored UDF n is tabular for the separate scalar row comparison.
	const query = "let n = ExternalScalar; Events | where x in (n) | where n == 1"
	const declaration = "```NOT TRANSLATED (kql, not-mapped, let): no translation rule for this step yet.\n> let n = ExternalScalar```"
	const source = "```DATA SOURCE (kql, index=YOUR_INDEX_1): replace the placeholder with your data source.\n> Events```"
	const membership = "```NOT TRANSLATED (kql, not-mapped, subsearch): no translation rule for this step yet.\n> where x in (n)```"
	const scalar = "```NOT TRANSLATED (kql, not-mapped, let): no translation rule for this step yet.\n> where n == 1```"
	const wantOutput = "```PARTIAL TRANSLATION: 3 parts are not translated (let, subsearch). Each is kept below in a NOT TRANSLATED comment at its place.```\n" +
		declaration + "\n" + source + "\nsearch index=YOUR_INDEX_1\n" + membership + "\n" + scalar
	wantCarried := []CarriedPart{
		{Language: plan.KQL, Text: "let n = ExternalScalar", Reason: "not-mapped", What: "let", Lossy: true, Why: "no translation rule for this step yet.", Start: 0, End: 22},
		{Language: plan.KQL, Text: "Events", Reason: "source", What: "index=YOUR_INDEX_1", Why: "replace the placeholder with your data source.", Start: 24, End: 30},
		{Language: plan.KQL, Text: "where x in (n)", Reason: "not-mapped", What: "subsearch", Lossy: true, Why: "no translation rule for this step yet.", Start: 33, End: 47},
		{Language: plan.KQL, Text: "where n == 1", Reason: "not-mapped", What: "let", Lossy: true, Why: "no translation rule for this step yet.", Start: 50, End: 62},
	}
	for i, carrier := range []string{declaration, source, membership, scalar} {
		start := strings.Index(wantOutput, carrier)
		wantCarried[i].Place = &Place{Start: start, End: start + len(carrier)}
	}
	response, outcome := ConvertWith(Request{Source: plan.KQL, Target: plan.SPL, Query: query}, Total)
	for i := range wantCarried {
		wantCarried[i].Place = nil
	}
	if response.Output != "" || response.Status != "error" || response.Fidelity != "partial" || !reflect.DeepEqual(response.Carried, wantCarried) || outcome == nil || outcome.Text != wantOutput {
		t.Errorf("mixed scalar/tabular use lost its source inventory or engine candidate: status=%s fidelity=%s carried=%+v public=%q outcome=%+v; want error with no public output and candidate:\n%s", response.Status, response.Fidelity, response.Carried, response.Output, outcome, wantOutput)
	}
	if len(response.Notes) != 0 || outcome == nil || outcome.SelfCheck != "" || outcome.Agreement != "same" || outcome.Difference != "" {
		t.Errorf("mixed scalar/tabular use lost source or checks: notes=%+v outcome=%+v", response.Notes, outcome)
	}
}
