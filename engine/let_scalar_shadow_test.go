package converter

import "testing"

// Microsoft Kusto.Language Binder_NodeBinder.VisitLetStatement rejects a name
// already declared in the same scope. Nested-scope shadowing is a separate rule.
func TestKQLDuplicateRootLETDoesNotInventLatestWinsSemantics(t *testing.T) {
	for _, query := range []string{
		`let n=1; let n=2; T | where x==n`,
		`let n=1; let n=-2; T | where x==n`,
		`let n="before"; let n="after"; T | where x==n`,
		`let n=1; let n="after"; T | where x==n`,
		`let a=T; let a=U; a | project x`,
		`let a=T; let b=a; let a=U; b | project x`,
		`let n=1; let ["n"]=2; T | where x==n`,
	} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
		if r.Output != "" || r.Status != "error" || r.Reportable || len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "invalid-source" {
			t.Fatalf("invalid duplicate declarations acquired a result: %q: %+v", query, r)
		}
		if complete, _ := CheckCompleteness("kql", query); complete {
			t.Fatalf("invalid duplicate declarations became reportable: %q", query)
		}
		if native := convertProven(Request{Source: "kql", Target: "kql", Query: query}); native.Output != query {
			t.Fatalf("syntax-complete native preservation changed: %+v", native)
		}
	}
}

func TestKQLRootLETNamesKeepCaseAndNestedScopes(t *testing.T) {
	for _, query := range []string{
		`let n=1; let N=2; T | where x==n`,
		`let text="; let n=2;"; let n=1; T | where x==n`,
		"let n=1; // let n=2;\nT | where x==n",
	} {
		if r := convertProven(Request{Source: "kql", Target: "spl", Query: query}); r.Output != `search index=YOUR_INDEX | where x = 1` {
			t.Fatalf("distinct scope, case or quoted content changed name identity: %q: %+v", query, r)
		}
	}
	query := `let n=1; let f=(){let n=2; n}; T | where x==n`
	if complete, d := CheckCompleteness("kql", query); !complete {
		t.Fatalf("a nested local was treated as a duplicate root declaration: %+v", d)
	}
}
