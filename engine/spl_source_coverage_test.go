package converter

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	spl "github.com/craftedsignal/spl-parser"
)

// These complete native queries have a narrower time range than their index
// alone. Until the plan carries that range, returning the index alone is loss.
func TestSPLSearchCoverageWithholdsUnrepresentedTimeBounds(t *testing.T) {
	for _, source := range []string{
		`index=alpha earliest=-1h | table index`,
		`index=alpha latest=now | table index`,
		`search index=alpha earliest=-2h latest=-1h | table code`,
		`index=alpha | search earliest=-1h code=1 | table code`,
		`index=alpha earliest=-1h | union [search index=beta] | table code`,
		`index=alpha | union [search index=beta latest=now] | table code`,
	} {
		t.Run(source, func(t *testing.T) {
			if ok, d := CheckCompleteness("spl", source); !ok {
				t.Fatalf("valid original source relabeled incomplete: %+v", d)
			}
			r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
			if r.Output != "" || r.Status != "unsupported" {
				t.Fatalf("unrepresented SEARCH time bound was lost: %+v", r)
			}
			if len(r.Diagnostics) != 1 || r.Diagnostics[0].Code != "unsupported-semantics" || !strings.Contains(r.Diagnostics[0].Message, "SEARCH") {
				t.Fatalf("missing SEARCH coverage diagnostic: %+v", r)
			}
			native := convertProven(Request{Source: "spl", Target: "spl", Query: source})
			if native.Status != "success" || native.Output != source {
				t.Fatalf("native source bytes changed: %+v", native)
			}
		})
	}
}

func TestSPLSearchCoverageKeepsAuthoredPredicates(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{`search index=alpha code=1 | table code`, `Source | where code == 1 | project code`},
		{`search index=alpha (code=1 OR code=2) | table code`, `Source | where (code == 1 or code == 2) | project code`},
		{`search index=alpha code IN (1,2) | table code`, `Source | where (code == 1 or code == 2) | project code`},
		{`search index=alpha code=1 OR code=2 code<4 | table code`, `Source | where ((code == 1 or code == 2) and code < 4) | project code`},
		{`search index=alpha NOT code=1 | table code`, `Source | where not (code == 1) | project code`},
		{`index=001 | table code`, `Source | project code`},
		{`index=alpha | search code=1 | table code`, `Source | where code == 1 | project code`},
		{`index=alpha | union [search index=beta code=2] | table code`, `Source_1 | union (Source_2 | where code == 2) | project code`},
		{`search index=alpha payload="earliest=-1h" | table payload`, `Source | where payload =~ "earliest=-1h" | project payload`},
		{"search index=alpha ``` latest=now ``` code=1 | table code", `Source | where code == 1 | project code`},
	} {
		t.Run(tc.source, func(t *testing.T) {
			r := convertProven(Request{Source: "spl", Target: "kql", Query: tc.source})
			if r.Status != "warning" || r.Output != tc.want || r.Reportable {
				t.Fatalf("covered SEARCH changed: %+v; want %q", r, tc.want)
			}
		})
	}
}

func coverageNative(t *testing.T, source string) (*spl.SemanticQuery, spl.DataflowStage) {
	t.Helper()
	q := spl.AnalyzeQuery(source)
	if len(q.Errors) != 0 || q.ExpressionIncomplete || q.Dataflow == nil || !q.Dataflow.Complete || len(q.Dataflow.Stages) == 0 || q.Dataflow.Stages[0].Command != "search" {
		t.Fatalf("expected owned native SEARCH for %q: %+v", source, q)
	}
	return q, q.Dataflow.Stages[0]
}

func TestSPLSearchCoverageOriginalOwnedBooleanTree(t *testing.T) {
	for _, source := range []string{
		`search (index=alpha OR index=beta) code=1`,
		`(index=alpha code=1) OR (index=beta code=2)`,
		`search index=alpha (code=1 OR code=1)`,
		`search index=alpha (source=x OR source=y OR source=x)`,
		`search index IN(alpha,beta,alpha) code==1`,
		`search index=alpha code IN(1,2,1) host IN("A B","C")`,
		`search index=alpha host="A B" code>=1 bool=true`,
		`search NOT (index=alpha OR index=beta) code!=2`,
		`search index=alpha payload="earliest=-1h OR latest=now (_index_earliest=-2h)"`,
		`search index=alpha payload="α😀 earliest=-1h"`,
		`search index=alpha payload="` + "``` earliest=-1h ```" + `"`,
		"search index=alpha```break```code=1",
		"search index=alpha ``` \\ arbitrary ' \" text ``` code=1",
	} {
		t.Run(source, func(t *testing.T) {
			q, stage := coverageNative(t, source)
			before, err := json.Marshal(q)
			if err != nil {
				t.Fatal(err)
			}
			if err := newSPLSearchCoverage(context.Background()).searchStage(stage, q.Expression); err != nil {
				t.Fatalf("owned atoms/Boolean scope refused: %v", err)
			}
			after, err := json.Marshal(q)
			if err != nil || string(before) != string(after) {
				t.Fatalf("caller model mutated: %v", err)
			}
		})
	}
}

func TestSPLSearchCoverageRejectsDetachedOriginalMetadata(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*spl.SemanticQuery)
	}{
		{"omitted ordinary atom", func(q *spl.SemanticQuery) { q.Expression.Children = q.Expression.Children[:1] }},
		{"changed Boolean operator", func(q *spl.SemanticQuery) { q.Expression.Operator = spl.BooleanOr }},
		{"changed source operand", func(q *spl.SemanticQuery) { q.Expression.Children[1].Condition.RHS.Source = "2" }},
		{"changed stage ownership", func(q *spl.SemanticQuery) { q.Expression.Children[1].Condition.StageID = "other" }},
		{"changed scope ownership", func(q *spl.SemanticQuery) { q.Expression.Children[1].Condition.InputScopeID = "other" }},
		{"cycle", func(q *spl.SemanticQuery) { q.Expression.Children = append(q.Expression.Children, q.Expression) }},
		{"nil child", func(q *spl.SemanticQuery) { q.Expression.Children = append(q.Expression.Children, nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, stage := coverageNative(t, `search index=alpha code=1`)
			tc.edit(q)
			if err := newSPLSearchCoverage(context.Background()).searchStage(stage, q.Expression); err == nil {
				t.Fatal("unowned source accepted")
			}
		})
	}
}

func TestSPLSearchCoverageBranchOriginalInventoryAndBooleanAgree(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		editOriginal func(*spl.SemanticQuery)
		editExact    func(*spl.SemanticQuery)
	}{
		{"omitted original atom", `search index=alpha code=1`, func(q *spl.SemanticQuery) { q.Conditions = q.Conditions[:1] }, nil},
		{"invented original atom", `search index=alpha code=1`, func(q *spl.SemanticQuery) {
			c := q.Conditions[1]
			c.Field = "ghost"
			lhs := *c.LHS
			lhs.Source = "ghost"
			lhs.Value = "ghost"
			c.LHS = &lhs
			q.Conditions = append(q.Conditions, c)
		}, nil},
		{"reconstructed Boolean differs", `search index=alpha code=1`, nil, func(q *spl.SemanticQuery) { q.Expression.Operator = spl.BooleanOr }},
		{"reconstructed negation differs", `search index=alpha code=1`, nil, func(q *spl.SemanticQuery) { q.Expression.Children[1].Condition.Negated = true }},
		{"original raw extent differs", `search index=alpha code=1`, nil, func(q *spl.SemanticQuery) { q.Dataflow.Stages[0].Source = `search index=alpha code=2` }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original, stage := coverageNative(t, tc.source)
			exact, _ := coverageNative(t, tc.source)
			if tc.editOriginal != nil {
				tc.editOriginal(original)
			}
			if tc.editExact != nil {
				tc.editExact(exact)
			}
			if err := newSPLSearchCoverage(context.Background()).branchSearchStage(stage, original.Conditions, exact); err == nil {
				t.Fatal("original inventory/actual lowered Boolean mismatch accepted")
			}
		})
	}
	for _, source := range []string{`search index=alpha (code=1 OR code=2)`, `search index=alpha code IN(1,2)`, `search index=alpha NOT (code=1 OR code=2)`} {
		q, stage := coverageNative(t, source)
		if err := newSPLSearchCoverage(context.Background()).branchSearchStage(stage, q.Conditions, q); err != nil {
			t.Fatalf("covered original branch refused: %q %v", source, err)
		}
	}
}

func TestSPLSearchCoverageCancellationAndSharedResourceLimits(t *testing.T) {
	q, stage := coverageNative(t, `search index=alpha code=1`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := newSPLSearchCoverage(ctx).searchStage(stage, q.Expression); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation ignored: %v", err)
	}
	for _, dimension := range []string{"nodes", "tokens", "bytes"} {
		t.Run(dimension, func(t *testing.T) {
			ctx := withSPLSearchCoverage(context.Background())
			w := newSPLSearchCoverage(ctx)
			budget := w.budget
			switch dimension {
			case "nodes":
				budget.nodes = 1
			case "tokens":
				budget.tokens = 1
			case "bytes":
				budget.bytes = 1
			}
			var resource *conversionResourceError
			if err := w.searchStage(stage, q.Expression); !errors.As(err, &resource) {
				t.Fatalf("%s exhaustion is not a resource refusal: %v", dimension, err)
			}
			if err := newSPLSearchCoverage(ctx).searchStage(stage, q.Expression); !errors.As(err, &resource) {
				t.Fatalf("recursive work got a fresh %s budget: %v", dimension, err)
			}
		})
	}
	// This is the actual engine proof budget, rather than the platform's 16k.
	w := newSPLSearchCoverage(context.Background())
	if w.budget.nodes != limits.SemanticProofNodes || w.budget.nodes != 65536 {
		t.Fatalf("wrong engine proof budget: %d", w.budget.nodes)
	}
	var resource *conversionResourceError
	if _, err := w.lex(strings.Repeat("x", limits.MaxSourceBytes+1)); !errors.As(err, &resource) {
		t.Fatalf("source expansion budget ignored: %v", err)
	}
}

func TestSPLSearchCoverageChargesConstructedProofKeys(t *testing.T) {
	for _, kind := range []string{"atom bytes", "atom trie nodes", "normal atom bytes"} {
		t.Run(kind, func(t *testing.T) {
			w := newSPLSearchCoverage(context.Background())
			var err error
			switch kind {
			case "atom bytes":
				w.budget.bytes = 8
				_, err = w.atom([]splSearchCoverageToken{{"IDENTIFIER", strings.Repeat("x", 64)}})
			case "atom trie nodes":
				w.budget.nodes = 1
				_, err = w.atom([]splSearchCoverageToken{{"IDENTIFIER", "code"}})
			case "normal atom bytes":
				w.budget.bytes = 8
				_, err = w.normal(&splSearchCoverageExpr{op: "atom", atom: strings.Repeat("x", 64)}, false, 0)
			}
			var resource *conversionResourceError
			if !errors.As(err, &resource) {
				t.Fatalf("constructed %s escaped the shared budget: %v", kind, err)
			}
		})
	}
}
