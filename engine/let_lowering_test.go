package converter

import (
	"context"
	"strings"
	"testing"

	kql "github.com/craftedsignal/kql-parser"
)

func TestKQLLetOccurrenceProofRejectsMissingNativeOwnership(t *testing.T) {
	const query = `let a=T | where x==1; a | project x`
	for _, mutation := range []struct {
		name string
		edit func(*kql.SemanticQuery)
	}{
		{"incomplete graph", func(q *kql.SemanticQuery) { q.BindingGraph.Complete = false }},
		{"incomplete occurrence", func(q *kql.SemanticQuery) { q.BindingGraph.Invocations[0].Complete = false }},
		{"unowned occurrence", func(q *kql.SemanticQuery) { q.BindingGraph.Invocations[0].DeclarationID = "other" }},
		{"wrong environment", func(q *kql.SemanticQuery) { q.BindingGraph.Invocations[0].EnvironmentID = "e1" }},
		{"wrong parent", func(q *kql.SemanticQuery) { q.BindingGraph.Invocations[0].ParentID = "i0" }},
		{"wrong query path", func(q *kql.SemanticQuery) {
			q.Dataflow.Scopes[0].Target.QueryPath = "/binding_graph/invocations/1/body"
		}},
		{"wrong output scope", func(q *kql.SemanticQuery) { q.Dataflow.Scopes[0].Target.ScopeID = "s0" }},
		{"incomplete body", func(q *kql.SemanticQuery) { q.BindingGraph.Invocations[0].Body.Dataflow.Complete = false }},
		{"unowned filter", func(q *kql.SemanticQuery) { q.BindingGraph.Invocations[0].Body.Expression = nil }},
		{"wrong stage order", func(q *kql.SemanticQuery) { q.BindingGraph.Invocations[0].Body.Dataflow.Stages[0].PipeStage = 1 }},
		{"wrong body span", func(q *kql.SemanticQuery) { q.BindingGraph.Invocations[0].BodySpan.EndByte-- }},
		{"wrong declaration name span", func(q *kql.SemanticQuery) { q.BindingGraph.Declarations[0].NameSpan.EndByte-- }},
		{"wrong occurrence span", func(q *kql.SemanticQuery) { q.BindingGraph.Invocations[0].SourceSpan.EndByte-- }},
		{"unvisited occurrence", func(q *kql.SemanticQuery) {
			v := q.BindingGraph.Invocations[0]
			v.ID = "unvisited"
			q.BindingGraph.Invocations = append(q.BindingGraph.Invocations, v)
		}},
		{"source name without ownership", func(q *kql.SemanticQuery) {
			q.Dataflow.Scopes[0].Mode = "input"
			q.Dataflow.Scopes[0].Target = nil
			q.Dataflow.Scopes[0].InvocationID = ""
		}},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			q := kql.AnalyzeQuery(query)
			mutation.edit(q)
			p := sourceFromKQLContext(context.Background(), q, query)
			if p.complete && p.unsupported == "" {
				t.Fatalf("unproven native binding accepted: %+v", p)
			}
		})
	}
}

func TestKQLLetPreservesScopedFiltersAndUnusedEvaluation(t *testing.T) {
	for _, f := range []struct{ query, want string }{
		{`let a=T; a | project x`, `search index=YOUR_INDEX | table x`},
		{`let ['a b']=T | where x==1; ['a b'] | project x`, `search index=YOUR_INDEX | where x = 1 | table x`},
		{`let a=T | where x==1 or x==2; a | where y==3`, `search index=YOUR_INDEX | where ((x = 1 OR x = 2) AND y = 3)`},
		{`let unused=rand(); T | where x==1`, `search index=YOUR_INDEX | where x = 1`},
		{`let a=T | extend n=1; a | extend y=n+1 | project y`, `search index=YOUR_INDEX | eval n=1 | eval y=(n + 1) | table y`},
		{`let a=T | summarize n=count(); a | where n>1`, `search index=YOUR_INDEX | stats count AS n | where n > 1`},
	} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: f.query})
		if r.Output != f.want || r.Status != "warning" {
			t.Fatalf("owned LET semantics: %+v; want %q", r, f.want)
		}
	}
}

func TestKQLLetDoesNotEraseStructuredAccess(t *testing.T) {
	query := `let a=T | where p.n==1; a | project x`
	r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
	if r.Output != "" || r.Status != "unsupported" || len(r.Diagnostics) == 0 || !strings.Contains(r.Diagnostics[0].Message, "schema mapping") {
		t.Fatalf("binding erased path metadata: %+v", r)
	}
}

func TestKQLLetExternalFieldBindingMustNameItsOwnedBody(t *testing.T) {
	const query = `let a=T | extend y=1; a | where y==1`
	q := kql.AnalyzeQuery(query)
	q.Expression.Condition.FieldBinding.BindingQueryPath = "/binding_graph/invocations/unknown/body"
	p := sourceFromKQLContext(context.Background(), q, query)
	if p.complete && p.unsupported == "" {
		t.Fatalf("unowned cross-body column binding accepted: %+v", p)
	}
}

func TestKQLUnresolvedScalarBindingDoesNotBecomeColumn(t *testing.T) {
	for _, query := range []string{
		`let n=1; T | extend y=n`,
		`let n=1+2; T | where x==n`,
		`let a=T | where x==1; union a,(U | where x==2) | project x`,
	} {
		r := convertProven(Request{Source: "kql", Target: "spl", Query: query})
		if r.Output != "" {
			t.Fatalf("unowned binding computation became a field/source: %+v", r)
		}
	}
}

func TestKQLLetSharesCallerCancellation(t *testing.T) {
	const query = `let a=T | where x==1; a | project x`
	q := kql.AnalyzeQuery(query)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := sourceFromKQLContext(ctx, q, query)
	if p.complete || !p.resource {
		t.Fatalf("binding traversal ignored shared context: %+v", p)
	}
}
