package converter

import (
	"strings"
	"testing"
)

// These concrete answers are authored from lexical binding/evaluation order,
// independently of the parser's summaries and the converter's reconstruction.
func TestKQLLetBindingsMatchAuthoredOutputs(t *testing.T) {
	for _, f := range []struct{ name, query, want, physical string }{
		{"numeric scalar", `let n=1; T | where x==n`, `search index=YOUR_INDEX | where x = 1`, "T"},
		{"string scalar", `let who="Alice"; T | where name==who`, `search index=YOUR_INDEX | where name = "Alice"`, "T"},
		{"tabular filter", `let a=T | where x==1; a | project x`, `search index=YOUR_INDEX | where x = 1 | table x`, "T"},
		{"chained calculation", `let a=T | where x==1; let b=a | extend y=x+1; b | project y`, `search index=YOUR_INDEX | where x = 1 | eval y=(x + 1) | table y`, "T"},
		{"separately named source", `let a=T | where x==1; let chosen=U | where x==2; chosen | project x`, `search index=YOUR_INDEX | where x = 2 | table x`, "U"},
		{"captured lexical environment", `let a=T | where x==1; let b=a; let later=U | where x==2; b | project x`, `search index=YOUR_INDEX | where x = 1 | table x`, "T"},
		{"unused tabular binding", `let unused=U | where x==2; T | where x==1`, `search index=YOUR_INDEX | where x = 1`, "T"},
		{"filter remains after bound limit", `let a=T | sort by record_id asc | take 1; a | where x==1`, `search index=YOUR_INDEX | sort 0 -record_id | reverse | head 1 | where x = 1`, "T"},
	} {
		t.Run(f.name, func(t *testing.T) {
			r := convertProven(Request{Source: "kql", Target: "spl", Query: f.query})
			if r.Status != "warning" || r.Output != f.want {
				t.Fatalf("binding semantics: %+v; want %q", r, f.want)
			}
			mapping := ""
			for _, d := range r.Diagnostics {
				if d.Code == "data-source-mapping" {
					mapping = d.Message
				}
			}
			if !strings.Contains(mapping, `"`+f.physical+`"`) {
				t.Fatalf("mapping names the binding instead of its physical source: %q", mapping)
			}
			complete, diagnostics := CheckCompleteness("kql", f.query)
			if !complete {
				t.Fatalf("fully reconstructed binding is incomplete: %+v", diagnostics)
			}
		})
	}
}

func TestUnmodeledBindingEvaluationCannotBeDropped(t *testing.T) {
	for _, query := range []string{
		`let n=rand(); T | where x>n`,
		`let a=materialize(T | where x==1); a | project x`,
		`let f=(x:long) { rand()+x }; T | extend y=f(x)`,
	} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
		if r.Output != "" {
			t.Fatalf("unmodeled evaluation policy lost: %q: %+v", query, r)
		}
	}
}
