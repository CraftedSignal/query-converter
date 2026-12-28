package converter

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	spl "github.com/craftedsignal/spl-parser"
)

func membershipOwnedNative(t *testing.T, source string) (*spl.SemanticQuery, spl.DataflowStage) {
	t.Helper()
	q := spl.AnalyzeQuery(source)
	if len(q.Errors) != 0 || q.ExpressionIncomplete || q.Dataflow == nil || !q.Dataflow.Complete {
		t.Fatalf("fixture is not complete: %+v", q)
	}
	for _, stage := range q.Dataflow.Stages {
		if stage.Command == "where" {
			return q, stage
		}
	}
	t.Fatal("missing WHERE")
	return nil, spl.DataflowStage{}
}
func membershipScalar(q *spl.SemanticQuery) *spl.SemanticExpression {
	var visit func(*spl.SemanticExpression) *spl.SemanticExpression
	visit = func(n *spl.SemanticExpression) *spl.SemanticExpression {
		if n.Scalar != nil {
			return n
		}
		for _, c := range n.Children {
			if x := visit(c); x != nil {
				return x
			}
		}
		return nil
	}
	return visit(q.Expression)
}
func membershipCondition(q *spl.SemanticQuery) *spl.Condition {
	var visit func(*spl.SemanticExpression) *spl.Condition
	visit = func(n *spl.SemanticExpression) *spl.Condition {
		if n.Condition != nil && n.Condition.Context == spl.PredicateEval {
			return n.Condition
		}
		for _, c := range n.Children {
			if x := visit(c); x != nil {
				return x
			}
		}
		return nil
	}
	return visit(q.Expression)
}
func TestSPLOwnedWhereMembershipRejectsUnownedBooleanAndOperands(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*spl.SemanticQuery, *spl.DataflowStage)
	}{
		{"changed raw Boolean", func(q *spl.SemanticQuery, s *spl.DataflowStage) {
			s.Source = strings.Replace(s.Source, "AND", "OR", 1)
			q.Dataflow.Stages[1].Source = s.Source
		}},
		{"changed scalar value", func(q *spl.SemanticQuery, s *spl.DataflowStage) {
			membershipScalar(q).Scalar.Expression = "in(x,-2,2,3)"
		}},
		{"changed scalar negation", func(q *spl.SemanticQuery, s *spl.DataflowStage) { membershipScalar(q).Scalar.Negated = true }},
		{"changed scalar scope", func(q *spl.SemanticQuery, s *spl.DataflowStage) {
			membershipScalar(q).Scalar.InputScopeID = "elsewhere"
		}},
		{"changed scalar stage ID", func(q *spl.SemanticQuery, s *spl.DataflowStage) { membershipScalar(q).Scalar.StageID = "other" }},
		{"changed scalar stage", func(q *spl.SemanticQuery, s *spl.DataflowStage) { membershipScalar(q).Scalar.PipeStage++ }},
		{"wrong field source", func(q *spl.SemanticQuery, s *spl.DataflowStage) { membershipCondition(q).LHS.Source = "z" }},
		{"wrong RHS field source", func(q *spl.SemanticQuery, s *spl.DataflowStage) { membershipCondition(q).RHS.Source = "z" }},
		{"wrong RHS field binding", func(q *spl.SemanticQuery, s *spl.DataflowStage) {
			membershipCondition(q).RHS.FieldBinding.ScopeID = "elsewhere"
		}},
		{"extra raw atom", func(q *spl.SemanticQuery, s *spl.DataflowStage) {
			s.Source += " AND y=7"
			q.Dataflow.Stages[1].Source = s.Source
		}},
		{"unconsumed scalar", func(q *spl.SemanticQuery, s *spl.DataflowStage) { membershipScalar(q).Scalar.Expression += " trailing" }},
		{"duplicate scope", func(q *spl.SemanticQuery, s *spl.DataflowStage) {
			q.Dataflow.Scopes = append(q.Dataflow.Scopes, q.Dataflow.Scopes[2])
		}},
		{"wrong output parent", func(q *spl.SemanticQuery, s *spl.DataflowStage) { q.Dataflow.Scopes[2].ParentID = "elsewhere" }},
		{"duplicate stage", func(q *spl.SemanticQuery, s *spl.DataflowStage) { q.Dataflow.Stages = append(q.Dataflow.Stages, *s) }},
		{"nonlocal input", func(q *spl.SemanticQuery, s *spl.DataflowStage) { s.Inputs[0].QueryPath = "subsearches/0" }},
		{"incomplete native", func(q *spl.SemanticQuery, s *spl.DataflowStage) { q.ExpressionIncomplete = true }},
		{"cycle", func(q *spl.SemanticQuery, s *spl.DataflowStage) {
			q.Expression.Children = append(q.Expression.Children, q.Expression)
		}},
		{"nil child", func(q *spl.SemanticQuery, s *spl.DataflowStage) {
			q.Expression.Children = append(q.Expression.Children, nil)
		}},
		{"scalar with children", func(q *spl.SemanticQuery, s *spl.DataflowStage) {
			n := membershipScalar(q)
			n.Children = append(n.Children, &spl.SemanticExpression{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, stage := membershipOwnedNative(t, `index=alpha | where in(x,-1,2,3) AND x=y | table id`)
			tc.edit(q, &stage)
			if f, _, err := splOwnedWhereFilter(context.Background(), q, stage); err == nil || f != nil {
				t.Fatalf("unowned source accepted: %+v %v", f, err)
			}
		})
	}
}
func TestSPLOwnedWhereMembershipKeepsEveryOpaqueLeaf(t *testing.T) {
	for _, source := range []string{
		`index=alpha | where in(x,-1,2) OR isnum(y) | table id`,
		`index=alpha | head 0 | where in(x,-1,2) OR isnum(y) | table id`,
		`index=alpha | where in(x,-1,2) OR (isnum(y) OR true()) | table id`,
		`index=alpha | where in(x,-1,abs(y)) | table id`,
		`index=alpha | where in(x,-1,"2") | table id`,
		`index=alpha | where in(x,-1,null()) | table id`,
	} {
		r := convertProven(Request{Source: "spl", Target: "kql", Query: source})
		if r.Output != "" {
			t.Fatalf("opaque source became executable: %+v", r)
		}
	}
}
func TestSPLOwnedWhereMembershipDetachedAndSharedBudgets(t *testing.T) {
	q, stage := membershipOwnedNative(t, `index=alpha | where in(x,-1,2,3) AND x=y | table id`)
	before, _ := json.Marshal(q)
	ctx := withSPLSearchCoverage(context.Background())
	a, applies, err := splOwnedWhereFilter(ctx, q, stage)
	if err != nil || !applies {
		t.Fatal(err)
	}
	b, _, err := splOwnedWhereFilter(ctx, q, stage)
	if err != nil {
		t.Fatal(err)
	}
	a.children[0].children[0].value = "999"
	after, _ := json.Marshal(q)
	if !reflect.DeepEqual(before, after) || b.children[0].children[0].value != "-1" {
		t.Fatal("native input or sibling carrier mutated")
	}
	budget := ctx.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget)
	for _, kind := range []string{"nodes", "tokens", "bytes"} {
		fresh := withSPLSearchCoverage(context.Background())
		v := fresh.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget)
		switch kind {
		case "nodes":
			v.nodes = 2
		case "tokens":
			v.tokens = 2
		case "bytes":
			v.bytes = 2
		}
		_, _, err := splOwnedWhereFilter(fresh, q, stage)
		var resource *conversionResourceError
		if !errors.As(err, &resource) {
			t.Fatalf("%s budget not enforced: %v", kind, err)
		}
	}
	if budget.nodes >= limits.SemanticProofNodes || budget.tokens >= limits.SemanticProofNodes || budget.bytes >= limits.MaxSourceBytes {
		t.Fatal("proof did not consume shared allowance")
	}
	child, cancel := context.WithCancel(ctx)
	cancel()
	nodes, tokens, bytes := budget.nodes, budget.tokens, budget.bytes
	if _, _, err := splOwnedWhereFilter(child, q, stage); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled child: %v", err)
	}
	if budget.nodes != nodes || budget.tokens != tokens || budget.bytes != bytes || budget.ctx.Err() != nil {
		t.Fatal("canceled child mutated parent budget")
	}
	expired, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer stop()
	if _, _, err := splOwnedWhereFilter(expired, q, stage); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired child: %v", err)
	}
}

// A deterministic child expires while tokenization is active. The shared
// allowance's original parent is alive; no sleeps or timing race is involved.
type membershipCancelContext struct {
	context.Context
	calls int
}

func (c *membershipCancelContext) Err() error {
	c.calls++
	if c.calls >= 4 {
		return context.Canceled
	}
	return nil
}
func TestSPLOwnedWhereMembershipChildCancellationDuringLex(t *testing.T) {
	parent := withSPLSearchCoverage(context.Background())
	child := &membershipCancelContext{Context: parent}
	work := splWhereMembershipWork{ctx: child, coverage: newSPLSearchCoverage(child)}
	if _, err := work.lex(strings.Repeat("x=1 AND ", 100) + "x=1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("lex ignored child cancellation: %v (%d checks)", err, child.calls)
	}
	if parent.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget).ctx.Err() != nil {
		t.Fatal("child changed captured parent")
	}
}

func TestSPLOwnedWhereMembershipPrechargesNativeMetadataAndEdges(t *testing.T) {
	for _, kind := range []string{"native text", "scalar text", "edges"} {
		t.Run(kind, func(t *testing.T) {
			q, stage := membershipOwnedNative(t, `index=alpha | where in(x,-1,2,3) AND x=y | table id`)
			switch kind {
			case "native text":
				membershipCondition(q).RHS.Value = strings.Repeat("a", limits.MaxSourceBytes+1)
			case "scalar text":
				membershipScalar(q).Scalar.Expression = strings.Repeat("a", limits.MaxSourceBytes+1)
			case "edges":
				q.Expression.Children = make([]*spl.SemanticExpression, limits.SemanticProofNodes+1)
			}
			_, _, err := splOwnedWhereFilter(context.Background(), q, stage)
			var resource *conversionResourceError
			if !errors.As(err, &resource) {
				t.Fatalf("unprepaid %s: %v", kind, err)
			}
		})
	}
}

func TestSPLOwnedWhereMembershipDepthArityAndWholeRequestBudget(t *testing.T) {
	q, stage := membershipOwnedNative(t, `index=alpha | where in(x,-1,2,3) AND x=y | table id`)
	for _, kind := range []string{"empty NOT", "multiple NOT", "deep"} {
		t.Run(kind, func(t *testing.T) {
			q, stage := membershipOwnedNative(t, `index=alpha | where in(x,-1,2,3) AND x=y | table id`)
			scalar := membershipScalar(q)
			switch kind {
			case "empty NOT":
				q.Expression = &spl.SemanticExpression{Operator: "not"}
			case "multiple NOT":
				q.Expression = &spl.SemanticExpression{Operator: "not", Children: []*spl.SemanticExpression{scalar, scalar}}
			case "deep":
				n := scalar
				for i := 0; i < 130; i++ {
					n = &spl.SemanticExpression{Operator: spl.BooleanAnd, Children: []*spl.SemanticExpression{n}}
				}
				q.Expression = n
			}
			f, _, err := splOwnedWhereFilter(context.Background(), q, stage)
			if err == nil || f != nil {
				t.Fatalf("invalid %s accepted: %+v %v", kind, f, err)
			}
		})
	}
	probe := withSPLSearchCoverage(context.Background())
	allowance := probe.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget)
	if _, _, err := splOwnedWhereFilter(probe, q, stage); err != nil {
		t.Fatal(err)
	}
	spent := limits.SemanticProofNodes - allowance.nodes
	ctx := withSPLSearchCoverage(context.Background())
	budget := ctx.Value(splSearchCoverageContextKey{}).(*splSearchCoverageBudget)
	budget.nodes = spent
	if _, _, err := splOwnedWhereFilter(ctx, q, stage); err != nil {
		t.Fatalf("exact observed work allowance refused: %v", err)
	}
	_, _, err := splOwnedWhereFilter(ctx, q, stage)
	var resource *conversionResourceError
	if !errors.As(err, &resource) {
		t.Fatalf("second stage/request operation reset shared allowance: %v", err)
	}
	parent, cancel := context.WithCancel(context.Background())
	installed := withSPLSearchCoverage(parent)
	cancel()
	unrelated := context.WithValue(context.Background(), splSearchCoverageContextKey{}, installed.Value(splSearchCoverageContextKey{}))
	if _, _, err := splOwnedWhereFilter(unrelated, q, stage); !errors.Is(err, context.Canceled) {
		t.Fatalf("captured allowance cancellation ignored: %v", err)
	}
}
