package converter

import "testing"

func TestKQLScalarCallableIdentityIsCaseSensitive(t *testing.T) {
	// KQL callable names are case-sensitive, so ABS may name a stored function
	// with different semantics. https://learn.microsoft.com/en-us/kusto/query/
	for _, query := range []string{
		`Events | extend a=ABS(1)`,
		`Events | extend a=ToLower("A")`,
		`Events | extend a=Strcat("a","b")`,
	} {
		t.Run(query, func(t *testing.T) {
			r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
			if r.Status != "unsupported" || r.Output != "" || !r.Reportable {
				t.Fatalf("case-distinct callable became a builtin: %+v", r)
			}
			if native := convertProven(Request{Source: "kql", Target: "kql", Query: query}); native.Status != "success" || native.Output != query {
				t.Fatalf("an unbound stored function was treated as invalid source: %+v", native)
			}
		})
	}
	for _, fixture := range []struct{ source, target, query, want string }{
		{"kql", "spl", `Events | extend a=abs(-1)`, `search index=YOUR_INDEX | eval a=abs((-1))`},
		{"spl", "kql", `search index=events | eval a=ABS(-1)`, `Source | extend a=abs((-1))`},
	} {
		r := convertProven(Request{Source: fixture.source, Target: fixture.target, Query: fixture.query})
		if r.Status != "warning" || r.Output != fixture.want || r.Reportable {
			t.Fatalf("documented builtin identity stopped translating: %+v; want %q", r, fixture.want)
		}
	}
}
