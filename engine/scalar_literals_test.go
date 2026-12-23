package converter

import (
	spl "github.com/craftedsignal/spl-parser"
	"testing"
)

// Kusto ordinary and verbatim strings have different quote/escape rules.
// Expected values and target spellings are authored from those rules.
func TestKQLScalarLiteralConcatenationPreservesExactValues(t *testing.T) {
	for _, f := range []struct{ query, want, value string }{
		{`T | extend s="a""b" | project s`, `search index=YOUR_INDEX | eval s="ab" | table s`, `ab`},
		{`T | extend s='a''b' | project s`, `search index=YOUR_INDEX | eval s="ab" | table s`, `ab`},
		{`T | extend s="a" "b" | project s`, `search index=YOUR_INDEX | eval s="ab" | table s`, `ab`},
		{"T | extend s=\"a\"\n \"b\" | project s", `search index=YOUR_INDEX | eval s="ab" | table s`, `ab`},
		{`T | extend s="a"'b'"c" | project s`, `search index=YOUR_INDEX | eval s="abc" | table s`, `abc`},
		{`T | extend s="α""β" | project s`, `search index=YOUR_INDEX | eval s="αβ" | table s`, `αβ`},
		{`T | extend s="a\"""b" | project s`, `search index=YOUR_INDEX | eval s="a\"b" | table s`, `a"b`},
		{`T | extend s=strcat("a""b", "c") | project s`, `search index=YOUR_INDEX | eval s=("ab" . "c") | table s`, `abc`},
		{`T | extend s=@"a""b" | project s`, `search index=YOUR_INDEX | eval s="a\"b" | table s`, `a"b`},
		{`T | extend s=@'a''b' 'c' | project s`, `search index=YOUR_INDEX | eval s="a'bc" | table s`, `a'bc`},
		{`T | extend s="a"@"b" | project s`, `search index=YOUR_INDEX | eval s="ab" | table s`, `ab`},
		{`T | extend s=@"C:\folder" @"\file" | project s`, `search index=YOUR_INDEX | eval s="C:\\folder\\file" | table s`, `C:\folder\file`},
		{`T | extend s="" "" | project s`, `search index=YOUR_INDEX | eval s="" | table s`, ``},
		{`T | extend s=@"\n" | project s`, `search index=YOUR_INDEX | eval s="\\n" | table s`, `\n`},
	} {
		t.Run(f.query, func(t *testing.T) {
			r := convertProven(Request{Source: "kql", Target: "spl", Query: f.query})
			if r.Output != f.want || r.Status != "warning" {
				t.Fatalf("literal value changed: %+v; want %q", r, f.want)
			}
			target := spl.AnalyzeQuery(r.Output)
			if len(target.Errors) > 0 || target.ExpressionIncomplete || target.Dataflow == nil || !target.Dataflow.Complete {
				t.Fatalf("native SPL cannot verify literal syntax: %+v", target)
			}
			plan := parseWithTimeout("kql", f.query)
			if len(plan.stages) < 1 || len(plan.stages[0].assignments) != 1 {
				t.Fatalf("missing authoritative scalar assignment: %+v", plan)
			}
			if got := scalarLiteralValue(t, plan.stages[0].assignments[0].value); got != f.value {
				t.Fatalf("source scalar value %q; independently expected %q", got, f.value)
			}
		})
	}
}
func TestKQLTouchingEmptyLiteralsUseOrdinaryOrVerbatimQuotePolicy(t *testing.T) {
	for _, f := range []struct{ source, value string }{{`""""`, ``}, {`''''`, ``}, {`@""""`, `"`}} {
		x, ok := parseScalar(f.source, "kql")
		if !ok || x.kind != "string" || x.text != f.value {
			t.Fatalf("literal %q: %+v, %v; want %q", f.source, x, ok, f.value)
		}
	}
}
func TestKQLUnrepresentedLiteralFormsNeverPartiallyTranslate(t *testing.T) {
	for _, query := range []string{`T | extend s=h"secret" | project s`, `T | extend s="prefix" h"secret" | project s`, `T | extend s="prefix" ` + "```raw```" + ` | project s`} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
		if r.Output != "" {
			t.Fatalf("literal security/raw policy lost: %+v", r)
		}
	}
}
func scalarLiteralValue(t *testing.T, x *scalarExpr) string {
	t.Helper()
	if x.kind == "string" {
		return x.text
	}
	if x.kind == "call" && x.text == "concat" {
		v := ""
		for _, arg := range x.args {
			v += scalarLiteralValue(t, arg)
		}
		return v
	}
	t.Fatalf("expected literal-valued scalar, got %+v", x)
	return ""
}
