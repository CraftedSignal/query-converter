package kql_test

import (
	"strings"
	"testing"

	"github.com/craftedsignal/query-converter/engine/plan"
	"github.com/craftedsignal/query-converter/engine/translate"
)

// mv-expand: "When ArrayExpression is used and Name doesn't equal any input
// column name, the expanded value is extended into a new column in the output"
// (learn.microsoft.com/kusto/query/mv-expand-operator). A member of a column
// expanded before is such an expression, named as a member of a column not
// yet expanded is.
func TestExpandMemberOfExpandedColumn(t *testing.T) {
	const query = `T | mv-expand R | mv-expand R.props | where R_props.name == "a"`
	q := translate.Read(plan.KQL, query)
	dump := plan.Dump(q)
	for _, want := range []string{"expand R\n", "extend R_props=", "expand R_props\n"} {
		if !strings.Contains(dump, want) {
			t.Errorf("want %q in\n%s", want, dump)
		}
	}
	if strings.Contains(dump, "opaque") {
		t.Errorf("kept as text:\n%s", dump)
	}
}

// The "=" of a parameter of a call names no column: the copy of a join key is
// stated where only a plugin's parameter is spelled like it.
func TestCallParameterIsNoColumn(t *testing.T) {
	for _, query := range []string{
		`T | evaluate foo(k1 = 1) | join kind=inner (U | project k, v) on k | where isempty(k1)`,
		`T | invoke f(k1=1) | join kind=inner (U | project k, v) on k | where isempty(k1)`,
	} {
		if dump := plan.Dump(translate.Read(plan.KQL, query)); !strings.Contains(dump, "k1=$k") {
			t.Errorf("%s: no copy\n%s", query, dump)
		}
	}
}

// "Each expression is a scalar value or a tabular expression that produces a
// set of values" (learn.microsoft.com/kusto/query/in-operator and
// has-any-operator): a table stands where a column does. Where a step made a
// column of the name the reference may be either, so neither is taken: it
// stays a name, the binding stays, and the result says what is not said.
func TestBoundTableNameThatIsAColumnToo(t *testing.T) {
	const one, two = `let A = T | project k; `, `let A = T | project k, j; `
	for _, c := range []struct {
		query string
		stays bool
	}{
		{one + `U | extend A = "x" | where k !has_any (A)`, true},
		{one + `U | extend A = 1 | where k has_any (A)`, true},
		{two + `U | extend A = 1 | where k in (A)`, true},
		{one + `U | where k !has_any (A)`, false},
		{one + `U | where k has_any (A)`, false},
		{two + `U | where k in (A)`, false},
		{one + `U | where k has_any (A) | extend A = 1`, false},
		{two + `U | where k in (A) | extend A = 1`, false},
		{one + `U | extend B = 1 | where k has_any (A)`, false},
		{two + `U | extend B = 1 | where k in (A)`, false},
		{one + `U | join (V) on k | where x has_any (A)`, false},
		{one + `U | summarize count() by k | where k has_any (A)`, false},
		{two + `U | join (V) on k | where x in (A)`, false},
		// Columns made by name: a grouping, a keep list, a distinct, a lookup
		// and the rows written in the query all make a column of that name.
		{one + `U | summarize A = count() by k | where k has_any (A)`, true},
		{one + `U | summarize n = count() by A | where k has_any (A)`, true},
		{two + `U | summarize A = make_set(x) by k | where k in (A)`, true},
		{one + `U | summarize A = make_set(j) by k | where k has_any (A)`, true},
		{one + `U | distinct A = k | where k has_any (A)`, true},
		{one + `U | distinct A, k | where k has_any (A)`, true},
		{one + `U | project A = x, k | where k has_any (A)`, true},
		{one + `U | project A, k | where k has_any (A)`, true},
		{one + `U | project-keep A, k | where k has_any (A)`, true},
		{one + `U | lookup (V | extend A = 1) on k | where k has_any (A)`, true},
		{one + `print A="x", k="y" | where k !has_any (A)`, true},
		{one + `datatable(A:string, k:string)["a","b"] | where k has_any (A)`, true},
		// A glob keep keeps a column that matches, and a glob away drops it.
		{one + `U | extend A = 1 | project-keep A* | where k has_any (A)`, true},
		{one + `U | extend A = 1 | project-keep * | where k has_any (A)`, true},
		{one + `U | extend A = 1 | project-keep A*, k | where k has_any (A)`, true},
		{one + `U | extend A = 1 | project-away A* | where k has_any (A)`, false},
		{one + `U | extend A = 1 | project-away * | where k has_any (A)`, false},
		// A tuple assignment names the columns of the tuple.
		{one + `U | extend (A, d) = (1, 2) | where k has_any (A)`, true},
		{one + `U | summarize (A, x) = arg_max(a, b) by k | where k has_any (A)`, true},
		// Nested tuples name every column in them.
		{one + `U | extend ((A, d), e) = ((1, 2), 3) | where k has_any (A)`, true},
		{one + `U | extend (A, (d, e)) = (1, (2, 3)) | where k has_any (A)`, true},
		{`let d = T | project k; U | extend ((A, d), e) = ((1, 2), 3) | where k has_any (d)`, true},
		{`let e = T | project k; U | extend (A, (d, e)) = (1, (2, 3)) | where k has_any (e)`, true},
		// A step that drops the column leaves only the table to mean.
		{one + `U | extend A = "x" | project-away A | where k has_any (A)`, false},
		{one + `U | extend A = 1 | project k | where k has_any (A)`, false},
		{one + `U | extend A = 1 | project-rename B = A | where k has_any (A)`, false},
		{one + `U | extend A = 1 | summarize count() by k | where k has_any (A)`, false},
		{one + `U | extend A = 1 | distinct k | where k has_any (A)`, false},
	} {
		in := plan.InlineLets(translate.Read(plan.KQL, c.query))
		dump := plan.Dump(in.Query)
		read := strings.Contains(dump, "inquery")
		if read == c.stays {
			t.Errorf("%s: table read %v\n%s", c.query, read, dump)
		}
		if out := translate.Translate(plan.KQL, plan.SPL, c.query, nil); c.stays && out.Fidelity != "partial" {
			t.Errorf("%s: fidelity %q\n%s", c.query, out.Fidelity, out.Text)
		}
	}
}

// The keys of a rule file that follow a query are no part of it: the syntax of
// sort ends with "column [asc | desc] [nulls first | nulls last] [, ...]"
// (learn.microsoft.com/kusto/query/sort-operator). They are kept as comments.
// Inside a step a name before a colon stays what it was.
func TestRuleKeysBehindTheQuery(t *testing.T) {
	q := translate.Read(plan.KQL, "T\n| sort by TimeGenerated asc\nversion: 1.0.0\nkind: Scheduled")
	dump := plan.Dump(q)
	if strings.Contains(dump, "opaque") || !strings.Contains(dump, "sort [$@time asc") {
		t.Errorf("%s", dump)
	}
	if len(q.Blocks) == 0 || q.Blocks[0].Reason != plan.Comment || !strings.HasPrefix(q.Blocks[0].Text, "version: 1.0.0") {
		t.Errorf("the lines are not kept as a comment: %v", q.Blocks)
	}
	for _, query := range []string{
		"T\n| parse Msg with * \"a=\"\nversion: string",
		"datatable(\nname: string\n)[\"x\"]\n| where name == \"x\"",
	} {
		if dump := plan.Dump(translate.Read(plan.KQL, query)); strings.Contains(dump, "opaque") {
			t.Errorf("%q\n%s", query, dump)
		}
	}
}

// "The distinct operator supports providing an asterisk * as the group key to
// denote all columns" (learn.microsoft.com/kusto/query/distinct-operator).
// Behind a step that lists the columns, those are the columns. Where the query
// does not say which columns there are, the step stays kept.
func TestDistinctAll(t *testing.T) {
	dump := func(q string) string { return plan.Dump(translate.Read(plan.KQL, q)) }
	for star, listed := range map[string]string{
		"T | project a, b | distinct *":                                       "T | project a, b | distinct a, b",
		"T | project a, b | where a == 1 | distinct *":                        "T | project a, b | where a == 1 | distinct a, b",
		"T | project a, b | extend c = 1, a = 2 | distinct *":                 "T | project a, b | extend c = 1, a = 2 | distinct a, b, c",
		"T | summarize n = count() by k | project n, k | distinct *":          "T | summarize n = count() by k | project n, k | distinct n, k",
		"T | project x = tostring(a), b | sort by b asc | distinct * | count": "T | project x = tostring(a), b | sort by b asc | distinct x, b | count",
	} {
		if got, want := dump(star), dump(listed); got != want {
			t.Errorf("%q\n%s\nwant\n%s", star, got, want)
		}
	}
	for _, open := range []string{
		"T | distinct *",
		"T | project-away c | distinct *",
		"T | project a | join (U) on a | distinct *",
		"T | project a | evaluate bag_unpack(a) | distinct *",
		"T | project a | parse a with \"x\" y | distinct *",
		// A glob names no columns; a rename or a reorder is not a keep list.
		"T | project-keep a* | distinct *",
		"T | project-keep a*, b | distinct *",
		"T | project-rename b = a | distinct *",
		"T | project-reorder a, b | distinct *",
	} {
		if got := dump(open); !strings.Contains(got, "distinct *") {
			t.Errorf("%q\n%s", open, got)
		}
	}
}

// A list of has_any with a bound table beside other values asks what the
// separate tests ask, "has_any" of the table among them: "Filters a record set
// for data with any set of case-insensitive strings"
// (learn.microsoft.com/kusto/query/has-any-operator). So the two spellings,
// the second of which the writer writes, read alike.
func TestHasAnyTableInAList(t *testing.T) {
	const lets = "let A = T | project p;\nlet B = T | project p, q;\nU | where "
	dump := func(q string) string { return plan.Dump(translate.Read(plan.KQL, lets+q)) }
	for mixed, split := range map[string]string{
		`c has_any (A, "x")`:      `c has_any (A) or c has "x"`,
		`c has_any (A, B, "x")`:   `c has_any (A) or c has_any (B) or c has "x"`,
		`not(c has_any (A, "x"))`: `not(c has_any (A) or c has "x")`,
	} {
		if got, want := dump(mixed), dump(split); got != want {
			t.Errorf("%q\n%s\nwant\n%s", mixed, got, want)
		}
	}
}

// A function parameter hides a binding of the same name outside the body:
// "The name can appear in the FunctionBody and is bound to a particular value
// when the user defined function is invoked" and "If the variable previously
// represented another value, for example in nested statements, the innermost
// let statement applies" (learn.microsoft.com/kusto/query/let-statement).
func TestFunctionParameterHidesOuterBinding(t *testing.T) {
	const outer = `let A = T | project k; `
	for _, q := range []string{
		outer + `let f = (A:dynamic) { U | where k has_any (A) }; f(dynamic(["z"]))`,
		outer + `let f = (A:string) { U | where k has_any (A) }; f("z")`,
		outer + `let f = (A:dynamic) { U | where k has_any (A, "q") }; f(dynamic(["z"]))`,
		outer + `let f = (A:dynamic) { U | where k in (A) }; f(dynamic(["z"]))`,
		outer + `let f = (A:dynamic) { U | where k has_all (A) }; f(dynamic(["z"]))`,
		`let A = T | project k, j; let f = (A:dynamic) { U | where k in (A) }; f(dynamic(["z"]))`,
	} {
		dump := plan.Dump(translate.Read(plan.KQL, q))
		if strings.Contains(dump, "inquery") {
			t.Errorf("%s: parameter read as the table\n%s", q, dump)
		}
	}
	for _, q := range []string{
		outer + `U | where k has_any (A)`,
		outer + `let f = (B:dynamic) { U | where k has_any (A) }; f(dynamic(["z"]))`,
	} {
		dump := plan.Dump(translate.Read(plan.KQL, q))
		if !strings.Contains(dump, "inquery") {
			t.Errorf("%s: table not read\n%s", q, dump)
		}
	}
}

// A parameter read inside a function body does not make a column of the outer
// query: the outer name is still the bound table.
func TestFunctionBodyReadIsNoOuterColumn(t *testing.T) {
	const outer = `let A = T | project k; `
	for _, q := range []string{
		outer + `let f = (A:dynamic) { U | where k has_any (A) }; f(dynamic(["z"])) | where k has_any (A)`,
		outer + `let f = (A:dynamic) { U | where k has_any (A) }; f(dynamic(["z"])) | where k !has_any (A)`,
		`let A = T | project k, j; let f = (A:dynamic) { U | where k has_any (A) }; f(dynamic(["z"])) | where k in (A)`,
	} {
		dump := plan.Dump(translate.Read(plan.KQL, q))
		if !strings.Contains(dump, "inquery") {
			t.Errorf("%s: outer name read as a column\n%s", q, dump)
		}
		if !strings.Contains(dump, "has_any($k $A)") {
			t.Errorf("%s: body parameter not read as a name\n%s", q, dump)
		}
	}
}

// A tabular parameter is a table: its type "(k:string)" says its columns.
func TestTabularParameterIsTable(t *testing.T) {
	for _, q := range []string{
		`let f = (A:(k:string)) { U | where k has_any (A) }; f((T | project k))`,
		`let f = (A:(k:string, j:long)) { U | where k has_any (A) }; f((T | project k, j))`,
		`let A = T | project k; let f = (A:(k:string)) { U | where k has_any (A) }; f((T | project k))`,
	} {
		dump := plan.Dump(translate.Read(plan.KQL, q))
		if !strings.Contains(dump, "inquery-term~ $k") {
			t.Errorf("%s: tabular parameter read as a name\n%s", q, dump)
		}
	}
	// A tabular parameter hides an outer let of the same name: the body reads
	// the parameter schema, not the outer let.
	for _, c := range []struct {
		query string
		want  []string
	}{
		{`let A = T | project j; let f = (A:(k:string)) { U | where k has_any (A) }; f(T)`, []string{`inquery-term~ $k {source named [A]`}},
		{`let A = T | project j; let f = (A:(k:string, m:long)) { U | where k in (A) }; f(T)`, []string{`inquery $k {source named [A]`, `project keep [k]`}},
	} {
		dump := plan.Dump(translate.Read(plan.KQL, c.query))
		for _, want := range c.want {
			if !strings.Contains(dump, want) {
				t.Errorf("%s: want %q\n%s", c.query, want, dump)
			}
		}
	}
	// A scalar parameter stays a name.
	q := `let f = (A:string) { U | where k has_any (A) }; f("z")`
	dump := plan.Dump(translate.Read(plan.KQL, q))
	if strings.Contains(dump, "inquery") || !strings.Contains(dump, "has_any($k $A)") {
		t.Errorf("%s: scalar parameter read as a table\n%s", q, dump)
	}
	// A column the body made of the parameter's name makes the reading
	// ambiguous: neither reading is taken.
	for _, q := range []string{
		`let f = (A:(k:string)) { U | extend A = 1 | where k has_any (A) }; f((T | project k))`,
		`let f = (A:(k:string)) { U | project A = 1, k | where k has_any (A) }; f((T | project k))`,
		`let f = (A:(k:string)) { U | summarize A = count() by k | where k has_any (A) }; f((T | project k))`,
	} {
		dump := plan.Dump(translate.Read(plan.KQL, q))
		if strings.Contains(dump, "inquery") || !strings.Contains(dump, "has_any($k $A)") {
			t.Errorf("%s: ambiguous name read as the table\n%s", q, dump)
		}
	}
}

func TestTabularParameterNativeSyntaxBoundaryAndLegacySignature(t *testing.T) {
	invalid := []string{
		`let f = (A:(k:string)) { U | where k has_any (A) }; f(T | project k)`,
		`let f = (A:(k:string, j:long)) { U | where k has_any (A) }; f(T | project k)`,
		`let A = T | project k; let f = (A:(k:string)) { U | where k has_any (A) }; f(T | project k)`,
		`let f = (A:(k:string)) { U | extend A = 1 | where k has_any (A) }; f(T | project k)`,
		`let f = (A:(k:string)) { U | project A = 1 | where k has_any (A) }; f(T | project k)`,
		`let f = (A:(k:string)) { U | summarize A = count() by k | where k has_any (A) }; f(T | project k)`,
	}
	for _, query := range invalid {
		q := translate.Read(plan.KQL, query)
		found := false
		for _, opaque := range plan.Opaques(q) {
			if opaque.Text == query && opaque.Reason == plan.Unreadable && opaque.What == "native-syntax" && opaque.SyntaxFailure {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("invalid tabular call was not retained as a strict native syntax failure: %s\n%s", query, plan.Dump(q))
		}
	}

	for _, c := range []struct {
		query string
		want  []plan.Param
	}{
		{`let T=datatable(k:string,j:long,m:long)["a",1,2]; let U=datatable(k:string)["a"]; let f=(A:(k:string)){ U | where k has_any (A) }; f(T)`, []plan.Param{{Name: "A", Type: "(k:string)"}}},
		{`let T=datatable(k:string,j:long,m:long)["a",1,2]; let U=datatable(k:string)["a"]; let f=(A:(k:string), x:long){ U | where k has_any (A) }; f(T,1)`, []plan.Param{{Name: "A", Type: "(k:string)"}, {Name: "x", Type: "long"}}},
	} {
		q := translate.Read(plan.KQL, c.query)
		var fn *plan.Let
		for _, let := range q.Lets {
			if let.Name == "f" {
				fn = let
				break
			}
		}
		if fn == nil {
			t.Errorf("function binding f missing for %s\n%s", c.query, plan.Dump(q))
			continue
		}
		if len(fn.Params) != len(c.want) {
			t.Errorf("f.Params = %#v; want %#v for %s", fn.Params, c.want, c.query)
			continue
		}
		for i, want := range c.want {
			got := fn.Params[i]
			if got.Name != want.Name || got.Type != want.Type || got.Default != nil {
				t.Errorf("f.Params[%d] = %#v; want name/type %q/%q with no default for %s", i, got, want.Name, want.Type, c.query)
			}
		}
	}
}

// The search operator takes its predicate after the options and table list:
// "search [kind=CaseSensitivity] [in (TableSources)] SearchPredicate", and
// ColumnName:StringLiteral is a predicate (learn.microsoft.com/kusto/query/
// search-operator). The predicate may be on the next line; a rule-file key
// does not end the query while the search has none.
func TestSearchPredicateOnNextLine(t *testing.T) {
	for _, c := range []struct {
		query string
		want  []string
	}{
		{`search in (T)
status: "open"`, []string{"source named [T]", `filter (term~ $status "open")`}},
		{`search kind=case_sensitive
status: "open"`, []string{`filter (term $status "open")`}},
		{`T | search
status: "x"`, []string{"source named [T]", `filter (term~ $status "x")`}},
	} {
		q := translate.Read(plan.KQL, c.query)
		dump := plan.Dump(q)
		if strings.Contains(dump, "opaque") {
			t.Errorf("%q: kept as text\n%s", c.query, dump)
		}
		for _, want := range c.want {
			if !strings.Contains(dump, want) {
				t.Errorf("%q: want %q\n%s", c.query, want, dump)
			}
		}
		if len(q.Blocks) != 0 {
			t.Errorf("%q: blocks %v", c.query, q.Blocks)
		}
	}
	// After the predicate, a rule-file key ends the query again.
	q := translate.Read(plan.KQL, "search in (T)\nstatus: \"open\"\nversion: 1.0.0")
	if dump := plan.Dump(q); strings.Contains(dump, "opaque") || len(q.Blocks) == 0 || !strings.HasPrefix(q.Blocks[0].Text, "version: 1.0.0") {
		t.Errorf("rule key after the predicate: %s\n%v", dump, q.Blocks)
	}
}

// A search inside a let with its predicate on the next line is one binding,
// and the query after it is read.
func TestSearchPredicateInLet(t *testing.T) {
	q := "let X = search in (T)\nstatus: \"open\"; X | where a > 1"
	r := translate.Read(plan.KQL, q)
	dump := plan.Dump(r)
	if strings.Contains(dump, "opaque") || len(r.Blocks) != 0 {
		t.Errorf("%s: kept as text\n%s\n%v", q, dump, r.Blocks)
	}
	for _, want := range []string{`filter (term~ $status "open")`, "filter (gt $a 1)"} {
		if !strings.Contains(dump, want) {
			t.Errorf("%s: want %q\n%s", q, want, dump)
		}
	}
	if r.Draft {
		t.Errorf("%s: draft", q)
	}
	q = "let X = search in (T)\nstatus: \"open\""
	r = translate.Read(plan.KQL, q)
	dump = plan.Dump(r)
	if strings.Contains(dump, "opaque") || len(r.Blocks) != 0 || !strings.Contains(dump, `filter (term~ $status "open")`) {
		t.Errorf("%s: binding not read\n%s\n%v", q, dump, r.Blocks)
	}
	if !r.Draft {
		t.Errorf("%s: no query but not draft", q)
	}
}

// A step the reader keeps as text and writes back as a comment stands between
// the project and the distinct in the plan only: the read-back has none, so
// the columns are listed on both reads.
func TestDistinctAllBehindUnreadableStep(t *testing.T) {
	for _, q := range []string{
		`T | project a, b | where a contains_any ("x") | distinct *`,
		`T | project a, b | project-smart | distinct *`,
	} {
		dump := plan.Dump(translate.Read(plan.KQL, q))
		if !strings.Contains(dump, "aggregate keep-missing by [a, b] []") {
			t.Errorf("%s: columns not listed\n%s", q, dump)
		}
		if strings.Contains(q, "project-smart") {
			continue
		}
		out := translate.Translate(plan.KQL, plan.KQL, q, nil)
		if out.SelfCheck != "" {
			t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
		}
	}
	// An unreadable step that changes columns does not say which columns
	// there are: distinct * stays kept, as before.
	for _, q := range []string{
		`T | project a, b | extend c = x foo "a" | distinct *`,
		`T | project a, b | project c = x has_ipv4 ("10.1.2.3") | distinct *`,
		`T | project a, b | summarize min(x = 0) | distinct *`,
		`T | project a, b | project-smart | where a > 1 | distinct *`,
	} {
		dump := plan.Dump(translate.Read(plan.KQL, q))
		if !strings.Contains(dump, "distinct *") || strings.Contains(dump, "aggregate keep-missing by [a, b] []") {
			t.Errorf("%s: columns listed though the step changes them\n%s", q, dump)
		}
		if strings.Contains(q, "project-smart") {
			continue
		}
		out := translate.Translate(plan.KQL, plan.SPL, q, nil)
		if out.SelfCheck != "" || !strings.Contains(out.Text, "distinct *") {
			t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
		}
	}
	// An unknown KQL pipeline verb is a native syntax failure, unlike the
	// recognized operators above that the reader cannot model. Preserve the
	// reader's column facts, but emit no translation for identity or SPL.
	const unknown = `T | project a, b | project-smart | where a > 1 | distinct *`
	q := translate.Read(plan.KQL, unknown)
	dump := plan.Dump(q)
	if !strings.Contains(dump, "distinct *") || !strings.Contains(dump, "project-smart") || strings.Contains(dump, "aggregate keep-missing by [a, b] []") {
		t.Fatalf("unknown-stage reader facts or downstream columns changed:\n%s", dump)
	}
	marker := false
	for _, opaque := range plan.Opaques(q) {
		if opaque.Text == "project-smart" && opaque.SyntaxFailure && opaque.Reason == plan.Unreadable {
			marker = true
		}
	}
	if !marker {
		t.Fatalf("project-smart is not marked as a native syntax failure: %+v", plan.Opaques(q))
	}
	start := strings.Index(unknown, "project-smart")
	for _, target := range []string{plan.KQL, plan.SPL} {
		out := translate.Translate(plan.KQL, target, unknown, nil)
		if out.SourceFailure == nil || out.SourceFailure.Reason != plan.Unreadable || out.SourceFailure.Span != (plan.Span{Start: start, End: start + len("project-smart")}) || out.Text != "" || out.Fidelity != translate.Unread {
			t.Errorf("project-smart -> %s: outcome %+v; want native syntax failure and empty translation", target, out)
		}
	}
	// Steps that change no column (display, no-effect, assert-schema, sample,
	// top) list the columns too.
	for _, q := range []string{
		`T | project a, b | render piechart | distinct *`,
		`T | project a, b | serialize | distinct *`,
		`T | project a, b | assert-schema | distinct *`,
		`T | project a, b | sample 5 | distinct *`,
		`T | project a, b | top 5 by a | distinct *`,
	} {
		dump := plan.Dump(translate.Read(plan.KQL, q))
		if !strings.Contains(dump, "aggregate keep-missing by [a, b] []") {
			t.Errorf("%s: columns not listed\n%s", q, dump)
		}
		out := translate.Translate(plan.KQL, plan.KQL, q, nil)
		if out.SelfCheck != "" {
			t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
		}
	}
}

// argmax() and argmin() are deprecated aliases of arg_max() and arg_min()
// (learn.microsoft.com/kusto/query/arg-max-aggregation-function).
func TestArgMaxAlias(t *testing.T) {
	for _, c := range []struct{ query, want string }{
		{`T | summarize argmax(t, *) by k`, `aggregate keep-missing by [k] [t=argmax($t *)]`},
		{`T | summarize argmin(t, *) by k`, `aggregate keep-missing by [k] [t=argmin($t *)]`},
		{`T | summarize m = argmax(t, a) by k`, `aggregate keep-missing by [k] [m=argmax($t $a)]`},
	} {
		dump := plan.Dump(translate.Read(plan.KQL, c.query))
		if !strings.Contains(dump, c.want) {
			t.Errorf("%s: want %q\n%s", c.query, c.want, dump)
		}
	}
}

// "If a tabular expression has multiple columns, the first column is used"
// (learn.microsoft.com/kusto/query/in-operator): a union in the list is cut to
// its first column, as a single table is.
func TestUnionInFirstColumn(t *testing.T) {
	for _, q := range []string{
		`let C = union (T | distinct a, b), (U | distinct a, b); V | where d in (C)`,
		`let C = union (T | project a, b), (U | project a, b); V | where d in (C)`,
		`let C = T | project a, b | union (U | project a, b); V | where d in (C)`,
		`let C = T | project a, b | union (U | project a, b); V | where d has_any (C)`,
	} {
		dump := plan.Dump(translate.Read(plan.KQL, q))
		if !strings.Contains(dump, "inquery") || !strings.Contains(dump, "project keep [a]") {
			t.Errorf("%s: union not cut to its first column\n%s", q, dump)
		}
	}
	// Branches whose first columns differ do not say which column is first.
	for _, q := range []string{
		`let C = union (T | project a, b), (U | project c, d); V | where d in (C)`,
		`let C = T | project a, b | union (U | project c, d); V | where d in (C)`,
	} {
		if dump := plan.Dump(translate.Read(plan.KQL, q)); strings.Contains(dump, "project keep [a]") {
			t.Errorf("%s: cut though the first column is not known\n%s", q, dump)
		}
	}
}

// A rule-file key starts a line in column 0 and has a space or the end of the
// line after the colon: an indented key or "version:1.0.0" is part of the
// query.
func TestRuleKeyColumnZero(t *testing.T) {
	for _, q := range []string{
		"T | sort by TimeGenerated asc\n  version: 1.0.0",
		"T | sort by TimeGenerated asc\nversion:1.0.0",
	} {
		r := translate.Read(plan.KQL, q)
		if len(r.Blocks) != 0 {
			t.Errorf("%q: blocks %v", q, r.Blocks)
		}
		if dump := plan.Dump(r); !strings.Contains(dump, "version") {
			t.Errorf("%q: version not in the query\n%s", q, dump)
		}
	}
}

// An evaluate parameter outside the brackets is written Name=Value
// (learn.microsoft.com/kusto/query/evaluate-operator): the name before "=" is
// a name the text gives to a column, while an argument inside the brackets is
// not.
func TestEvaluateParameterAtDepthZero(t *testing.T) {
	const q = `T | evaluate hint.k1=1 foo(x) | join kind=inner (U | project k, v) on k | project k, k1`
	if dump := plan.Dump(translate.Read(plan.KQL, q)); strings.Contains(dump, "extend k1=$k") {
		t.Errorf("%s: the evaluate parameter named k1 was not a column\n%s", q, dump)
	}
	const inside = `T | evaluate foo(k1 = 1) | join kind=inner (U | project k, v) on k | project k, k1`
	if dump := plan.Dump(translate.Read(plan.KQL, inside)); !strings.Contains(dump, "extend k1=$k") {
		t.Errorf("%s: a plugin argument named k1 was a column\n%s", inside, dump)
	}
}

// A dedup behind a dedup written as summarize take_any(*) reads back: the
// summarize is a dedup before the partition is read.
func TestInputlookupDedupChain(t *testing.T) {
	const q = `index=a | inputlookup l.csv | mvexpand m | where m>1 | dedup h | dedup 2 m`
	out := translate.Translate(plan.SPL, plan.KQL, q, nil)
	if out.SelfCheck != "" {
		t.Errorf("%s: self-check %q\n%s", q, out.SelfCheck, out.Text)
	}
	for _, want := range []string{"| summarize take_any(*) by h", "| partition hint.strategy=native by m (take 2)"} {
		if !strings.Contains(out.Text, want) {
			t.Errorf("%s: want %q in\n%s", q, want, out.Text)
		}
	}
}

// A parse column written on the next line, and the type aliases of the scalar
// types, stay part of the parse step: "name: type" is a column of parse
// (learn.microsoft.com/kusto/query/parse-operator) and the type is a scalar
// type (learn.microsoft.com/kusto/query/scalar-data-types).
func TestParseColumnOnNextLine(t *testing.T) {
	q := "T | parse m with \"s=\"\nstatus:\n string"
	dump := plan.Dump(translate.Read(plan.KQL, q))
	if strings.Contains(dump, "opaque") || !strings.Contains(dump, "extract $m") {
		t.Errorf("%q: not read as extract\n%s", q, dump)
	}
	for _, typ := range []string{"boolean", "uuid"} {
		q := "T | parse m with \"s=\"\nstatus: " + typ
		dump := plan.Dump(translate.Read(plan.KQL, q))
		if !strings.Contains(dump, "status: "+typ) || strings.Contains(dump, "prose") {
			t.Errorf("%q: column cut from the parse step\n%s", q, dump)
		}
	}
}
